package jinn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrientProjectCitedTopic(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "cmd/main.go", "package main\nfunc runWebSearch() {}\n")
	writeTestFile(t, dir, "internal/search.go", "package search\nfunc webSearch() string { return \"empty\" }\n")
	writeTestFile(t, dir, "internal/search_test.go", "package search\nfunc TestWebSearchEmpty() {}\n")
	writeTestFile(t, dir, "internal/unrelated.go", "package search\nfunc other() {}\n")
	result := readOrientation(t, e, args("topic", "web_search"))
	for _, citations := range [][]orientationCitation{result.Entrypoints, result.Implementation, result.Tests} {
		if len(citations) != 1 {
			t.Fatalf("citations = %+v", citations)
		}
		citation := citations[0]
		data, err := os.ReadFile(filepath.Join(dir, citation.Path))
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		if citation.SHA256 != hex.EncodeToString(digest[:]) {
			t.Fatalf("wrong digest for %s", citation.Path)
		}
		lines := strings.Split(string(data), "\n")
		if citation.Excerpt != strings.Join(lines[citation.Line-1:citation.EndLine], "\n") {
			t.Fatalf("wrong citation: %+v", citation)
		}
	}
	if result.Method != "lexical_candidates" || result.Coverage.Truncated {
		t.Fatalf("result = %+v", result)
	}
	first, err := e.orientProject(t.Context(), args("topic", "web_search"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.orientProject(t.Context(), args("topic", "web_search"))
	if err != nil {
		t.Fatal(err)
	}
	if first.Text != second.Text {
		t.Fatal("orientation changed for unchanged inputs")
	}
}

func TestOrientProjectScopeAndExclusions(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "src/feature.py", "def tokenRefresh():\n    pass\n")
	writeTestFile(t, dir, "src/tests/test_feature.py", "def test_token_refresh():\n    pass\n")
	writeTestFile(t, dir, "other/main.py", "def tokenRefresh():\n    pass\n")
	for _, path := range []string{"src/.hidden.py", "src/.git/secret.py", "src/node_modules/secret.js", "src/dist/secret.js"} {
		writeTestFile(t, dir, path, "token_refresh\n")
	}
	if err := os.Symlink(filepath.Join(dir, "other/main.py"), filepath.Join(dir, "src/link.py")); err != nil {
		t.Fatal(err)
	}
	result := readOrientation(t, e, args("topic", "token_refresh", "path", "src"))
	if result.Path != "src" || len(result.Implementation) != 1 || result.Implementation[0].Path != "src/feature.py" || len(result.Tests) != 1 || result.Coverage.FilesScanned != 2 {
		t.Fatalf("result = %+v", result)
	}
}

func TestOrientProjectBoundsAndMissingEvidence(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "large.go", strings.Repeat("x", orientFileBytes+1))
	writeTestFile(t, dir, "ordinary.go", "package ordinary\n")
	result := readOrientation(t, e, args("topic", "unseen"))
	if result.Coverage.FilesSkipped != 1 || result.Coverage.FilesScanned != 1 || len(result.Gaps) < 4 {
		t.Fatalf("result = %+v", result)
	}
	for _, topic := range []string{"", "___", strings.Repeat("x", 257)} {
		if _, err := e.orientProject(t.Context(), args("topic", topic)); err == nil {
			t.Fatalf("accepted invalid topic %q", topic)
		}
	}
	if _, err := e.orientProject(t.Context(), args("topic", "x", "path", "../outside")); err == nil {
		t.Fatal("accepted path outside workspace")
	}
	if _, err := e.orientProject(t.Context(), args("topic", "x", "path", "ordinary.go")); err == nil {
		t.Fatal("accepted file as search directory")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.orientProject(ctx, args("topic", "unseen")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestOrientationJavaScriptEntrypoint(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "src/index.ts", "export function refreshToken() {}\n")
	writeTestFile(t, dir, "src/index.test.ts", "test('refreshToken', () => {});\n")
	result := readOrientation(t, e, args("topic", "refreshToken"))
	if len(result.Entrypoints) != 1 || len(result.Tests) != 1 {
		t.Fatalf("result = %+v", result)
	}
}

func TestOrientProjectProseTopic(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "internal/tool_web.go", "package sample\nfunc (e *Engine) dispatchWebSearch() {}\n")
	writeTestFile(t, dir, "internal/search.go", "package sample\nfunc searchFallbackOnEmpty() {}\n")
	writeTestFile(t, dir, "internal/search_test.go", "package sample\n// how web_search handles an empty response\nfunc TestSearchFallsBackOnEmpty() {}\n")
	result := readOrientation(t, e, args("topic", "how web_search handles an empty response"))
	if len(result.Entrypoints) != 1 || result.Entrypoints[0].Path != "internal/tool_web.go" {
		t.Fatalf("entrypoints = %+v", result.Entrypoints)
	}
	if len(result.Implementation) != 1 || result.Implementation[0].Path != "internal/search.go" {
		t.Fatalf("implementation = %+v", result.Implementation)
	}
	if len(result.Tests) != 1 || !strings.Contains(result.Tests[0].Excerpt, "TestSearchFallsBackOnEmpty") || result.Tests[0].EndLine != 4 {
		t.Fatalf("tests = %+v", result.Tests)
	}
}

func readOrientation(t *testing.T, e *Engine, arguments map[string]any) orientationResult {
	t.Helper()
	toolResult, err := e.orientProject(t.Context(), arguments)
	if err != nil {
		t.Fatal(err)
	}
	var result orientationResult
	if err := json.Unmarshal([]byte(toolResult.Text), &result); err != nil {
		t.Fatal(err)
	}
	return result
}
