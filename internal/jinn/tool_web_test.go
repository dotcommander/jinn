package jinn

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dotcommander/jinn/internal/webfetch"
)

func TestWebToolsAreNetworkOnlyAndMapCodedErrors(t *testing.T) {
	t.Parallel()
	engine, err := NewWithConfig(t.TempDir(), EngineConfig{Web: webfetch.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	if _, _, err := engine.Dispatch(context.Background(), "web", args("action", "fetch", "url", "http://127.0.0.1/")); err == nil {
		t.Fatal("web fetch accepted a private target")
	} else {
		var coded *ErrWithSuggestion
		if !errors.As(err, &coded) || coded.Code != webfetch.ErrorCodePrivateNetwork {
			t.Fatalf("web fetch error = %#v, want private-network coded error", err)
		}
	}
	if _, _, err := engine.Dispatch(context.Background(), "web", args("action", "search", "query", "jinn")); err == nil {
		t.Fatal("web search accepted missing provider credentials")
	} else {
		var coded *ErrWithSuggestion
		if !errors.As(err, &coded) || coded.Code != webfetch.ErrorCodeMissingAPIKey {
			t.Fatalf("web search error = %#v, want missing-key coded error", err)
		}
	}
}

func TestWebFetchProjectsAndPaginatesLocalResult(t *testing.T) {
	t.Parallel()
	reader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = w.Write([]byte("# First\nbody\n## Second\n"))
	}))
	t.Cleanup(reader.Close)
	engine, err := NewWithConfig(t.TempDir(), EngineConfig{Web: webfetch.Config{
		AllowPrivateNetworks: true,
		ReaderEndpoint:       reader.URL,
		JinaAPIKey:           "local-test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	result, _, err := engine.Dispatch(context.Background(), "web", args("action", "fetch",
		"url", reader.URL+"/target",
		"format", "headings",
		"max_lines", float64(1),
	))
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if result.Text != "# First\n" {
		t.Fatalf("Text = %q", result.Text)
	}
	if result.Meta["format"] != "headings" || result.Meta["truncated"] != true || result.Meta["truncated_by"] != "lines" {
		t.Fatalf("projection meta = %#v", result.Meta)
	}
	if result.Meta["next_start_line"] != 1 || result.Meta["total_lines"] != 2 || result.Meta["output_lines"] != 1 {
		t.Fatalf("pagination meta = %#v", result.Meta)
	}
}

func TestWebFetchReturnsImageContentBlock(t *testing.T) {
	t.Parallel()
	body := []byte("fake-webp-bytes")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	engine, err := NewWithConfig(t.TempDir(), EngineConfig{Web: webfetch.Config{AllowPrivateNetworks: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	result, _, err := engine.Dispatch(context.Background(), "web", args("action", "fetch", "url", server.URL+"/cover.webp"))
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Type != "image" || result.Content[0].MimeType != "image/webp" || result.Content[0].Data == "" {
		t.Fatalf("Content = %#v", result.Content)
	}
	if result.Meta["converter"] != "image" || result.Meta["image_bytes"] != len(body) {
		t.Fatalf("Meta = %#v", result.Meta)
	}
}

func TestWebFetchRejectsRawNonMarkdownProjection(t *testing.T) {
	t.Parallel()
	engine, err := NewWithConfig(t.TempDir(), EngineConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	_, _, err = engine.Dispatch(context.Background(), "web", args("action", "fetch",
		"url", "https://example.com",
		"raw", true,
		"format", "headings",
	))
	var coded *ErrWithSuggestion
	if !errors.As(err, &coded) || coded.Code != webfetch.ErrorCodeInvalidArgument {
		t.Fatalf("error = %#v", err)
	}
}

func TestWebSearchSchemaMatchesHighlightSentenceLimit(t *testing.T) {
	t.Parallel()
	if err := validateToolArgs("web", args("action", "search", "query", "jinn", "highlight_sentences", float64(10))); err != nil {
		t.Fatalf("10 rejected: %v", err)
	}
	if err := validateToolArgs("web", args("action", "search", "query", "jinn", "highlight_sentences", float64(11))); err == nil {
		t.Fatal("11 accepted")
	}
}

func TestNetworkToolNamesAndReadOnlySurface(t *testing.T) {
	t.Parallel()
	got := NetworkToolNames()
	if len(got) != 1 || got[0] != "web" {
		t.Fatalf("NetworkToolNames() = %v", got)
	}
	for _, name := range ReadOnlyToolNames() {
		if name == "web" {
			t.Fatalf("read-only surface includes %q", name)
		}
	}
}

func TestRunPlanRejectsWebToolsInEveryPhase(t *testing.T) {
	t.Parallel()
	for _, mutates := range []bool{false, true} {
		err := validatePlan(&PlanTree{Root: "root", Nodes: []PlanNode{{ID: "root", Mutates: mutates, Commands: []PlanOp{{Tool: "web", Args: args("action", "fetch", "url", "https://example.com")}}}}})
		if err == nil {
			t.Fatalf("mutates=%v accepted web tool", mutates)
		}
		var coded *ErrWithSuggestion
		if !errors.As(err, &coded) || coded.Code != ErrCodePlanInvalid {
			t.Fatalf("mutates=%v error = %#v", mutates, err)
		}
	}
}
