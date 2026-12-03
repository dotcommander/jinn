package jinn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangeProposal(t *testing.T) {
	// The proposal/history stores use process-global configuration.
	t.Setenv("JINN_CONFIG_DIR", t.TempDir())
	t.Run("stale target rejects every write", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		proposalTestPassedCheck(t, e, record)
		writeTestFile(t, dir, "b.txt", "user edit")
		if err := e.applyProposal(record); err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("apply error = %v", err)
		}
		proposalTestContent(t, dir, "a.txt", "old a")
		proposalTestContent(t, dir, "b.txt", "user edit")
	})
	t.Run("stale check input rejects every write", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		proposalTestPassedCheck(t, e, record)
		writeTestFile(t, dir, "fixture.txt", "changed input")
		if err := e.applyProposal(record); err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("apply error = %v", err)
		}
		proposalTestContent(t, dir, "a.txt", "old a")
		proposalTestContent(t, dir, "b.txt", "old b")
	})
	t.Run("persists applies and retains native recovery", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		proposalTestPassedCheck(t, e, record)
		loaded, err := e.loadProposal(record.ID)
		if err != nil {
			t.Fatal(err)
		}
		if applyErr := e.applyProposal(loaded); applyErr != nil {
			t.Fatal(applyErr)
		}
		proposalTestContent(t, dir, "a.txt", "new a")
		proposalTestContent(t, dir, "b.txt", "new b")
		receipt, err := e.loadMutationReceipt("proposal-" + record.ID)
		if err != nil || receipt.State != "completed" || len(receipt.Targets) != 2 {
			t.Fatalf("receipt = %+v, %v", receipt, err)
		}
		if err := e.applyProposal(loaded); err != nil {
			t.Fatalf("repeat = %v", err)
		}
		if len(loaded.Applied) != 2 {
			t.Fatalf("applied = %v", loaded.Applied)
		}
		if _, err := e.changeProposal(t.Context(), args("action", "discard", "proposal_id", record.ID)); err != nil {
			t.Fatal(err)
		}
		if _, err := e.loadMutationReceipt("proposal-" + record.ID); err != nil {
			t.Fatalf("discard removed native recovery: %v", err)
		}
	})
	t.Run("requires exact passing check", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		if err := e.applyProposal(record); err == nil {
			t.Fatal("unchecked apply succeeded")
		}
		proposalTestPassedCheck(t, e, record)
		record.Check.ManifestSHA256 = "other"
		if err := e.applyProposal(record); err == nil {
			t.Fatal("mismatched apply succeeded")
		}
		proposalTestContent(t, dir, "a.txt", "old a")
	})
	t.Run("uncertain apply cannot replay and can retire metadata", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		proposalTestPassedCheck(t, e, record)
		record.State = "applying"
		if err := e.saveProposal(record); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"apply", "check"} {
			_, err := e.changeProposal(t.Context(), args("action", action, "proposal_id", record.ID, "command", "true"))
			if err == nil {
				t.Fatalf("%s succeeded", action)
			}
		}
		if _, err := e.changeProposal(t.Context(), args("action", "discard", "proposal_id", record.ID)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("sandbox is mandatory", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		if err := e.checkProposal(t.Context(), record, args("command", "true")); err == nil {
			t.Fatal("disabled shell check succeeded")
		}
	})
	t.Run("sandboxed check uses proposed copy", func(t *testing.T) {
		t.Parallel()
		if testing.Short() {
			t.Skip("sandbox integration")
		}
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		sandbox, err := NewWithConfig(dir, EngineConfig{ShellMode: ShellModeSandboxed})
		if err != nil {
			t.Skipf("sandbox unavailable: %v", err)
		}
		t.Cleanup(func() { _ = sandbox.Close() })
		if err := sandbox.checkProposal(t.Context(), record, args("command", "grep -qx 'new a' a.txt", "timeout", 5)); err != nil {
			t.Fatal(err)
		}
		if record.Check == nil || !record.Check.Passed {
			t.Fatalf("check = %+v", record.Check)
		}
		proposalTestContent(t, dir, "a.txt", "old a")
		if err := sandbox.checkProposal(t.Context(), record, args("command", "cat "+filepath.Join(dir, "a.txt"), "timeout", 5)); err != nil {
			t.Fatal(err)
		}
		if record.Check.Passed {
			t.Fatal("read original workspace through absolute path")
		}
		if err := sandbox.checkProposal(t.Context(), record, args("command", "printf changed > a.txt", "timeout", 5)); err != nil {
			t.Fatal(err)
		}
		if record.Check.Passed {
			t.Fatal("rewritten source passed")
		}
		proposalTestContent(t, dir, "a.txt", "old a")
	})
	t.Run("launch policy is retained", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		sandbox, err := NewWithConfig(dir, EngineConfig{ShellMode: ShellModeSandboxed})
		if err != nil {
			t.Skipf("sandbox unavailable: %v", err)
		}
		t.Cleanup(func() { _ = sandbox.Close() })
		sandbox.launchPolicy = &launchPolicy{decisions: map[string]launchDecision{"true": launchDeny}}
		if err := sandbox.checkProposal(t.Context(), record, args("command", "true")); err != nil {
			t.Fatal(err)
		}
		if record.Check.Passed || !strings.Contains(record.Check.Output, "launch policy") {
			t.Fatalf("check = %+v", record.Check)
		}
	})
	t.Run("discard frees bounded storage", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		first := proposalTestPrepare(t, e, dir)
		for range proposalMaxRecords - 1 {
			proposalTestPrepare(t, e, dir)
		}
		_, err := e.prepareProposal(args("files", []any{args("path", "a.txt", "if_checksum", sha256HexBytes([]byte("old a")), "content", "another")}))
		if err == nil {
			t.Fatal("proposal count cap bypassed")
		}
		if _, err := e.changeProposal(t.Context(), args("action", "discard", "proposal_id", first.ID)); err != nil {
			t.Fatal(err)
		}
		proposalTestPrepare(t, e, dir)
	})
	t.Run("manifest corruption fails closed", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		record := proposalTestPrepare(t, e, dir)
		record.Files[0].Content = []byte("corrupt")
		if err := e.saveProposal(record); err != nil {
			t.Fatal(err)
		}
		if _, err := e.loadProposal(record.ID); err == nil {
			t.Fatal("corrupted content accepted")
		}
	})
	t.Run("oversized input count is rejected", func(t *testing.T) {
		t.Parallel()
		e, dir := proposalTestEngine(t)
		writeTestFile(t, dir, "a.txt", "old a")
		inputs := make([]any, proposalMaxFiles)
		for index := range inputs {
			inputs[index] = "a.txt"
		}
		_, err := e.prepareProposal(args("files", []any{args("path", "a.txt", "if_checksum", sha256HexBytes([]byte("old a")), "content", "new")}, "inputs", inputs))
		if err == nil {
			t.Fatal("oversized input count accepted")
		}
	})
}

func proposalTestEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	e, err := NewWithConfig(dir, EngineConfig{ShellMode: ShellModeDisabled})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e, e.workDir
}

func proposalTestPrepare(t *testing.T, e *Engine, dir string) *changeProposalRecord {
	t.Helper()
	writeTestFile(t, dir, "a.txt", "old a")
	writeTestFile(t, dir, "b.txt", "old b")
	writeTestFile(t, dir, "fixture.txt", "fixture")
	files := []any{
		args("path", "a.txt", "if_checksum", sha256HexBytes([]byte("old a")), "content", "new a"),
		args("path", "b.txt", "if_checksum", sha256HexBytes([]byte("old b")), "content", "new b"),
	}
	result, err := e.changeProposal(t.Context(), args("action", "prepare", "files", files, "inputs", []any{"fixture.txt"}))
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		ID string `json:"proposal_id"`
	}
	if decodeErr := json.Unmarshal([]byte(result.Text), &view); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	record, err := e.loadProposal(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// Synthetic evidence isolates apply's manifest and publication guards. The
// sandbox integration subtest exercises creation of actual check evidence.
func proposalTestPassedCheck(t *testing.T, e *Engine, record *changeProposalRecord) {
	t.Helper()
	record.State = "checked"
	record.Check = &proposalCheck{Passed: true, ManifestSHA256: record.ManifestSHA256, Command: "fixture"}
	if err := e.saveProposal(record); err != nil {
		t.Fatal(err)
	}
}

func proposalTestContent(t *testing.T, dir, path, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, path))
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q, %v, want %q", path, data, err, want)
	}
}
