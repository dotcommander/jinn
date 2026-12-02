package jinn

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func receiptFixture(t *testing.T) (*Engine, string, Request) {
	t.Helper()
	e, dir := historyEngine(t)
	for _, p := range []string{"a.txt", "b.txt"} {
		writeTestFile(t, dir, p, "alpha")
	}
	return e, dir, correlatedRequest(t, `{"edits":[{"path":"a.txt","old_text":"alpha","new_text":"one","if_checksum":"`+sha256HexBytes([]byte("alpha"))+`"},{"path":"b.txt","old_text":"alpha","new_text":"two","if_checksum":"`+sha256HexBytes([]byte("alpha"))+`"}]}`)
}

func TestMutationReceiptSuccessAndRetention(t *testing.T) {
	e, dir, req := receiptFixture(t)
	result, _, err := e.Dispatch(t.Context(), "multi_edit_receipt", map[string]interface{}{})
	if err != nil || result.Meta["mutation_receipt_version"] != 1 {
		t.Fatalf("capability: %+v %v", result, err)
	}
	if _, _, checkErr := e.DispatchRequest(t.Context(), req); checkErr != nil {
		t.Fatal(checkErr)
	}
	receipt, err := e.loadMutationReceipt(req.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "completed" || receipt.RequestID != req.RequestID || receipt.Workspace != dir || receipt.ArgsSHA256 != req.MutationCorrelation.ArgsSHA256 {
		t.Fatalf("identity: %+v", receipt)
	}
	for i, target := range receipt.Targets {
		if target.Path != []string{"a.txt", "b.txt"}[i] || target.State != "published" || !target.Published || !target.DirectoryDurable {
			t.Fatalf("target: %+v", target)
		}
		if target.Before.Hash != sha256HexBytes([]byte("alpha")) || target.After.Hash != sha256HexBytes([]byte([]string{"one", "two"}[i])) {
			t.Fatalf("hashes: %+v", target)
		}
	}
	if removeErr := os.RemoveAll(e.historyDir()); removeErr != nil {
		t.Fatal(removeErr)
	}
	backup, err := e.readMutationReceiptBackup(req.RequestID, receipt.Targets[0].HistoryID)
	if err != nil || string(backup) != "alpha" {
		t.Fatalf("retained backup: %q %v", backup, err)
	}
	before, err := os.ReadFile(filepath.Join(e.mutationReceiptDir(req.RequestID), "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	result, _, err = e.Dispatch(t.Context(), "multi_edit_receipt", map[string]interface{}{"request_id": req.RequestID})
	if err != nil || !reflect.DeepEqual(result.Meta["mutation_receipt"], receipt) {
		t.Fatalf("lookup: %+v %v", result, err)
	}
	after, err := os.ReadFile(filepath.Join(e.mutationReceiptDir(req.RequestID), "receipt.json"))
	if err != nil || string(before) != string(after) {
		t.Fatal("lookup rewrote evidence")
	}
	for _, p := range []string{"a.txt", "b.txt"} {
		writeTestFile(t, dir, p, "alpha")
	}
	if _, _, dispatchErr := e.DispatchRequest(t.Context(), req); dispatchErr == nil {
		t.Fatal("replayed exact attempt")
	}
	for _, p := range []string{"a.txt", "b.txt"} {
		data, _ := os.ReadFile(filepath.Join(dir, p))
		if string(data) != "alpha" {
			t.Fatal("replay mutated destination")
		}
	}
}

func TestMutationReceiptInterruptedRemainsUnresolved(t *testing.T) {
	e, dir, req := receiptFixture(t)
	e.snapshotPreparedHook = func() { panic("fixture interruption before publication") }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected fixture interruption")
			}
		}()
		_, _, _ = e.DispatchRequest(t.Context(), req)
	}()
	receipt, err := e.loadMutationReceipt(req.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "prepared" || receipt.Targets[0].State != "prepared" || receipt.Targets[1].State != "unstarted" {
		t.Fatalf("lost interruption boundary: %+v", receipt)
	}
	for _, target := range receipt.Targets {
		if target.Published || target.DirectoryDurable || target.Before.Hash == "" || target.After.Hash == "" {
			t.Fatalf("invalid unresolved target: %+v", target)
		}
	}
	// Even matching expected bytes cannot promote recorded prepared evidence.
	writeTestFile(t, dir, "a.txt", "one")
	hf, err := e.loadHistoryLocked()
	if err != nil {
		t.Fatal(err)
	}
	if hf.Entries[0].State != historyStatePrepared {
		t.Fatalf("promoted correlation from live bytes: %+v", hf.Entries[0])
	}
	again, err := e.loadMutationReceipt(req.RequestID)
	if err != nil || !reflect.DeepEqual(again, receipt) {
		t.Fatal("lookup promoted interrupted evidence")
	}
	if _, err := e.loadMutationReceipt("attempt-1-prefix"); err == nil {
		t.Fatal("accepted nonexact identity")
	}
}

func TestMutationReceiptTerminalFailurePreservesUnstartedHashes(t *testing.T) {
	e, dir, req := receiptFixture(t)
	e.snapshotPreparedHook = func() { writeTestFile(t, dir, "a.txt", "external") }
	if _, _, dispatchErr := e.DispatchRequest(t.Context(), req); dispatchErr == nil {
		t.Fatal("expected stale rejection")
	}
	receipt, err := e.loadMutationReceipt(req.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "failed" || receipt.Targets[0].State != "aborted" || receipt.Targets[1].State != "unstarted" {
		t.Fatalf("incorrect failure receipt: %+v", receipt)
	}
	for _, target := range receipt.Targets {
		if target.Before.Hash == "" || target.After.Hash == "" || target.Published {
			t.Fatalf("lost terminal hashes: %+v", target)
		}
	}
}

func TestMutationReceiptBackupIntegrityAndStorageProtection(t *testing.T) {
	e, _, req := receiptFixture(t)
	if _, _, err := e.DispatchRequest(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	receipt, err := e.loadMutationReceipt(req.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	target := receipt.Targets[0]
	if writeErr := os.WriteFile(filepath.Join(e.mutationReceiptDir(req.RequestID), target.HistoryID+".before"), []byte("bad"), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	if _, readErr := e.readMutationReceiptBackup(req.RequestID, target.HistoryID); readErr == nil {
		t.Fatal("accepted damaged backup")
	}
	for _, path := range []string{e.historyDir(), e.historyDir() + ".attempts", e.historyDir() + ".restores", e.mutationReceiptDir(req.RequestID)} {
		if targetErr := e.rejectHistoryTarget(path, path); targetErr == nil {
			t.Fatalf("storage target accepted: %s", path)
		}
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]interface{}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["version"] != float64(1) {
		t.Fatal("bad wire version")
	}
}

// Model the native binding performed by writePendingEdits after grouping the
// two files from receiptFixture. Wire requests intentionally omit these fields.
func receiptPreparationWrites(e *Engine, req Request, requestID string) []preparedWrite {
	bound := *req.MutationCorrelation
	bound.RequestID = requestID
	bound.Workspace = e.workDir
	bound.Targets = []string{"a.txt", "b.txt"}
	writes := make([]preparedWrite, len(bound.Targets))
	for i, path := range bound.Targets {
		writes[i] = preparedWrite{path: path, preContent: []byte("alpha"), updated: "updated", correlation: &bound}
	}
	return writes
}

func sparseReceiptBackup(t *testing.T, e *Engine, size int64) string {
	t.Helper()
	dir := filepath.Join(e.historyDir()+".attempts", "legacy-incomplete")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "partial.before")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMutationReceiptPreparingPrecedesAnyBackup(t *testing.T) {
	e, _, req := receiptFixture(t)
	failure := errors.New("partial backup failure")
	calls := 0
	_, err := e.prepareMutationReceiptWithBackup(receiptPreparationWrites(e, req, req.RequestID), func(path string, data []byte) error {
		calls++
		receipt, loadErr := e.loadMutationReceipt(req.RequestID)
		if loadErr != nil || receipt.State != "preparing" || len(receipt.Targets) != 2 || receipt.ArgsSHA256 != req.MutationCorrelation.ArgsSHA256 {
			t.Fatalf("preparation identity not retained before backup: %+v %v", receipt, loadErr)
		}
		for _, target := range receipt.Targets {
			if target.Before.Hash == "" || target.After.Hash == "" || target.State != "unstarted" {
				t.Fatalf("missing preparation target: %+v", target)
			}
		}
		if writeErr := os.WriteFile(path, data[:1], 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
		return failure
	})
	if !errors.Is(err, failure) || calls != 1 {
		t.Fatalf("failure not retained: %v (%d calls)", err, calls)
	}
	receipt, err := e.loadMutationReceipt(req.RequestID)
	if err != nil || receipt.State != "preparing" {
		t.Fatalf("incomplete receipt: %+v %v", receipt, err)
	}
	if _, err := e.prepareMutationReceipt(receiptPreparationWrites(e, req, req.RequestID)); err == nil {
		t.Fatal("replayed incomplete preparation")
	}
}

func TestMutationReceiptWorkspaceQuotaCountsSparseLegacyAndPartial(t *testing.T) {
	e, _, req := receiptFixture(t)
	path := sparseReceiptBackup(t, e, mutationReceiptWorkspaceMaxBackupBytes-9)
	if _, _, err := e.DispatchRequest(t.Context(), req); err == nil {
		t.Fatal("admitted attempt over workspace quota")
	}
	if _, err := os.Stat(e.mutationReceiptDir(req.RequestID)); !os.IsNotExist(err) {
		t.Fatalf("quota rejection reserved attempt: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != mutationReceiptWorkspaceMaxBackupBytes-9 {
		t.Fatalf("removed retained evidence: %v", err)
	}
}

func TestMutationReceiptWorkspaceQuotaSerializesOverlappingAdmission(t *testing.T) {
	e, _, req := receiptFixture(t)
	sparseReceiptBackup(t, e, mutationReceiptWorkspaceMaxBackupBytes-10)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		writes := receiptPreparationWrites(e, req, fmt.Sprintf("quota-overlap-%d", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := e.prepareMutationReceipt(writes)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	admitted := 0
	for err := range results {
		if err == nil {
			admitted++
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted %d competing attempts", admitted)
	}
	used, err := mutationReceiptBackupBytes(e.historyDir() + ".attempts")
	if err != nil || used != mutationReceiptWorkspaceMaxBackupBytes {
		t.Fatalf("retained bytes = %d: %v", used, err)
	}
}

func TestMutationReceiptExactLookupDistinguishesAbsenceWithoutEffects(t *testing.T) {
	e, _, req := receiptFixture(t)
	base := e.historyDir() + ".attempts"
	_, err := e.loadMutationReceipt("unknown-exact-id")
	code, _ := ErrorDetails(err)
	if code != "absent" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absence contract: %s %v", code, err)
	}
	if _, checkErr := os.Stat(base); !os.IsNotExist(checkErr) {
		t.Fatalf("lookup created storage: %v", checkErr)
	}
	dir := e.mutationReceiptDir("legacy-reservation")
	if checkErr := os.MkdirAll(dir, 0o700); checkErr != nil {
		t.Fatal(checkErr)
	}
	_, err = e.loadMutationReceipt("legacy-reservation")
	code, _ = ErrorDetails(err)
	if code != "reserved_incomplete" {
		t.Fatalf("legacy reservation: %s %v", code, err)
	}
	writes := receiptPreparationWrites(e, req, "legacy-reservation")
	if _, checkErr := e.prepareMutationReceipt(writes); checkErr == nil {
		t.Fatal("replayed legacy reservation without receipt JSON")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("lookup modified legacy evidence: %v", err)
	}
	if checkErr := os.WriteFile(filepath.Join(dir, "receipt.json"), []byte("broken JSON"), 0o600); checkErr != nil {
		t.Fatal(checkErr)
	}
	_, err = e.loadMutationReceipt("legacy-reservation")
	code, _ = ErrorDetails(err)
	if err == nil || code != "" {
		t.Fatalf("integrity error classified as absence: %s %v", code, err)
	}
	if checkErr := os.MkdirAll(filepath.Join(e.mutationReceiptDir("invalid-storage"), "receipt.json"), 0o700); checkErr != nil {
		t.Fatal(checkErr)
	}
	_, err = e.loadMutationReceipt("invalid-storage")
	code, _ = ErrorDetails(err)
	if err == nil || code != "" {
		t.Fatalf("filesystem error classified as absence: %s %v", code, err)
	}
}
