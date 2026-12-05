package tmdb

// PASS 2 repro fixture (read-only audit). Run via Go overlay:
//   go test ./internal/tmdb/ -run TestPASS2 -overlay overlay.json -count=1
// This file is NOT part of the production test suite; it is mounted only
// through the overlay so the working tree stays untouched.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"golang.org/x/time/rate"
)

func pass2Client(t *testing.T, reply searchFixtureTransport) (*Client, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	c := &Client{apiKey: "fixture-key", rateLimiter: rate.NewLimiter(rate.Inf, 1)}
	c.client = &http.Client{Transport: searchFixtureTransport(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		calls = append(calls, req.URL.Path)
		mu.Unlock()
		return reply(req)
	})}
	return c, &calls
}

func pass2Resp(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// TestPASS2Details404AbortsWholeFile: a search hit whose typed Details answers
// 404 currently aborts the entire deterministic recognition with a technical
// error (ErrNotFound), so the file is saved as an unresolved placeholder with
// outcome api_error and never reaches the AI queue. The AI verification path
// (verifyProposals) treats the same 404 as per-candidate "candidate_not_found".
func TestPASS2Details404AbortsWholeFile(t *testing.T) {
	c, calls := pass2Client(t, func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/3/search/movie"):
			return pass2Resp(200, `{"results":[{"id":42,"title":"Signal","original_title":"Signal","release_date":"2024-01-01","vote_count":500}]}`)
		case strings.HasPrefix(req.URL.Path, "/3/movie/42"):
			return pass2Resp(404, `{"status_code":34,"status_message":"The resource you requested could not be found."}`)
		default:
			return pass2Resp(200, `{"results":[]}`)
		}
	})
	parsed := ParsedFile{CleanTitle: "Signal", Year: 2024, MediaType: MediaTypeMovie, TitleLang: TitleLangLatin}
	info, unresolved, err := c.RecognizeFromParsed(context.Background(), parsed, "Signal.2024.mkv")
	t.Logf("info=%+v unresolved=%q err=%v calls=%q", info, unresolved, err, *calls)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound to abort recognition, got info=%v unresolved=%q err=%v", info, unresolved, err)
	}
	if info != nil || unresolved != "" {
		t.Fatalf("expected technical failure (nil info, empty unresolved), got info=%v unresolved=%q", info, unresolved)
	}
}

// TestPASS2Details500RetriesThenAborts: 5xx is retried (3 attempts) and then
// also aborts the whole file; no AI fallback is triggered from Lookup.
func TestPASS2Details500RetriesThenAborts(t *testing.T) {
	c, calls := pass2Client(t, func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/3/search/movie"):
			return pass2Resp(200, `{"results":[{"id":42,"title":"Signal","original_title":"Signal","release_date":"2024-01-01"}]}`)
		case strings.HasPrefix(req.URL.Path, "/3/movie/42"):
			return pass2Resp(500, `{"status_code":11,"status_message":"Internal error"}`)
		default:
			return pass2Resp(200, `{"results":[]}`)
		}
	})
	parsed := ParsedFile{CleanTitle: "Signal", Year: 2024, MediaType: MediaTypeMovie, TitleLang: TitleLangLatin}
	info, unresolved, err := c.RecognizeFromParsed(context.Background(), parsed, "Signal.2024.mkv")
	details := 0
	for _, p := range *calls {
		if strings.HasPrefix(p, "/3/movie/42") {
			details++
		}
	}
	t.Logf("info=%+v unresolved=%q err=%v details_attempts=%d", info, unresolved, err, details)
	if err == nil {
		t.Fatalf("expected error after retries, got info=%v unresolved=%q", info, unresolved)
	}
	if details != 3 {
		t.Fatalf("details attempts = %d, want 3 (maxRetries)", details)
	}
}

// TestPASS2ManualSearchRequestBound: documents the worst-case logical search
// count of one manual "Варіанти" call for a Cyrillic unresolved title.
func TestPASS2ManualSearchRequestBound(t *testing.T) {
	c, calls := pass2Client(t, func(req *http.Request) (*http.Response, error) {
		return pass2Resp(200, `{"results":[],"total_pages":1}`)
	})
	manual := &ManualSearch{}
	_, err := c.SearchManualCandidates(context.Background(), "Невідомий Твір", 0, "", manual, false)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	t.Logf("primary cyrillic searches = %d calls=%q", len(*calls), *calls)
	before := len(*calls)
	_, err = c.SearchManualCandidates(context.Background(), "Nevidomyi Tvir", 0, "", manual, true)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	t.Logf("reverse-stage searches = %d", len(*calls)-before)
}
