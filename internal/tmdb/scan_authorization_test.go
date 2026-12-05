package tmdb

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"movielist-app/internal/config"
)

func TestScanAuthorizationStopsEachAPIEndpoint(t *testing.T) {
	for _, path := range []string{"/search/movie", "/movie/42", "/movie/42/alternative_titles", "/movie/42/translations", "/tv/42/credits"} {
		t.Run(path, func(t *testing.T) {
			client := NewClient(&config.Config{PostersDir: t.TempDir()})
			t.Cleanup(client.Close)
			var calls int
			client.SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				status := http.StatusForbidden
				if calls > 1 {
					status = http.StatusOK
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
			}))
			ctx, scope, stop := WithScanAuthorization(t.Context())
			defer stop()
			err := client.doRequestWithRetry(ctx, baseURL+path, &struct{}{})
			var auth *AuthorizationError
			if !errors.As(err, &auth) || auth.Status != 403 || auth.Endpoint != "/3"+path {
				t.Fatalf("authorization cause = %v", err)
			}
			if err := client.doRequestWithRetry(ctx, baseURL+"/search/tv", &struct{}{}); !errors.Is(err, context.Canceled) {
				t.Fatalf("request after authorization failure = %v", err)
			}
			if stats := scope.Stats(); calls != 1 || stats.Attempts != 1 || stats.AuthResponses != 1 ||
				stats.Logical != 2 || stats.Skipped != 1 || stats.Retries != 0 || stats.StoppedRetries != 1 {
				t.Fatalf("calls=%d stats=%+v", calls, stats)
			}
			if err := client.doRequestWithRetry(t.Context(), baseURL+"/search/tv", &struct{}{}); err != nil || calls != 2 {
				t.Fatalf("independent operation = %v, physical calls=%d", err, calls)
			}
		})
	}
}

func TestScanAuthorizationCancelsInflightAndBackoff(t *testing.T) {
	client := NewClient(&config.Config{PostersDir: t.TempDir()})
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ctx, scope, stop := WithScanAuthorization(ctx)
	defer stop()
	waiting := make(chan struct{})
	retryable := make(chan struct{})
	var calls atomic.Int32
	client.SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		status := http.StatusUnauthorized
		switch req.URL.Path {
		case "/3/search/movie":
			close(waiting)
			<-req.Context().Done()
			return nil, req.Context().Err()
		case "/3/search/tv":
			close(retryable)
			status = http.StatusServiceUnavailable
		default:
			<-waiting
			<-retryable
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
	}))
	done := make(chan error, 2)
	go func() { done <- client.doRequestWithRetry(ctx, baseURL+"/search/movie", &struct{}{}) }()
	go func() { done <- client.doRequestWithRetry(ctx, baseURL+"/search/tv", &struct{}{}) }()
	err := client.doRequestWithRetry(ctx, baseURL+"/movie/42", &struct{}{})
	var auth *AuthorizationError
	if !errors.As(err, &auth) || auth.Status != 401 || ScanAuthorizationError(ctx) != auth {
		t.Fatalf("first cause = %v", err)
	}
	for range 2 {
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("in-flight error = %v", err)
			}
		case <-ctx.Done():
			t.Fatal("request did not stop")
		}
	}
	if stats := scope.Stats(); calls.Load() != 3 || stats.Attempts != 3 || stats.Retries != 0 || stats.StoppedRetries != 3 {
		t.Fatalf("calls=%d stats=%+v", calls.Load(), stats)
	}
}

func TestScanAuthorizationIgnoresPosterForbidden(t *testing.T) {
	client := NewClient(&config.Config{PostersDir: t.TempDir()})
	t.Cleanup(client.Close)
	ctx, scope, stop := WithScanAuthorization(t.Context())
	defer stop()
	client.SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		status := http.StatusOK
		if req.URL.Host == "image.tmdb.org" {
			status = http.StatusForbidden
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
	}))
	if _, err := client.DownloadPoster(ctx, "https://image.tmdb.org/test.jpg", "fixture"); err == nil || ScanAuthorizationError(ctx) != nil {
		t.Fatalf("poster error = %v, authorization = %v", err, ScanAuthorizationError(ctx))
	}
	if err := client.doRequestWithRetry(ctx, baseURL+"/search/movie", &struct{}{}); err != nil {
		t.Fatal(err)
	}
	if stats := scope.Stats(); stats.Attempts != 1 || stats.AuthResponses != 0 {
		t.Fatalf("unexpected API stats: %+v", stats)
	}
}

func TestScanAuthorizationPreservesRateLimitRetryAndDeadline(t *testing.T) {
	client := NewClient(&config.Config{PostersDir: t.TempDir()})
	t.Cleanup(client.Close)
	ctx, scope, stop := WithScanAuthorization(t.Context())
	defer stop()
	calls := 0
	client.SetTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		status := http.StatusOK
		if calls == 1 {
			status = http.StatusTooManyRequests
		}
		if req.URL.Path == "/3/movie/42" {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
	}))
	if err := client.doRequestWithRetry(ctx, baseURL+"/search/movie", &struct{}{}); err != nil || calls != 2 {
		t.Fatalf("rate limit retry: calls=%d err=%v", calls, err)
	}
	deadline, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := client.doRequestWithRetry(deadline, baseURL+"/movie/42", &struct{}{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline = %v", err)
	}
	if stats := scope.Stats(); calls != 3 || stats.Retries != 1 || stats.AuthResponses != 0 || ScanAuthorizationError(ctx) != nil {
		t.Fatalf("calls=%d stats=%+v", calls, stats)
	}
}
