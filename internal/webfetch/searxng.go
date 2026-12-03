package webfetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// searxngProvider is the keyless self-hosted search backend. It queries a
// user-run SearXNG instance's JSON search API (GET /search?format=json);
// the instance must have "json" enabled under search.formats in its
// settings.yml. An optional Bearer key authenticates reverse-proxied
// instances; without one the provider is still usable.
type searxngProvider struct {
	client   *Client
	endpoint string
	apiKey   string
}

func (p searxngProvider) name() string { return providerSearXNG }

type searxngResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Content string `json:"content"`
}

type searxngResponse struct {
	Results             []searxngResult `json:"results"`
	UnresponsiveEngines json.RawMessage `json:"unresponsive_engines"`
}

func (p searxngProvider) search(ctx context.Context, req SearchRequest) (providerSearchResult, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return providerSearchResult{}, newCodedError(errors.New("search query is required"), ErrorCodeInvalidArgument, "provide a non-empty search query")
	}
	limit := req.Limit
	if limit == 0 {
		limit = DefaultSearchLimit
	}
	if limit < 1 || limit > MaxSearchLimit {
		return providerSearchResult{}, newCodedError(fmt.Errorf("search limit must be between 1 and %d", MaxSearchLimit), ErrorCodeInvalidArgument, fmt.Sprintf("choose a limit from 1 to %d", MaxSearchLimit))
	}

	endpoint, err := url.Parse(p.endpoint)
	if err != nil {
		return providerSearchResult{}, newCodedError(fmt.Errorf("parse search endpoint: %w", err), ErrorCodeInvalidArgument, "configure a valid search endpoint")
	}
	params := endpoint.Query()
	params.Set("q", braveSearchQuery(query, req.IncludeDomains))
	params.Set("format", "json")
	params.Set("safesearch", "0")
	endpoint.RawQuery = params.Encode()

	headers := make(http.Header)
	headers.Set("Accept", "application/json")
	if strings.TrimSpace(p.apiKey) != "" {
		headers.Set(headerAuthorization, "Bearer "+strings.TrimSpace(p.apiKey))
	}
	resp, err := p.client.Get(ctx, endpoint.String(), headers)
	if err != nil {
		return providerSearchResult{}, searxngSearchError(err)
	}

	var payload searxngResponse
	if err := decodeJSON(resp.Body, &payload, "SearXNG search"); err != nil {
		return providerSearchResult{}, err
	}
	results := make([]SearchResult, 0, min(len(payload.Results), limit))
	for _, result := range payload.Results {
		if len(results) == limit {
			break
		}
		results = append(results, SearchResult{
			Title:       result.Title,
			URL:         result.URL,
			Description: result.Content,
			Highlights:  braveHighlights(req.IncludeHighlights, result.Content),
		})
	}
	response := providerSearchResult{hits: results}
	if len(results) == 0 {
		response.engineFailures = searxngEngineFailures(payload.UnresponsiveEngines)
	}
	return response, nil
}

// Engine failure details are advisory. Ignore malformed entries without
// changing the outcome or issuing another request.
func searxngEngineFailures(raw json.RawMessage) []SearchEngineFailure {
	const maxEntries = 16
	var entries []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var failures []SearchEngineFailure
	for _, entry := range entries {
		var pair []string
		if json.Unmarshal(entry, &pair) != nil || len(pair) != 2 {
			continue
		}
		engine, reason := diagnosticLabel(pair[0]), diagnosticLabel(pair[1])
		if engine == "" || reason == "" {
			continue
		}
		failures = append(failures, SearchEngineFailure{Provider: providerSearXNG, Engine: engine, Reason: reason})
		if len(failures) == maxEntries {
			break
		}
	}
	return failures
}

func diagnosticLabel(value string) string {
	const maxRunes = 128
	value = strings.Join(strings.Fields(SanitizeText(value)), " ")
	runes := []rune(value)
	return string(runes[:min(len(runes), maxRunes)])
}

// searxngSearchError maps SearXNG's two common non-2xx responses to
// actionable suggestions: 401 means reverse-proxy auth rejected the Bearer
// key; 403 from a default instance almost always means JSON output is
// disabled. Other errors pass through unchanged.
func searxngSearchError(err error) error {
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		return fmt.Errorf("SearXNG search request: %w", err)
	}
	switch httpErr.StatusCode {
	case http.StatusUnauthorized:
		return newCodedError(httpErr, ErrorCodeAuthentication, "check the SearXNG reverse-proxy auth or SEARXNG_API_KEY")
	case http.StatusForbidden:
		return newCodedError(httpErr, ErrorCodeUpstreamHTTP, "enable 'json' under search.formats in the SearXNG settings.yml")
	default:
		return fmt.Errorf("SearXNG search request: %w", err)
	}
}
