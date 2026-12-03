package jinn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func testSpanRef(path, content string, start, end int) map[string]any {
	digest := sha256.Sum256([]byte(content))
	endLine := strings.Count(content[:end], "\n") + 1
	if end > start && content[end-1] == '\n' {
		endLine--
	}
	return map[string]any{
		"path": path, "sha256": hex.EncodeToString(digest[:]),
		"start_byte": float64(start), "end_byte": float64(end),
		"start_line": float64(strings.Count(content[:start], "\n") + 1),
		"end_line":   float64(endLine),
	}
}

func dispatchSpanEdit(t *testing.T, e *Engine, request map[string]any) (*ToolResult, error) {
	t.Helper()
	// Marshal through JSON so tests exercise the public argument representation.
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if decodeErr := json.Unmarshal(encoded, &decoded); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	result, _, err := e.Dispatch(context.Background(), "edit_file", decoded)
	return result, err
}

func assertSpanFile(t *testing.T, dir, path, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, path))
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, error %v, want %q", path, got, err, want)
	}
}

func TestSpanEditSecondBlockPreviewApplyUndo(t *testing.T) {
	// Undo storage is isolated through process-global configuration.
	e, dir := undoEngine(t)
	e.requireMutationPreconditions = true
	original := "same\nblock\nseparator\nsame\nblock\n"
	writeTestFile(t, dir, "blocks.txt", original)
	start := strings.LastIndex(original, "same")
	ref := testSpanRef("blocks.txt", original, start, len(original))
	request := args("target_ref", ref, "new_text", "changed\n", "dry_run", true)
	preview, err := dispatchSpanEdit(t, e, request)
	if err != nil || !strings.Contains(preview.Text, "+ changed") {
		t.Fatalf("preview = %v, %v", preview, err)
	}
	assertSpanFile(t, dir, "blocks.txt", original)
	request["dry_run"] = false
	result, err := dispatchSpanEdit(t, e, request)
	if err != nil {
		t.Fatal(err)
	}
	updated := original[:start] + "changed\n"
	assertSpanFile(t, dir, "blocks.txt", updated)
	digest := sha256.Sum256([]byte(updated))
	_, err = e.undoTool(args("action", "restore", "id", result.Meta["undo_id"], "if_checksum", hex.EncodeToString(digest[:])))
	if err != nil {
		t.Fatal(err)
	}
	assertSpanFile(t, dir, "blocks.txt", original)
}

func TestSpanCopyPreservesExactBytes(t *testing.T) {
	t.Parallel()
	for _, position := range []string{"replace", "before", "after"} {
		t.Run(position, func(t *testing.T) {
			t.Parallel()
			e, dir := testEngine(t)
			e.requireMutationPreconditions = true
			source := "prefix\r\n\tπ\r\n終わり"
			selected := "\tπ\r\n終わり"
			destination := "left\r\nright"
			writeTestFile(t, dir, "source.txt", source)
			writeTestFile(t, dir, "target.txt", destination)
			ref := testSpanRef("target.txt", destination, 6, len(destination))
			_, err := dispatchSpanEdit(t, e, args("target_ref", ref, "source_ref", testSpanRef("source.txt", source, 8, len(source)), "position", position))
			if err != nil {
				t.Fatal(err)
			}
			want := "left\r\n" + selected
			if position == "before" {
				want += "right"
			}
			if position == "after" {
				want = destination + selected
			}
			assertSpanFile(t, dir, "target.txt", want)
			assertSpanFile(t, dir, "source.txt", source)
		})
	}
}

func TestSpanCopyEmptyAndSameFile(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "empty.txt", "")
	writeTestFile(t, dir, "source.txt", "one\ntwo")
	_, err := dispatchSpanEdit(t, e, args("target_ref", testSpanRef("empty.txt", "", 0, 0), "source_ref", testSpanRef("source.txt", "one\ntwo", 0, 4)))
	if err != nil {
		t.Fatal(err)
	}
	assertSpanFile(t, dir, "empty.txt", "one\n")
	_, err = dispatchSpanEdit(t, e, args("target_ref", testSpanRef("source.txt", "one\ntwo", 4, 7), "source_ref", testSpanRef("source.txt", "one\ntwo", 0, 4), "position", "after"))
	if err != nil {
		t.Fatal(err)
	}
	assertSpanFile(t, dir, "source.txt", "one\ntwoone\n")
}

func TestSpanEditStaleReferencesPreserveChanges(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"source", "target"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			e, dir := testEngine(t)
			original := "selected\nother\n"
			for _, name := range []string{"source", "target"} {
				writeTestFile(t, dir, name+".txt", original)
			}
			request := args("target_ref", testSpanRef("target.txt", original, 0, 9), "source_ref", testSpanRef("source.txt", original, 0, 9))
			changed := "selected\nexternal\n"
			writeTestFile(t, dir, role+".txt", changed)
			_, err := dispatchSpanEdit(t, e, request)
			code, _ := ErrorDetails(err)
			var detailed *ErrWithSuggestion
			if code != ErrCodeStaleFile || !strings.Contains(err.Error(), role+".txt") || !errors.As(err, &detailed) || detailed.NextCall == nil || detailed.NextCall.Arguments["include_span_refs"] != true || detailed.NextCall.Arguments["path"] != role+".txt" {
				t.Fatalf("error %v, code %q, recovery %v", err, code, detailed)
			}
			assertSpanFile(t, dir, role+".txt", changed)
			if role == "source" {
				assertSpanFile(t, dir, "target.txt", original)
			}
		})
	}
}

func TestSpanEditRejectsPartialOrMislabelledLines(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"partial_start", "partial_end", "wrong_lines"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, dir := testEngine(t)
			writeTestFile(t, dir, "target.txt", "first\nsecond\n")
			ref := testSpanRef("target.txt", "first\nsecond\n", 0, 6)
			switch name {
			case "partial_start":
				ref["start_byte"] = float64(1)
			case "partial_end":
				ref["end_byte"] = float64(2)
			case "wrong_lines":
				ref["end_line"] = float64(2)
			}
			_, err := dispatchSpanEdit(t, e, args("target_ref", ref, "new_text", "changed"))
			code, _ := ErrorDetails(err)
			if code != ErrCodeInvalidArgs {
				t.Fatalf("error = %v, code %q", err, code)
			}
			assertSpanFile(t, dir, "target.txt", "first\nsecond\n")
		})
	}
}

func TestSpanEditPreviewNewlineAndLongLine(t *testing.T) {
	t.Parallel()
	for _, original := range []string{"line", "line\n", strings.Repeat("x", DefaultMaxBytes*2)} {
		t.Run(strconv.Itoa(len(original)), func(t *testing.T) {
			t.Parallel()
			e, dir := testEngine(t)
			writeTestFile(t, dir, "target.txt", original)
			replacement := strings.TrimSuffix(original, "\n")
			if replacement == original {
				replacement += "\n"
			}
			preview, err := dispatchSpanEdit(t, e, args("target_ref", testSpanRef("target.txt", original, 0, len(original)), "new_text", replacement, "dry_run", true))
			if err != nil {
				t.Fatal(err)
			}
			if len(preview.Text) > DefaultMaxBytes || !strings.Contains(preview.Text, "--- target.txt") {
				t.Fatalf("preview length %d or header invalid", len(preview.Text))
			}
			if len(original) < DefaultMaxBytes && !strings.Contains(preview.Text, "No newline at end of file") {
				t.Fatalf("newline difference omitted: %s", preview.Text)
			}
			assertSpanFile(t, dir, "target.txt", original)
		})
	}
}

func TestSpanCopyRechecksSourceBeforePublication(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "source.txt", "source")
	writeTestFile(t, dir, "target.txt", "target")
	e.snapshotPreparedHook = func() { writeTestFile(t, dir, "source.txt", "external") }
	_, err := dispatchSpanEdit(t, e, args("target_ref", testSpanRef("target.txt", "target", 0, 6), "source_ref", testSpanRef("source.txt", "source", 0, 6)))
	code, _ := ErrorDetails(err)
	if code != ErrCodeStaleFile {
		t.Fatalf("error = %v, code %q", err, code)
	}
	assertSpanFile(t, dir, "target.txt", "target")
	assertSpanFile(t, dir, "source.txt", "external")
}

func TestSpanEditRejectsInvalidReferencesAndBlockedPaths(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		path string
		end  int
	}{
		{name: "outside", path: "../outside", end: 3},
		{name: "sensitive", path: ".env", end: 3},
		{name: "bounds", path: "target.txt", end: 999},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			e, dir := testEngine(t)
			writeTestFile(t, dir, "target.txt", "old")
			ref := testSpanRef("target.txt", "old", 0, 3)
			ref["path"] = test.path
			ref["end_byte"] = float64(test.end)
			_, err := dispatchSpanEdit(t, e, args("target_ref", ref, "new_text", "new"))
			if err == nil {
				t.Fatal("invalid reference accepted")
			}
			assertSpanFile(t, dir, "target.txt", "old")
		})
	}
}
