package utils

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type logScopeKey struct{}

type logScope struct {
	attrs   []any
	metrics []*RequestCounts
}

func NewLogID() string { return uuid.NewString() }

func FileKey(filename string) string {
	// Use the catalog key verbatim except for the platform path separator.
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ReplaceAll(filename, "\\", "/"))))
}

// LogScope derives immutable fields and optionally tracks requests at this level.
// Child scopes contribute to each ancestor's counters exactly once.
func LogScope(ctx context.Context, counts *RequestCounts, attrs ...any) context.Context {
	ctx = EnsureTrace(ctx)
	parent, _ := ctx.Value(logScopeKey{}).(logScope)
	scope := logScope{attrs: append(append([]any(nil), parent.attrs...), attrs...), metrics: parent.metrics}
	if counts != nil {
		scope.metrics = append(append([]*RequestCounts(nil), scope.metrics...), counts)
	}
	return context.WithValue(ctx, logScopeKey{}, scope)
}

type RequestCounts struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *RequestCounts) Snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		return map[string]int{}
	}
	return maps.Clone(c.counts)
}

func WithOperation(ctx context.Context, operation string, attrs ...any) context.Context {
	return LogScope(ctx, nil, append([]any{"operation_id", NewLogID(), "operation", operation}, attrs...)...)
}

func CountRequest(ctx context.Context, category string) {
	scope, _ := ctx.Value(logScopeKey{}).(logScope)
	for _, counts := range scope.metrics {
		counts.mu.Lock()
		if counts.counts == nil {
			counts.counts = make(map[string]int)
		}
		counts.counts[category]++
		counts.mu.Unlock()
	}
}

// LogRequest records one call at the client boundary, including failed calls.
// It does not observe retries internal to net/http or a provider SDK.
func LogRequest(ctx context.Context, provider, category string, started time.Time, status int, err error, attrs ...any) {
	CountRequest(ctx, provider+"."+category)
	outcome := "success"
	level := slog.LevelInfo
	switch {
	case err != nil && (ctx.Err() != nil || errors.Is(err, context.Canceled)):
		outcome = "cancelled"
	case status == 404 && provider == "tmdb" && category != "posters":
		outcome = "not_found"
	case err != nil:
		outcome, level = "error", slog.LevelWarn
	}
	fields := []any{
		"api_request_id", NewLogID(), "provider", provider, "category", category,
		"duration_ms", time.Since(started).Milliseconds(), "outcome", outcome,
	}
	if status != 0 {
		fields = append(fields, "http_status", status)
	}
	LoggerWithTrace(ctx).Log(ctx, level, "api_request_completed", append(fields, attrs...)...)
}

type BuildMetadata struct {
	Mode   string
	Commit string
	Dirty  *bool
}

func ReadBuildMetadata(mode string) BuildMetadata {
	b := BuildMetadata{Mode: mode, Commit: "unknown"}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				b.Commit = setting.Value
			case "vcs.modified":
				if setting.Value == "true" || setting.Value == "false" {
					dirty := setting.Value == "true"
					b.Dirty = &dirty
				}
			}
		}
	}
	return b
}

// ObserveHTTP copies a client and delegates every transport call unchanged.
// Catalog pagination is otherwise internal to the SDK. This observes RoundTrip
// through response headers, including redirect hops, but not transport retries.
func ObserveHTTP(client *http.Client, provider, category string) *http.Client {
	observed := *client
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	observed.Transport = observedHTTPTransport{transport: transport, provider: provider, category: category}
	return &observed
}

type observedHTTPTransport struct {
	transport http.RoundTripper
	provider  string
	category  string
}

func (t observedHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	started := time.Now()
	resp, err := t.transport.RoundTrip(req)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	requestErr := err
	if requestErr == nil && status >= 400 {
		requestErr = fmt.Errorf("HTTP %d", status)
	}
	LogRequest(req.Context(), t.provider, t.category, started, status, requestErr)
	return resp, err
}
