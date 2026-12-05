package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"movielist-app/internal/utils"
)

type AuthorizationError struct {
	Status   int
	Endpoint string
}

func (e *AuthorizationError) Error() string { return fmt.Sprintf("TMDB HTTP %d", e.Status) }

func (e *AuthorizationError) Reason() string {
	if e.Status == http.StatusForbidden {
		return "tmdb_access_forbidden"
	}
	return "tmdb_authorization_failed"
}

type scanAuthorizationKey struct{}

var errScanAPIStopped = fmt.Errorf("TMDB API admission stopped: %w", context.Canceled)

// ScanAuthorization stops API work independently from the scan context used
// to commit successful results and finalize the scan.
type ScanAuthorization struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	mu     sync.Mutex
	active int
	stats  ScanAPIStats
}

type ScanAPIStats struct {
	Logical          int `json:"logical"`
	Attempts         int `json:"physical_attempts"`
	AuthResponses    int `json:"auth_responses"`
	Skipped          int `json:"skipped_logical"`
	Retries          int `json:"retry_attempts"`
	StoppedRetries   int `json:"stopped_retries"`
	StoppedFallbacks int `json:"stopped_fallbacks"`
}

func WithScanAuthorization(ctx context.Context) (context.Context, *ScanAuthorization, context.CancelFunc) {
	requests, cancel := context.WithCancelCause(ctx)
	scope := &ScanAuthorization{ctx: requests, cancel: cancel}
	return context.WithValue(ctx, scanAuthorizationKey{}, scope), scope, func() { cancel(nil) }
}

func scanAuthorization(ctx context.Context) *ScanAuthorization {
	scope, _ := ctx.Value(scanAuthorizationKey{}).(*ScanAuthorization)
	return scope
}

func ScanAuthorizationError(ctx context.Context) *AuthorizationError {
	if scope := scanAuthorization(ctx); scope != nil {
		var failure *AuthorizationError
		errors.As(context.Cause(scope.ctx), &failure)
		return failure
	}
	return nil
}

func ScanAPIDone(ctx context.Context) <-chan struct{} {
	if scope := scanAuthorization(ctx); scope != nil {
		return scope.ctx.Done()
	}
	return nil
}

func (s *ScanAuthorization) Stats() ScanAPIStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func CountStoppedFallback(ctx context.Context) {
	if scope := scanAuthorization(ctx); scope != nil {
		scope.mu.Lock()
		scope.stats.StoppedFallbacks++
		scope.mu.Unlock()
	}
}

func countStoppedRetry(ctx context.Context) {
	if scope := scanAuthorization(ctx); scope != nil && ScanAuthorizationError(ctx) != nil {
		scope.mu.Lock()
		scope.stats.StoppedRetries++
		scope.mu.Unlock()
	}
}

func (s *ScanAuthorization) startLogical(attempt int) {
	if attempt == 1 {
		s.mu.Lock()
		s.stats.Logical++
		s.mu.Unlock()
	}
}

// Admission and the first authorization response share the same lock.
func (s *ScanAuthorization) admit(ctx context.Context, attempt int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.ctx.Err() != nil {
		if _, failed := context.Cause(s.ctx).(*AuthorizationError); failed && attempt == 1 {
			s.stats.Skipped++
		}
		return errScanAPIStopped
	}
	s.active++
	s.stats.Attempts++
	if attempt > 1 {
		s.stats.Retries++
	}
	return nil
}

func (s *ScanAuthorization) reject(attempt int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, failed := context.Cause(s.ctx).(*AuthorizationError); failed && attempt == 1 {
		s.stats.Skipped++
	}
	return errScanAPIStopped
}

func (s *ScanAuthorization) complete() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
}

func (s *ScanAuthorization) fail(ctx context.Context, failure *AuthorizationError) {
	s.mu.Lock()
	s.stats.AuthResponses++
	first := s.ctx.Err() == nil
	other, attempts := s.active-1, s.stats.Attempts
	if first {
		s.cancel(failure)
	}
	s.mu.Unlock()
	if first {
		utils.LoggerWithTrace(ctx).Warn("tmdb_scan_authorization_failed",
			"endpoint", strings.TrimPrefix(failure.Endpoint, "/"), "http_status", failure.Status, "reason_code", failure.Reason(),
			"other_in_flight", other, "physical_attempts_at_failure", attempts)
	}
}
