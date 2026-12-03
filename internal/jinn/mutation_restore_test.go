package jinn

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func mutationRestoreFixture(t *testing.T) (*Engine, string, MutationRestoreRequest) {
	t.Helper()
	if !mutationDirectoryDurable() {
		t.Skip("limited restore requires directory durability")
	}
	e, dir := historyEngine(t)
	writeTestFile(t, dir, "target.txt", "private-original")
	writeTestFile(t, dir, "peer.txt", "untouched")
	payload, err := json.Marshal(map[string]any{"edits": []any{map[string]any{"path": "target.txt", "old_text": "private-original", "new_text": "private-published", "if_checksum": sha256HexBytes([]byte("private-original"))}}})
	if err != nil {
		t.Fatal(err)
	}
	req := correlatedRequest(t, string(payload))
	if _, _, checkErr := e.DispatchRequest(t.Context(), req); checkErr != nil {
		t.Fatal(checkErr)
	}
	source, err := e.loadMutationReceipt(req.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	return e, dir, MutationRestoreRequest{AuthorityScope: "cooperative-jinn", SourceRequestID: req.RequestID, ArgsSHA256: req.MutationCorrelation.ArgsSHA256, Path: "target.txt", HistoryID: source.Targets[0].HistoryID, RestoreRequestID: "11111111-1111-4111-8111-111111111111"}
}
func mutationRestoreArgs(request MutationRestoreRequest) map[string]any {
	return map[string]any{"authority_scope": request.AuthorityScope, "source_request_id": request.SourceRequestID, "args_sha256": request.ArgsSHA256, "path": request.Path, "history_id": request.HistoryID, "restore_request_id": request.RestoreRequestID}
}
func assertRestoreContent(t *testing.T, dir, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, "target.txt"))
	if err != nil || string(got) != want {
		t.Fatalf("content = %q, err = %v", got, err)
	}
}

// Uses historyEngine's process-global JINN_CONFIG_DIR fixture.
func TestMutationRestore_ExactContentAndNoReplay(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	sourceBefore, err := os.ReadFile(filepath.Join(e.mutationReceiptDir(request.SourceRequestID), "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	result, meta, err := e.RestoreMutation(mutationRestoreArgs(request))
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || meta["mutation_restore"] == nil {
		t.Fatal("missing restore evidence")
	}
	assertRestoreContent(t, dir, "private-original")
	receipt, err := e.loadMutationRestore(request.RestoreRequestID)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "restored" || !receipt.Published || !receipt.DirectoryDurable {
		t.Fatalf("receipt = %+v", receipt)
	}
	record := filepath.Join(e.mutationRestoreDir(request.RestoreRequestID), "receipt.json")
	stored, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), "private-original") || strings.Contains(string(stored), "private-published") {
		t.Fatal("retained file content in receipt")
	}
	if info, checkErr := os.Stat(record); checkErr != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("receipt permissions: %v %v", info, checkErr)
	}
	if _, _, checkErr := e.RestoreMutation(mutationRestoreArgs(request)); checkErr == nil {
		t.Fatal("replayed completed restore")
	}
	after, err := os.ReadFile(record)
	if err != nil || string(after) != string(stored) {
		t.Fatal("repeat modified receipt")
	}
	assertRestoreContent(t, dir, "private-original")
	peer, err := os.ReadFile(filepath.Join(dir, "peer.txt"))
	if err != nil || string(peer) != "untouched" {
		t.Fatal("peer changed")
	}
	sourceAfter, err := os.ReadFile(filepath.Join(e.mutationReceiptDir(request.SourceRequestID), "receipt.json"))
	if err != nil || string(sourceAfter) != string(sourceBefore) {
		t.Fatal("restore changed source evidence")
	}
}

// Uses historyEngine's process-global JINN_CONFIG_DIR fixture.
func TestMutationRestore_RefusesUnsupportedAuthorityAndWrongIdentity(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	for _, scope := range []string{"", "strict", "arbitrary-writers"} {
		changed := request
		changed.AuthorityScope = scope
		if _, _, err := e.RestoreMutation(mutationRestoreArgs(changed)); err == nil {
			t.Fatalf("accepted scope %q", scope)
		}
	}
	wrong := request
	wrong.ArgsSHA256 = strings.Repeat("0", 64)
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(wrong)); err == nil {
		t.Fatal("accepted wrong source hash")
	}
	wrong = request
	wrong.HistoryID = request.HistoryID[:16]
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(wrong)); err == nil {
		t.Fatal("accepted history prefix")
	}
	wrong = request
	wrong.Path = "./target.txt"
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(wrong)); err == nil {
		t.Fatal("accepted noncanonical target")
	}
	strict := mutationRestoreArgs(request)
	strict["strict"] = true
	if _, _, err := e.RestoreMutation(strict); err == nil {
		t.Fatal("accepted strict override")
	}
	assertRestoreContent(t, dir, "private-published")
	if _, err := os.Stat(e.mutationRestoreDir(request.RestoreRequestID)); !os.IsNotExist(err) {
		t.Fatalf("reserved invalid restore: %v", err)
	}
}

// Uses historyEngine's process-global JINN_CONFIG_DIR fixture.
func TestMutationRestore_RefusesUncorroboratedSourceAndChangedPostimage(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	source, err := e.loadMutationReceipt(request.SourceRequestID)
	if err != nil {
		t.Fatal(err)
	}
	target := source.Targets[0]
	source.Targets[0].State = "uncertain"
	if err := e.saveMutationReceipt(source); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil {
		t.Fatal("accepted uncertain publication")
	}
	source.Targets[0] = target
	source.Targets[0].DirectoryDurable = false
	if err := e.saveMutationReceipt(source); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil {
		t.Fatal("accepted absent durability evidence")
	}
	source.Targets[0] = target
	if err := e.saveMutationReceipt(source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "target.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil {
		t.Fatal("accepted changed postimage")
	}
	assertRestoreContent(t, dir, "changed")
}

// Uses historyEngine's process-global JINN_CONFIG_DIR fixture.
func TestMutationRestore_IntentBeforeEffectAndStagedRecheck(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	hookCalled := false
	receipt, err := e.restoreMutationReceipt(t.Context(), request, e.saveMutationRestore, func() {
		hookCalled = true
		intent, readErr := e.loadMutationRestore(request.RestoreRequestID)
		if readErr != nil || intent.State != "prepared" {
			t.Fatalf("missing durable intent: %+v %v", intent, readErr)
		}
		assertRestoreContent(t, dir, "private-published")
		if writeErr := os.WriteFile(filepath.Join(dir, "target.txt"), []byte("changed-after-staging"), 0o644); writeErr != nil {
			t.Fatal(writeErr)
		}
	})
	if err == nil || !hookCalled || receipt.Published || receipt.State != "aborted" {
		t.Fatalf("staging result = %+v %v", receipt, err)
	}
	assertRestoreContent(t, dir, "changed-after-staging")
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil {
		t.Fatal("replayed aborted restore")
	}
}

// Uses historyEngine's process-global JINN_CONFIG_DIR fixture.
func TestMutationRestore_OrphanAndInterruptedIntentNeverReplay(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	if err := os.MkdirAll(e.mutationRestoreDir(request.RestoreRequestID), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil {
		t.Fatal("replayed orphan restore attempt")
	}
	intent := MutationRestoreReceipt{Version: 1, MutationRestoreRequest: request, Workspace: e.workDir, State: "prepared"}
	if err := e.saveMutationRestore(intent); err != nil {
		t.Fatal(err)
	}
	if _, meta, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil || meta["mutation_restore"] == nil {
		t.Fatalf("missing interrupted receipt/refusal: %+v %v", meta, err)
	}
	assertRestoreContent(t, dir, "private-published")
}

// Uses historyEngine's process-global JINN_CONFIG_DIR fixture.
func TestMutationRestore_PersistenceFailuresNeverReturnSuccess(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	failure := errors.New("fixture persistence failure")
	if _, err := e.restoreMutationReceipt(t.Context(), request, func(MutationRestoreReceipt) error { return failure }, nil); !errors.Is(err, failure) {
		t.Fatalf("intent failure = %v", err)
	}
	assertRestoreContent(t, dir, "private-published")
	request.RestoreRequestID = "22222222-2222-4222-8222-222222222222"
	saves := 0
	receipt, err := e.restoreMutationReceipt(t.Context(), request, func(receipt MutationRestoreReceipt) error {
		saves++
		if saves == 2 {
			return failure
		}
		return e.saveMutationRestore(receipt)
	}, nil)
	if !errors.Is(err, failure) || receipt.State != "uncertain" || !receipt.Published {
		t.Fatalf("completion failure = %+v %v", receipt, err)
	}
	assertRestoreContent(t, dir, "private-original")
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil {
		t.Fatal("replayed uncertain restore")
	}
}

// observedRestoreContext marks the first cancellation check without timing sleeps.
type observedRestoreContext struct {
	context.Context
	once    sync.Once
	checked chan struct{}
}

func (c *observedRestoreContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

func TestMutationRestore_CancellationAfterLockWait(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	resolved := filepath.Join(dir, request.Path)
	locked, release, holderDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		holderDone <- e.withTargetLocks([]string{resolved}, func() error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &observedRestoreContext{Context: base, checked: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, _, err := e.RestoreMutationContext(ctx, mutationRestoreArgs(request))
		done <- err
	}()
	<-ctx.checked
	cancel()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("restore escaped held lock: %v (lock holder returned %v)", err, <-holderDone)
	default:
	}
	close(release)
	if err := <-holderDone; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("restore error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restore remained blocked after lock release")
	}
	assertRestoreContent(t, dir, "private-published")
	if _, err := os.Lstat(e.mutationRestoreDir(request.RestoreRequestID)); !os.IsNotExist(err) {
		t.Fatalf("canceled restore reserved an attempt: %v", err)
	}
}

func TestMutationRestore_CancelAfterStagePersistsAbort(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	receipt, err := e.restoreMutationReceipt(ctx, request, e.saveMutationRestore, cancel)
	if !errors.Is(err, context.Canceled) || receipt.State != "aborted" || receipt.Published {
		t.Fatalf("canceled staging receipt = %+v, %v", receipt, err)
	}
	assertRestoreContent(t, dir, "private-published")
	_, meta, repeatErr := e.RestoreMutationContext(t.Context(), mutationRestoreArgs(request))
	if repeatErr == nil || meta["mutation_restore"] != receipt {
		t.Fatalf("repeat lost stored abort: %+v %v", meta, repeatErr)
	}
}

func TestMutationRestore_ReturnsOnlyPersistedEvidence(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	failure := errors.New("write unavailable")
	receipt, err := e.restoreMutationReceipt(t.Context(), request, func(MutationRestoreReceipt) error { return failure }, nil)
	if !errors.Is(err, failure) || receipt.RestoreRequestID != "" {
		t.Fatalf("unpersisted intent returned as evidence: %+v %v", receipt, err)
	}
	assertRestoreContent(t, dir, "private-published")
	request.RestoreRequestID = "22222222-2222-4222-8222-222222222222"
	saves := 0
	receipt, err = e.restoreMutationReceipt(t.Context(), request, func(r MutationRestoreReceipt) error {
		saves++
		if saves > 1 {
			return failure
		}
		return e.saveMutationRestore(r)
	}, nil)
	if !errors.Is(err, failure) || receipt.State != "prepared" || receipt.Published {
		t.Fatalf("unpersisted terminal state returned: %+v %v", receipt, err)
	}
	assertRestoreContent(t, dir, "private-original")
}

func TestMutationRestore_CancelAfterPublicationPreservesOutcome(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	receipt, err := e.restoreMutationReceipt(ctx, request, func(r MutationRestoreReceipt) error {
		if r.State == "restored" {
			cancel()
		}
		return e.saveMutationRestore(r)
	}, nil)
	if err != nil || receipt.State != "restored" || !receipt.Published || !receipt.DirectoryDurable {
		t.Fatalf("postpublication cancellation lost outcome: %+v %v", receipt, err)
	}
	assertRestoreContent(t, dir, "private-original")
}

func TestMutationRestore_LookupAbsentIncompleteAndStored(t *testing.T) {
	e, dir, request := mutationRestoreFixture(t)
	args := map[string]any{"restore_request_id": request.RestoreRequestID}
	lookupState := func(want string) {
		t.Helper()
		result, meta, err := e.MutationRestoreReceiptLookup(args)
		if err != nil || result == nil {
			t.Fatalf("lookup: %+v %v", result, err)
		}
		lookup := meta["mutation_restore_lookup"].(map[string]any)
		if lookup["state"] != want {
			t.Fatalf("lookup = %+v", meta)
		}
		if want != "found" && meta["mutation_restore"] != nil {
			t.Fatalf("invented evidence: %+v", meta)
		}
	}
	lookupState("absent")
	if _, err := os.Lstat(e.mutationRestoreDir(request.RestoreRequestID)); !os.IsNotExist(err) {
		t.Fatalf("lookup created attempt: %v", err)
	}
	for _, bad := range []map[string]any{nil, {"restore_request_id": "prefix"}, {"restore_request_id": request.RestoreRequestID, "path": request.Path}} {
		if _, _, err := e.MutationRestoreReceiptLookup(bad); err == nil {
			t.Fatalf("accepted lookup %+v", bad)
		}
	}
	if err := os.MkdirAll(e.mutationRestoreDir(request.RestoreRequestID), 0o700); err != nil {
		t.Fatal(err)
	}
	lookupState("reserved_incomplete")
	stored := MutationRestoreReceipt{Version: 1, MutationRestoreRequest: request, Workspace: e.workDir, State: "prepared"}
	if err := e.saveMutationRestore(stored); err != nil {
		t.Fatal(err)
	}
	lookupState("found")
	assertRestoreContent(t, dir, "private-published")
}

func TestMutationRestore_LookupDoesNotRewriteOrExposeInvalidReceipt(t *testing.T) {
	e, _, request := mutationRestoreFixture(t)
	if _, _, err := e.RestoreMutation(mutationRestoreArgs(request)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.mutationRestoreDir(request.RestoreRequestID), "receipt.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"restore_request_id": request.RestoreRequestID}
	if _, _, checkErr := e.MutationRestoreReceiptLookup(args); checkErr != nil {
		t.Fatal(checkErr)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("lookup rewrote stored evidence")
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"restore_request_id":"wrong","state":"restored"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, meta, err := e.MutationRestoreReceiptLookup(args); err == nil || meta != nil {
		t.Fatalf("invalid stored bytes exposed as evidence: %+v %v", meta, err)
	}
	if _, meta, err := e.RestoreMutation(mutationRestoreArgs(request)); err == nil || meta != nil {
		t.Fatalf("repeat exposed invalid receipt: %+v %v", meta, err)
	}
}
