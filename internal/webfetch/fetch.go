package webfetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Service owns the configured fetch, search, cache, and lazy renderer lifecycle.
type Service struct {
	client     Client
	reader     readerProvider
	readerMode string
	search     searchProvider
	// searchChain is the ordered provider fallback chain built from a
	// comma-separated SearchProvider list; empty means the single
	// configured provider (search) is the only candidate.
	searchChain []searchProvider
	// interceptors are the per-request URL specialists (e.g. GitHub) checked
	// before the generic fetch; fresh state is read per request, never cached.
	interceptors   []urlInterceptor
	requestTimeout time.Duration
	searchConfig   error
	cache          *urlCache
	// snapshots is the durable opt-in result store (slice 1); nil when no
	// snapshot directory could be derived, in which case persistence
	// reports "unavailable" without failing retrieval.
	snapshots     *snapshotStore
	renderConfig  rendererConfig
	renderMu      sync.Mutex
	renderFactory func(rendererConfig) (pageRenderer, error)
	renderInit    chan struct{}
	renderer      pageRenderer
	renderErr     error
	closed        bool
}

// NewService constructs a web service without performing network or browser work.
//
//nolint:funlen,gocyclo,gocognit,revive // Default normalization stays centralized so every provider receives one coherent policy.
func NewService(cfg Config) *Service {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxBodyBytes := cfg.MaxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = DefaultMaxBodyBytes
	}
	renderTimeout := cfg.RenderTimeout
	if renderTimeout <= 0 {
		renderTimeout = DefaultRenderTimeout
	}
	renderMaxConcurrency := cfg.RenderMaxConcurrency
	if renderMaxConcurrency <= 0 {
		renderMaxConcurrency = DefaultRenderMaxConcurrency
	}
	renderMaxRequests := cfg.RenderMaxRequests
	if renderMaxRequests <= 0 {
		renderMaxRequests = DefaultRenderMaxRequests
	}
	renderMaxNetworkBytes := cfg.RenderMaxNetworkBytes
	if renderMaxNetworkBytes <= 0 {
		renderMaxNetworkBytes = DefaultRenderMaxNetworkBytes
	}
	renderMaxHTMLBytes := cfg.RenderMaxHTMLBytes
	if renderMaxHTMLBytes <= 0 {
		renderMaxHTMLBytes = maxBodyBytes
	}
	readerEndpoint := strings.TrimSpace(cfg.ReaderEndpoint)
	if readerEndpoint == "" {
		readerEndpoint = DefaultReaderEndpoint
	}

	readerMode := strings.TrimSpace(cfg.ReaderMode)
	if readerMode == "" {
		readerMode = ReaderModeJina
	}
	searchProviderName := strings.ToLower(strings.TrimSpace(cfg.SearchProvider))
	var search searchProvider
	var searchChain []searchProvider
	var searchConfig error
	providerNames := splitProviderNames(searchProviderName)
	if len(providerNames) == 0 {
		providerNames = []string{providerBrave}
	}
	for _, name := range providerNames {
		if _, ok := searchProviderRegistry[name]; !ok {
			searchConfig = unsupportedSearchProviderError(name)
			break
		}
	}
	client := NewClient(ClientConfig{
		Timeout:              timeout,
		MaxBodyBytes:         maxBodyBytes,
		AllowPrivateNetworks: cfg.AllowPrivateNetworks,
		UserAgent:            cfg.UserAgent,
	})
	if searchConfig == nil {
		for _, name := range providerNames {
			provider, _, resolveErr := resolveSearchProvider(name, client, cfg)
			if resolveErr != nil {
				searchConfig = resolveErr
				break
			}
			searchChain = append(searchChain, provider)
		}
		if searchConfig == nil {
			search = searchChain[0]
		}
	}
	return &Service{
		client:         *client,
		reader:         readerProvider{client: client, endpoint: readerEndpoint, apiKey: cfg.JinaAPIKey},
		readerMode:     readerMode,
		search:         search,
		interceptors:   []urlInterceptor{&githubInterceptor{client: client, apiEndpoint: githubAPIEndpoint(cfg), token: resolveGitHubToken(cfg)}},
		searchChain:    searchChain,
		requestTimeout: timeout,
		searchConfig:   searchConfig,
		cache:          newURLCache(cfg.URLCacheTTL, cfg.URLCacheDir, maxBodyBytes),
		snapshots:      newSnapshotStore(resolveSnapshotDir(cfg), cfg.SnapshotTTL),
		renderFactory:  newChromedpRenderer,
		renderConfig: rendererConfig{
			Timeout:              renderTimeout,
			MaxConcurrency:       renderMaxConcurrency,
			MaxRequests:          renderMaxRequests,
			MaxNetworkBytes:      renderMaxNetworkBytes,
			MaxHTMLBytes:         renderMaxHTMLBytes,
			ChromePath:           strings.TrimSpace(cfg.ChromePath),
			AllowPrivateNetworks: cfg.AllowPrivateNetworks,
			UserAgent:            cfg.UserAgent,
		},
	}
}

// Fetch retrieves and normalizes one URL according to the requested reader and render policy.
// Successful documents carry the standardized Outcome taxonomy (slice 5).
func (s *Service) Fetch(ctx context.Context, req FetchRequest) (Document, error) {
	if s == nil {
		return Document{}, newCodedError(errors.New("webfetch service is nil"), ErrorCodeInvalidArgument, "initialize the webfetch service before calling Fetch")
	}
	if s.requestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.requestTimeout)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return Document{}, codeContextError(err)
	}
	doc, err := s.fetch(ctx, req)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Document{}, codeContextError(ctxErr)
	}
	if err == nil {
		doc.Outcome = OutcomeForDocument(doc)
	}
	return doc, err
}

//nolint:gocognit,gocyclo,revive // branchy by design; splitting would scatter one sequential algorithm
func (s *Service) fetch(ctx context.Context, req FetchRequest) (Document, error) {
	target, err := validateTarget(req.URL, s.client.allowPrivateNetworks)
	if err != nil {
		return Document{}, err
	}
	for _, interceptor := range s.interceptors {
		if doc, claimed, interceptErr := interceptor.intercept(ctx, target); interceptErr != nil {
			return Document{}, interceptErr
		} else if claimed {
			return doc, nil
		}
	}
	if req.Raw {
		if _, renderOptionErr := normalizeRenderOptions(req, ReaderModeDefuddle); renderOptionErr != nil {
			return Document{}, renderOptionErr
		}
		return s.fetchRaw(ctx, target)
	}
	readerMode := strings.TrimSpace(req.Reader)
	if readerMode == "" {
		readerMode = s.readerMode
	}
	if readerMode != ReaderModeJina && readerMode != ReaderModeDefuddle && readerMode != ReaderModeAuto {
		return Document{}, unsupportedReaderError(readerMode)
	}
	renderOptions, err := normalizeRenderOptions(req, readerMode)
	if err != nil {
		return Document{}, err
	}
	if imageDoc, ok, imageErr := s.fetchImageIfPresent(ctx, target); imageErr != nil {
		return Document{}, imageErr
	} else if ok {
		return imageDoc, nil
	}
	if s.cache != nil {
		if doc, ok := s.cache.load(target.String(), readerMode, s.reader.endpoint, renderOptions.Mode, renderOptions.Wait); ok {
			// A cache entry may have been written under a more permissive redirect policy.
			// Treat an unsafe or missing final URL as a miss so the current policy governs the fetch.
			if _, err := validateTarget(doc.FinalURL, s.client.allowPrivateNetworks); err == nil {
				return doc, nil
			}
		}
	}

	doc, fetchErr := s.fetchWithRender(ctx, target, readerMode, renderOptions)
	if fetchErr != nil && readerMode == ReaderModeJina && isQuotaReaderError(fetchErr) && ctx.Err() == nil {
		// Jina quota/auth failures (402/429/401) are provider-side, not
		// target-side: retry once with the local defuddle reader before
		// failing the fetch. Context errors never fall back.
		if fallback, fallbackErr := s.fetchWithRender(ctx, target, ReaderModeDefuddle, renderOptions); fallbackErr == nil {
			fallback.Warnings = append(fallback.Warnings, "jina reader unavailable (quota/auth); fell back to defuddle")
			readerMode = ReaderModeDefuddle
			doc, fetchErr = fallback, nil
		}
	}
	if fetchErr != nil {
		return Document{}, fetchErr
	}
	if s.cache != nil && ctx.Err() == nil {
		s.cache.store(target.String(), readerMode, s.reader.endpoint, doc, renderOptions.Mode, renderOptions.Wait)
	}
	return doc, nil
}

// isQuotaReaderError reports provider quota/auth failures from a hosted
// reader: HTTP 402 (payment required), 429 (quota/rate limit), or 401
// (unauthorized). Only these trigger the local-reader fallback.
func isQuotaReaderError(err error) bool {
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	switch httpErr.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

func (s *Service) fetchWithRender(ctx context.Context, target *url.URL, readerMode string, options renderOptions) (Document, error) {
	if options.Mode == RenderModeNever {
		switch readerMode {
		case ReaderModeJina:
			return s.reader.fetch(ctx, target)
		case ReaderModeDefuddle:
			return s.reader.fetchDefuddle(ctx, target)
		case ReaderModeAuto:
			return s.reader.fetchAuto(ctx, target)
		default:
			return Document{}, unsupportedReaderError(readerMode)
		}
	}

	switch readerMode {
	case ReaderModeDefuddle:
		return s.fetchRenderedDefuddle(ctx, target, options)
	case ReaderModeAuto:
		return s.fetchRenderedAuto(ctx, target, options)
	default:
		return Document{}, unsupportedReaderError(readerMode)
	}
}

func (s *Service) fetchRenderedDefuddle(ctx context.Context, target *url.URL, options renderOptions) (Document, error) {
	if options.Mode == RenderModeAuto {
		staticPage, err := s.reader.fetchDefuddleHTML(ctx, target)
		if err != nil {
			return Document{}, err
		}
		return s.extractWithAutoRender(ctx, target, options, staticPage)
	}
	page, err := s.render(ctx, target, options)
	if err != nil {
		return Document{}, err
	}
	return parseDefuddleHTML(ctx, target, defuddleHTMLFromRendered(page))
}

// Both local and automatic readers compare the same two extractions. Only
// parse the saved HTML when it is the primary source or rendering fell short.
func (s *Service) extractWithAutoRender(ctx context.Context, target *url.URL, options renderOptions, staticPage defuddleHTML) (Document, error) {
	if classifyHTML(staticPage.HTML) != shellClassLikely {
		return parseDefuddleHTML(ctx, target, staticPage)
	}
	page, renderErr := s.render(ctx, target, options)
	var rendered Document
	var outcome string
	if renderErr == nil {
		rendered, renderErr = parseDefuddleHTML(ctx, target, defuddleHTMLFromRendered(page))
		if renderErr == nil {
			outcome = OutcomeForDocument(rendered)
			if outcome == OutcomeContent {
				return rendered, nil
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return Document{}, codeContextError(err)
	}
	static, staticErr := parseDefuddleHTML(ctx, target, staticPage)
	if staticErr != nil {
		return rendered, renderErr
	}
	if renderErr != nil {
		static.Warnings = append(static.Warnings, renderWarning(renderErr))
		return static, nil
	}
	if OutcomeForDocument(static) == OutcomeContent {
		static.Warnings = append(static.Warnings, "render fallback: rendered extraction classified as "+outcome+"; kept static content")
		return static, nil
	}
	return rendered, nil
}

//nolint:gocognit,gocyclo,nestif,revive // The fallback ladder is ordered policy and must remain visible in one place.
func (s *Service) fetchRenderedAuto(ctx context.Context, target *url.URL, options renderOptions) (Document, error) {
	if options.Mode == RenderModeAlways {
		page, renderErr := s.render(ctx, target, options)
		if renderErr == nil {
			doc, parseErr := parseDefuddleHTML(ctx, target, defuddleHTMLFromRendered(page))
			if parseErr == nil {
				return doc, nil
			}
			renderErr = parseErr
		}
		if ctx.Err() != nil {
			return Document{}, codeContextError(ctx.Err())
		}
		jinaDoc, jinaErr := s.reader.fetch(ctx, target)
		if jinaErr == nil {
			return jinaDoc, nil
		}
		return Document{}, newCodedError(
			fmt.Errorf("auto reader failed: rendered defuddle: %w; jina: %w", renderErr, jinaErr),
			ErrorCodeReaderFallback,
			"use reader defuddle or render never to choose one path",
		)
	}

	staticPage, staticErr := s.reader.fetchDefuddleHTML(ctx, target)
	if staticErr == nil {
		if doc, err := s.extractWithAutoRender(ctx, target, options, staticPage); err == nil {
			return doc, nil
		}
	}
	if ctx.Err() != nil {
		return Document{}, codeContextError(ctx.Err())
	}
	doc, jinaErr := s.reader.fetch(ctx, target)
	if jinaErr == nil {
		return doc, nil
	}
	if staticErr != nil {
		return Document{}, newCodedError(
			fmt.Errorf("auto reader failed: defuddle: %w; jina: %w", staticErr, jinaErr),
			ErrorCodeReaderFallback,
			"use reader jina, reader defuddle, or render always to choose one path",
		)
	}
	return Document{}, newCodedError(
		fmt.Errorf("auto reader failed: defuddle extraction failed; jina: %w", jinaErr),
		ErrorCodeReaderFallback,
		"use reader jina, reader defuddle, or render always to choose one path",
	)
}

func (s *Service) render(ctx context.Context, target *url.URL, options renderOptions) (renderedPage, error) {
	renderer, err := s.ensureRenderer(ctx)
	if err != nil {
		return renderedPage{}, err
	}
	page, err := renderer.Render(ctx, target, options)
	if err != nil {
		if ctx.Err() != nil {
			return renderedPage{}, codeContextError(ctx.Err())
		}
		var coded *CodedError
		if errors.As(err, &coded) {
			return renderedPage{}, err
		}
		return renderedPage{}, newCodedError(fmt.Errorf("render %s: %w", target, err), ErrorCodeRenderFailed, "retry without rendering or increase the render timeout")
	}
	finalURL := page.FinalURL
	if finalURL == "" {
		finalURL = target.String()
	}
	if err := responseStatusError(finalURL, page.StatusCode, fmt.Sprintf("%d %s", page.StatusCode, http.StatusText(page.StatusCode)), page.HTML); err != nil {
		return renderedPage{}, err
	}
	if strings.TrimSpace(page.HTML) == "" {
		return renderedPage{}, newCodedError(errors.New("render returned empty HTML"), ErrorCodeRenderFailed, "retry the page or use render never")
	}
	return page, nil
}

//nolint:gocognit,revive // This single-flight lifecycle keeps renderer ownership and close races explicit.
func (s *Service) ensureRenderer(ctx context.Context) (pageRenderer, error) {
	for {
		s.renderMu.Lock()
		if s.closed {
			s.renderMu.Unlock()
			return nil, serviceClosedError()
		}
		if s.renderer != nil {
			renderer := s.renderer
			s.renderMu.Unlock()
			return renderer, nil
		}
		if s.renderErr != nil {
			err := s.renderErr
			s.renderMu.Unlock()
			return nil, err
		}
		if s.renderInit != nil {
			initialized := s.renderInit
			s.renderMu.Unlock()
			select {
			case <-initialized:
				continue
			case <-ctx.Done():
				return nil, codeContextError(ctx.Err())
			}
		}

		initialized := make(chan struct{})
		s.renderInit = initialized
		factory := s.renderFactory
		config := s.renderConfig
		s.renderMu.Unlock()

		renderer, err := factory(config)
		s.renderMu.Lock()
		if s.closed {
			s.renderInit = nil
			s.renderMu.Unlock()
			if renderer != nil {
				_ = renderer.Close(ctx)
			}
			close(initialized)
			return nil, serviceClosedError()
		}
		if err != nil {
			var coded *CodedError
			if errors.As(err, &coded) {
				s.renderErr = err
			} else {
				s.renderErr = newCodedError(fmt.Errorf("initialize browser renderer: %w", err), ErrorCodeBrowserUnavailable, "install Chrome or Chromium and configure its executable path")
			}
		} else {
			s.renderer = renderer
		}
		s.renderInit = nil
		close(initialized)
		renderErr := s.renderErr
		s.renderMu.Unlock()
		if renderErr != nil {
			return nil, renderErr
		}
		return renderer, nil
	}
}

// Close releases the lazily initialized browser renderer, if any.
func (s *Service) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.renderMu.Lock()
	if s.closed {
		s.renderMu.Unlock()
		return nil
	}
	s.closed = true
	renderer := s.renderer
	initialized := s.renderInit
	s.renderer = nil
	s.renderMu.Unlock()
	s.cache.close()
	var closeErr error
	if renderer != nil {
		closeErr = renderer.Close(ctx)
	}
	if initialized != nil {
		select {
		case <-initialized:
		case <-ctx.Done():
			return errors.Join(closeErr, ctx.Err())
		}
	}
	return closeErr
}

func serviceClosedError() error {
	return newCodedError(errors.New("webfetch service is closed"), ErrorCodeInvalidArgument, "create a new webfetch service before rendering another page")
}

func defuddleHTMLFromRendered(page renderedPage) defuddleHTML {
	contentType := strings.TrimSpace(page.ContentType)
	if contentType == "" {
		contentType = "text/html"
	}
	return defuddleHTML{
		FinalURL:    page.FinalURL,
		StatusCode:  page.StatusCode,
		ContentType: contentType,
		HTML:        page.HTML,
		Rendered:    true,
		Warnings:    append([]string(nil), page.Warnings...),
	}
}

func renderWarning(err error) string {
	if err == nil {
		return ""
	}
	return "render fallback: " + truncate(err.Error(), 240)
}

func unsupportedReaderError(readerMode string) error {
	return newCodedError(fmt.Errorf("%w %q", ErrUnsupportedReader, readerMode), ErrorCodeUnsupportedReader, "choose reader jina, defuddle, or auto")
}

func (s *Service) fetchRaw(ctx context.Context, target *url.URL) (Document, error) {
	resp, err := s.client.Get(ctx, target.String(), nil)
	//nolint:nestif // nested guards express one validation/state ladder
	if err != nil {
		var coded *CodedError
		if errors.As(err, &coded) && coded.Code == ErrorCodeResponseTooLarge {
			if imageDoc, ok, imageErr := s.fetchImageByContentType(ctx, target); imageErr != nil {
				return Document{}, imageErr
			} else if ok {
				return imageDoc, nil
			}
		}
		return Document{}, err
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(resp.Body)
	}
	if mimeType := imageContentType(contentType); supportedImageTypes[mimeType] {
		return Document{
			URL:           target.String(),
			FinalURL:      resp.URL,
			StatusCode:    resp.StatusCode,
			ContentType:   mimeType,
			Source:        sourceImage,
			ImageBytes:    resp.Body,
			ImageMimeType: mimeType,
		}, nil
	}
	return Document{
		URL:         target.String(),
		FinalURL:    resp.URL,
		StatusCode:  resp.StatusCode,
		ContentType: contentType,
		Source:      "raw",
		Quality:     QualityOf(string(resp.Body)),
		Content:     string(resp.Body),
	}, nil
}
