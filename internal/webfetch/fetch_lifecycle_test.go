package webfetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestServiceClosePreventsLazyRendererInitialization(t *testing.T) {
	t.Parallel()
	service := NewService(Config{})
	var factoryCalls atomic.Int32
	factoryStarted := make(chan struct{})
	factoryProceed := make(chan struct{})
	renderer := &fakePageRenderer{}
	service.renderFactory = func(rendererConfig) (pageRenderer, error) {
		factoryCalls.Add(1)
		close(factoryStarted)
		<-factoryProceed
		return renderer, nil
	}
	initializeDone := make(chan error, 1)
	go func() {
		_, err := service.ensureRenderer(context.Background())
		initializeDone <- err
	}()
	<-factoryStarted
	closeDone := make(chan error, 1)
	go func() { closeDone <- service.Close(context.Background()) }()
	for {
		service.renderMu.Lock()
		closed := service.closed
		service.renderMu.Unlock()
		if closed {
			break
		}
		runtime.Gosched()
	}
	close(factoryProceed)
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
	err := <-initializeDone
	var coded *CodedError
	if !errors.As(err, &coded) || coded.Code != ErrorCodeInvalidArgument {
		t.Fatalf("ensureRenderer error = %#v", err)
	}
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("renderer factory calls = %d", got)
	}
	if got := renderer.closed.Load(); got != 1 {
		t.Fatalf("renderer close calls = %d", got)
	}
}

func TestServiceCloseContextBoundsRendererInitialization(t *testing.T) {
	t.Parallel()
	service := NewService(Config{})
	factoryStarted := make(chan struct{})
	factoryProceed := make(chan struct{})
	service.renderFactory = func(rendererConfig) (pageRenderer, error) {
		close(factoryStarted)
		<-factoryProceed
		return &fakePageRenderer{}, nil
	}
	initializeDone := make(chan error, 1)
	go func() {
		_, err := service.ensureRenderer(context.Background())
		initializeDone <- err
	}()
	<-factoryStarted
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := service.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close error = %v", err)
	}
	close(factoryProceed)
	if err := <-initializeDone; err == nil {
		t.Fatal("initialization succeeded after bounded Close")
	}
}

func TestServiceCloseAfterLazyInitializationClosesRendererOnce(t *testing.T) {
	t.Parallel()
	service := NewService(Config{})
	renderer := &fakePageRenderer{}
	service.renderFactory = func(rendererConfig) (pageRenderer, error) { return renderer, nil }
	if _, err := service.ensureRenderer(context.Background()); err != nil {
		t.Fatalf("ensureRenderer: %v", err)
	}
	if err := service.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := service.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if got := renderer.closed.Load(); got != 1 {
		t.Fatalf("renderer close calls = %d", got)
	}
}

func TestServiceFetchDeadlineSpansRetryWait(t *testing.T) {
	const budget = 300 * time.Millisecond
	for _, tt := range []struct {
		name                        string
		serviceBudget, callerBudget time.Duration
	}{
		{"service deadline", budget, 5 * time.Second},
		{"earlier caller deadline", 5 * time.Second, budget},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) != 1 {
					t.Error("started another request after the deadline")
				}
				time.Sleep(budget / 2)
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(server.Close)
			svc := NewService(Config{AllowPrivateNetworks: true, Timeout: tt.serviceBudget, ReaderEndpoint: server.URL + "/reader"})
			ctx, cancel := context.WithTimeout(t.Context(), tt.callerBudget)
			defer cancel()
			start := time.Now()
			_, err := svc.Fetch(ctx, FetchRequest{URL: server.URL + "/article", Reader: ReaderModeAuto})
			elapsed := time.Since(start)
			var coded *CodedError
			if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &coded) || coded.Code != ErrorCodeRequestTimeout {
				t.Fatalf("fetch error = %v, want request_timeout", err)
			}
			if attempts.Load() != 1 || elapsed >= time.Second {
				t.Fatalf("requests = %d, elapsed = %v for budget %v", attempts.Load(), elapsed, budget)
			}
		})
	}
}

func TestServiceFetchCanceledCallerStartsNoRequests(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	svc := NewService(Config{AllowPrivateNetworks: true, ReaderEndpoint: server.URL})
	_, err := svc.Fetch(ctx, FetchRequest{URL: server.URL, Reader: ReaderModeAuto})
	if !errors.Is(err, context.Canceled) || requests.Load() != 0 {
		t.Fatalf("fetch error = %v, requests = %d", err, requests.Load())
	}
}
