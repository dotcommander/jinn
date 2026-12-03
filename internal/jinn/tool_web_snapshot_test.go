package jinn

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dotcommander/jinn/internal/webfetch"
)

func snapshotEngine(t *testing.T, cfg webfetch.Config) *Engine {
	t.Helper()
	cfg.SnapshotDir = t.TempDir()
	engine, err := NewWithConfig(t.TempDir(), EngineConfig{Web: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

func TestWebFetchPersistSnapshotThenWebContent(t *testing.T) {
	t.Parallel()
	reader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = w.Write([]byte("# Title\nSnapshot body line.\n"))
	}))
	t.Cleanup(reader.Close)
	engine := snapshotEngine(t, webfetch.Config{
		AllowPrivateNetworks: true,
		ReaderEndpoint:       reader.URL,
		JinaAPIKey:           "local-test",
	})

	result, _, err := engine.Dispatch(context.Background(), "web", args("action", "fetch",
		"url", reader.URL+"/target",
		"persist_snapshot", true,
	))
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if result.Meta["outcome"] != webfetch.OutcomeContent {
		t.Fatalf("outcome meta = %#v", result.Meta)
	}
	snapshot, ok := result.Meta["snapshot"].(webfetch.SnapshotInfo)
	if !ok || snapshot.Status != "stored" || snapshot.ID == "" {
		t.Fatalf("snapshot meta = %#v", result.Meta["snapshot"])
	}

	content, _, err := engine.Dispatch(context.Background(), "web", args("action", "content",
		"snapshot_id", snapshot.ID,
	))
	if err != nil {
		t.Fatalf("web content: %v", err)
	}
	if !strings.Contains(content.Text, "Snapshot body line.") {
		t.Fatalf("web content text = %q", content.Text)
	}
	if content.Meta["kind"] != "document" {
		t.Fatalf("web content meta = %#v", content.Meta)
	}

	// Unknown ids produce the distinct not-found error.
	_, _, err = engine.Dispatch(context.Background(), "web", args("action", "content",
		"snapshot_id", "0123456789abcdef0123456789abcdef",
	))
	var coded *ErrWithSuggestion
	if !errors.As(err, &coded) || coded.Code != webfetch.ErrorCodeSnapshotNotFound {
		t.Fatalf("unknown snapshot error = %#v, want snapshot_not_found", err)
	}
}

func TestWebSearchPersistSnapshotAndSummary(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"Go","url":"https://go.dev","highlights":["The Go language."],"publishedDate":"2026-01-01"}]}`))
	}))
	t.Cleanup(server.Close)
	engine := snapshotEngine(t, webfetch.Config{
		AllowPrivateNetworks: true,
		ExaAPIKey:            "test",
		ExaSearchEndpoint:    server.URL,
		SearchProvider:       "exa",
	})

	result, _, err := engine.Dispatch(context.Background(), "web", args("action", "search",
		"query", "go",
		"workflow", "extractive_summary",
		"persist_snapshot", true,
	))
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	var decoded struct {
		Results []struct {
			Title string `json:"title"`
		} `json:"results"`
		Summary *struct {
			Status    string `json:"status"`
			Citations []int  `json:"citations"`
		} `json:"summary"`
	}
	if unmarshalErr := json.Unmarshal([]byte(result.Text), &decoded); unmarshalErr != nil {
		t.Fatalf("unmarshal: %v", unmarshalErr)
	}
	if len(decoded.Results) != 1 || decoded.Summary == nil || decoded.Summary.Status != "ok" {
		t.Fatalf("result = %s", result.Text)
	}
	snapshot, ok := result.Meta["snapshot"].(webfetch.SnapshotInfo)
	if !ok || snapshot.Status != "stored" {
		t.Fatalf("snapshot meta = %#v", result.Meta["snapshot"])
	}

	content, _, err := engine.Dispatch(context.Background(), "web", args("action", "content",
		"snapshot_id", snapshot.ID,
		"item", float64(0),
	))
	if err != nil {
		t.Fatalf("web content: %v", err)
	}
	if !strings.Contains(content.Text, "https://go.dev") {
		t.Fatalf("web content text = %q", content.Text)
	}
}

func TestSourceCheckDispatch(t *testing.T) {
	t.Parallel()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = w.Write([]byte("# Doc\nRate limits apply here.\n"))
	}))
	t.Cleanup(target.Close)
	engine := snapshotEngine(t, webfetch.Config{
		AllowPrivateNetworks: true,
		JinaAPIKey:           "test",
		ReaderEndpoint:       target.URL,
	})

	result, _, err := engine.Dispatch(context.Background(), "web", args("action", "check",
		"urls", []any{target.URL + "/page"},
		"terms", []any{"Rate limits", "absent term"},
	))
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	var decoded struct {
		Sources []struct {
			Terms []struct {
				Term   string `json:"term"`
				Status string `json:"status"`
			} `json:"terms"`
		} `json:"sources"`
	}
	if unmarshalErr := json.Unmarshal([]byte(result.Text), &decoded); unmarshalErr != nil {
		t.Fatalf("unmarshal: %v", unmarshalErr)
	}
	if len(decoded.Sources) != 1 || len(decoded.Sources[0].Terms) != 2 {
		t.Fatalf("result = %s", result.Text)
	}
	if decoded.Sources[0].Terms[0].Status != "exact_match" || decoded.Sources[0].Terms[1].Status != "not_found" {
		t.Fatalf("terms = %+v", decoded.Sources[0].Terms)
	}
}

func TestWebSearchEngineFailures(t *testing.T) {
	for _, tc := range []struct {
		name, query                    string
		fallback, combine, wantFailure bool
	}{
		{name: "clean empty", query: "clean"},
		{name: "terminal timeout", query: "timeout", wantFailure: true},
		{name: "clean fallback", query: "clean", fallback: true},
		{name: "timeout then fallback", query: "timeout", fallback: true, wantFailure: true},
		{name: "combined search", query: "timeout", fallback: true, combine: true, wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var searxCalls, braveCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/searxng":
					searxCalls.Add(1)
					if r.URL.Query().Get("q") == "timeout" {
						_, _ = w.Write([]byte(`{"results":[],"unresponsive_engines":[null,["short"],["example-engine","timeout"]]}`))
					} else {
						_, _ = w.Write([]byte(`{"results":[]}`))
					}
				case "/brave":
					braveCalls.Add(1)
					_, _ = w.Write([]byte(`{"web":{"results":[{"url":"https://example.com/result","title":"Hit"}]}}`))
				}
			}))
			t.Cleanup(server.Close)
			cfg := webfetch.Config{AllowPrivateNetworks: true, SearchProvider: "searxng", SearXNGSearchEndpoint: server.URL + "/searxng", SearchEndpoint: server.URL + "/brave", BraveAPIKey: "test"}
			var wantHits int
			if tc.fallback {
				cfg.SearchProvider = "searxng,brave"
				wantHits = 1
			}
			e := snapshotEngine(t, cfg)
			result, _, err := e.Dispatch(t.Context(), "web", args("action", "search", "query", tc.query, "combine", tc.combine, "persist_snapshot", true))
			if err != nil {
				t.Fatal(err)
			}
			snap := result.Meta["snapshot"].(webfetch.SnapshotInfo)
			saved, _, err := e.Dispatch(t.Context(), "web", args("action", "content", "snapshot_id", snap.ID))
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{result.Text, saved.Text} {
				var resp webfetch.SearchResponse
				if err := json.Unmarshal([]byte(text), &resp); err != nil {
					t.Fatal(err)
				}
				if len(resp.Results) != wantHits || (wantHits == 1 && resp.Results[0].URL != "https://example.com/result") {
					t.Fatalf("hits: %s", text)
				}
				if tc.fallback && (len(resp.Fallbacks) != 1 || resp.Fallbacks[0].Provider != "searxng" || resp.Fallbacks[0].Category != "empty") {
					t.Fatalf("fallback: %s", text)
				}
				if tc.wantFailure {
					want := webfetch.SearchEngineFailure{Provider: "searxng", Engine: "example-engine", Reason: "timeout"}
					if len(resp.EngineFailures) != 1 || resp.EngineFailures[0] != want {
						t.Fatalf("engine failure: %s", text)
					}
				} else if strings.Contains(text, "\"engine_failures\"") {
					t.Fatalf("unexpected diagnostics: %s", text)
				}
			}
			if searxCalls.Load() != 1 || int(braveCalls.Load()) != wantHits {
				t.Fatalf("unexpected provider calls: searxng=%d brave=%d", searxCalls.Load(), braveCalls.Load())
			}
		})
	}
}
