package jinn

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestMutationRestoreSerializesNestedWriter(t *testing.T) {
	if !mutationDirectoryDurable() {
		t.Skip("restore requires directory durability")
	}
	parent, dir := historyEngine(t)
	path := "sub/target.txt"
	writeTestFile(t, dir, path, "original")
	payload, err := json.Marshal(args("edits", []any{args("path", path, "old_text", "original", "new_text", "published", "if_checksum", sha256HexBytes([]byte("original")))}))
	if err != nil {
		t.Fatal(err)
	}
	req := correlatedRequest(t, string(payload))
	if _, _, dispatchErr := parent.DispatchRequest(t.Context(), req); dispatchErr != nil {
		t.Fatal(dispatchErr)
	}
	source, err := parent.loadMutationReceipt(req.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := parent.scopedPlanEngine("sub")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nested.Close() })
	restore := MutationRestoreRequest{AuthorityScope: "cooperative-jinn", SourceRequestID: req.RequestID, ArgsSHA256: source.ArgsSHA256, Path: path, HistoryID: source.Targets[0].HistoryID, RestoreRequestID: "11111111-1111-4111-8111-111111111111"}
	done := make(chan struct{})
	var writerErr error
	_, err = parent.restoreMutationReceipt(t.Context(), restore, parent.saveMutationRestore, func() {
		started := make(chan struct{})
		go func() {
			defer close(done)
			close(started)
			_, _, writerErr = nested.Dispatch(t.Context(), "write_file", args("path", "target.txt", "content", "intervening", "if_checksum", sha256HexBytes([]byte("published"))))
		}()
		<-started
		select {
		case <-done:
			t.Errorf("nested writer finished inside the restore critical section: %v", writerErr)
		case <-time.After(75 * time.Millisecond):
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	<-done
	var stale *ErrWithSuggestion
	if !errors.As(writerErr, &stale) || stale.Code != ErrCodeStaleFile {
		t.Fatalf("writer did not revalidate restored content: %v", writerErr)
	}
	got, err := os.ReadFile(filepath.Join(dir, path))
	if err != nil || string(got) != "original" {
		t.Fatalf("restored content = %q, %v", got, err)
	}
}

// TestWithFileLock_SerializesReadModifyWrite proves lost-update protection:
// 50 goroutines (each call opens its own fd, so flock serializes them like
// separate processes) increment a counter file under the lock. Any lost
// update yields a final value below 50.
func TestWithFileLock_SerializesReadModifyWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "counter.lock")
	counterPath := filepath.Join(dir, "counter")
	if err := os.WriteFile(counterPath, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}

	const workers = 50
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- withFileLock(lockPath, func() error {
				data, err := os.ReadFile(counterPath)
				if err != nil {
					return err
				}
				n, err := strconv.Atoi(string(data))
				if err != nil {
					return err
				}
				return os.WriteFile(counterPath, []byte(strconv.Itoa(n+1)), 0o600)
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	data, err := os.ReadFile(counterPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "50" {
		t.Errorf("counter = %s, want 50 (lost updates)", data)
	}
}
