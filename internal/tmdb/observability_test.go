package tmdb

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"movielist-app/internal/utils"

	"golang.org/x/time/rate"
)

func TestObservabilityTMDBRetry(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var counts utils.RequestCounts
	ctx := utils.LogScope(t.Context(), &counts, "scan_id", "scan")
	ctx = newTypedSearch(ctx, MediaTypeTV, "Example", "en-US", 2024, 2025)
	requests := 0
	client := &Client{rateLimiter: rate.NewLimiter(rate.Inf, 1), client: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		requests++
		status := http.StatusOK
		if requests == 1 {
			status = http.StatusBadGateway
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"results":[]}`))}, nil
	})}}
	if _, err := client.searchTyped(ctx, MediaTypeTV, "Example", "en-US", 2024); err != nil {
		t.Fatal(err)
	}
	if got := counts.Snapshot(); got["tmdb.logical_search"] != 1 || got["tmdb.search"] != 2 {
		t.Fatalf("logical search and HTTP counts: %v", got)
	}
	var attemptID, firstRequest any
	events := 0
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		switch event["msg"] {
		case "tmdb_search_started":
			attemptID = event["search_attempt_id"]
		case "api_request_completed":
			events++
			if event["scan_id"] != "scan" || attemptID == nil || attemptID != event["search_attempt_id"] ||
				event["attempt"] != float64(events) || event["retry"] != (events == 2) {
				t.Fatalf("request correlation: %v", event)
			}
			if events == 1 {
				firstRequest = event["api_request_id"]
				if event["http_status"] != float64(502) || event["outcome"] != "error" {
					t.Fatalf("failed attempt: %v", event)
				}
			} else if event["api_request_id"] == firstRequest || event["http_status"] != float64(200) || event["outcome"] != "success" {
				t.Fatalf("retry: %v", event)
			}
		}
	}
	if events != 2 {
		t.Fatalf("expected two HTTP completions, got %d", events)
	}
}
