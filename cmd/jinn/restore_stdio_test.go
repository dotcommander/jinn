package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dotcommander/jinn/internal/jinn"
)

func TestRestoreStdioLookupAndLostResponse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("restore requires directory durability")
	}
	t.Setenv("JINN_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "target.txt"), []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	engine := jinn.New(dir, "test")
	source, receipt := publishRestoreStdioFixture(t, engine)
	id := "11111111-1111-4111-8111-111111111111"
	lookup := jinn.Request{Tool: "multi_edit_restore_receipt", Args: map[string]any{"restore_request_id": id}}
	result, meta, err := dispatchStdioRequest(t.Context(), engine, lookup)
	if err != nil || result == nil || meta["mutation_restore_lookup"].(map[string]any)["state"] != "absent" {
		t.Fatalf("absent lookup = %+v %v", meta, err)
	}
	restore := jinn.Request{Tool: "multi_edit_restore", RequestID: "restore-wire", Args: map[string]any{
		"authority_scope": "cooperative-jinn", "source_request_id": source.RequestID,
		"args_sha256": source.MutationCorrelation.ArgsSHA256, "path": "target.txt",
		"history_id": receipt.Targets[0].HistoryID, "restore_request_id": id,
	}}
	result, meta, err = dispatchStdioRequest(t.Context(), engine, restore)
	if err != nil {
		t.Fatal(err)
	}
	first := successResponse(restore, result, meta)
	_, meta, err = dispatchStdioRequest(t.Context(), engine, restore)
	if err == nil {
		t.Fatal("replayed restore after lost response")
	}
	repeated := errorResponse(err, meta, restore.RequestID)
	if repeated.OK || repeated.Meta["mutation_restore"] != first.Meta["mutation_restore"] {
		t.Fatalf("repeat lost durable evidence: %+v", repeated)
	}
	assertRestoredStdioEnvelope(t, repeated)
	result, meta, err = dispatchStdioRequest(t.Context(), engine, lookup)
	if err != nil || result == nil || meta["mutation_restore"] != first.Meta["mutation_restore"] {
		t.Fatalf("stored lookup = %+v %v", meta, err)
	}
	if _, _, registryErr := engine.Dispatch(t.Context(), lookup.Tool, lookup.Args); registryErr == nil {
		t.Fatal("CLI-only lookup expanded public registry")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := dispatchStdioRequest(ctx, engine, restore); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation = %v", err)
	}
}

func assertRestoredStdioEnvelope(t *testing.T, repeated jinn.Response) {
	t.Helper()
	encoded, err := json.Marshal(repeated)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		t.Fatal(err)
	}
	stored := envelope["meta"].(map[string]any)["mutation_restore"].(map[string]any)
	if stored["state"] != "restored" || stored["published"] != true || repeated.RequestID != "restore-wire" {
		t.Fatalf("repeat envelope = %s", encoded)
	}
}

func publishRestoreStdioFixture(t *testing.T, engine *jinn.Engine) (jinn.Request, jinn.MutationReceipt) {
	t.Helper()
	checksum := sha256.Sum256([]byte("before"))
	args := `{"edits":[{"path":"target.txt","old_text":"before","new_text":"after","if_checksum":"` + hex.EncodeToString(checksum[:]) + `"}]}`
	digest := sha256.Sum256([]byte(args))
	wire := `{"tool":"multi_edit","request_id":"restore-stdio-source","mutation_correlation":{"version":1,"request_id":"restore-stdio-source","args_sha256":"` + hex.EncodeToString(digest[:]) + `"},"args":` + args + `}`
	var source jinn.Request
	if err := json.Unmarshal([]byte(wire), &source); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dispatchStdioRequest(t.Context(), engine, source); err != nil {
		t.Fatal(err)
	}
	result, _, err := engine.Dispatch(t.Context(), "multi_edit_receipt", map[string]any{"request_id": source.RequestID})
	if err != nil {
		t.Fatal(err)
	}
	receipt := result.Meta["mutation_receipt"].(jinn.MutationReceipt)
	return source, receipt
}

func TestRestoreErrorResponseLimitsMetadata(t *testing.T) {
	stored := jinn.MutationRestoreReceipt{State: "prepared"}
	response := errorResponse(errors.New("restore blocked"), map[string]any{"mutation_restore": stored, "private": "omit"}, "wire-id")
	if len(response.Meta) != 1 || response.Meta["mutation_restore"] != stored || response.RequestID != "wire-id" {
		t.Fatalf("restore envelope = %+v", response)
	}
	response = errorResponse(errors.New("no stored receipt"), nil, "wire-id")
	if response.Meta != nil {
		t.Fatalf("invented restore metadata: %+v", response)
	}
}
