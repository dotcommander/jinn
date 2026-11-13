package jinn

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestMultiReadChecksumUnchanged(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	data := "first\nsecond\nthird\n"
	writeTestFile(t, dir, "a.txt", data)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	result, _, err := e.Dispatch(context.Background(), "multi_read", args("files", []interface{}{
		map[string]interface{}{"path": "a.txt", "if_checksum": digest, "include_checksum": true},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var got multiReadResult
	if err := json.Unmarshal([]byte(result.Text), &got); err != nil {
		t.Fatal(err)
	}
	if got.Unchanged["a.txt"] != digest || len(got.Files) != 0 || len(got.Checksums) != 0 {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func TestMultiReadChecksumMixedWindow(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	data := "first\nsecond\nthird\n"
	writeTestFile(t, dir, "unchanged.txt", data)
	writeTestFile(t, dir, "window.txt", data)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	result, _, err := e.Dispatch(context.Background(), "multi_read", args("files", []interface{}{
		map[string]interface{}{"path": "unchanged.txt", "if_checksum": digest},
		map[string]interface{}{"path": "window.txt", "include_checksum": true, "start_line": float64(2), "end_line": float64(2)},
		map[string]interface{}{"path": "missing.txt", "include_checksum": true},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var got multiReadResult
	if err := json.Unmarshal([]byte(result.Text), &got); err != nil {
		t.Fatal(err)
	}
	if got.Unchanged["unchanged.txt"] != digest || got.Checksums["window.txt"] != digest || len(got.Files) != 1 || got.Errors["missing.txt"].ErrorCode != ErrCodeFileNotFound {
		t.Fatalf("unexpected result: %+v", got)
	}
	if content := got.Files["window.txt"]; !strings.Contains(content, "second") || strings.Contains(content, "first") || strings.Contains(content, "third") {
		t.Fatalf("unexpected window: %q", content)
	}
}

func TestMultiReadChecksumAbsent(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "a.txt", "alpha\n")
	result, _, err := e.Dispatch(context.Background(), "multi_read", args("files", []interface{}{
		map[string]interface{}{"path": "a.txt"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(result.Text), &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"checksums", "unchanged"} {
		if _, ok := fields[key]; ok {
			t.Errorf("unexpected %s in %s", key, result.Text)
		}
	}
}
