package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

func captureObservability(t *testing.T) (*bytes.Buffer, func(string) []map[string]any) {
	t.Helper()
	var buffer bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug})).
		With("log_schema_version", 2, "session_id", "fixture"))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buffer, func(name string) []map[string]any {
		t.Helper()
		var events []map[string]any
		for line := range strings.SplitSeq(strings.TrimSpace(buffer.String()), "\n") {
			if line == "" {
				continue
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event["msg"] == name {
				events = append(events, event)
			}
		}
		return events
	}
}

func TestObservabilityScanJoinsAIAndPersistence(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "tmdb-fixture", "ai-fixture"
	a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
	a.tmdbClient = tmdb.NewClient(a.cfg)
	defer a.tmdbClient.Close()
	a.aiClient = ai.NewClient(a.cfg)
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.aiModelsCache = a.cfg.GeminiModels

	_, events := captureObservability(t)
	var generated, remoteCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ":generateContent") {
			t.Errorf("unexpected AI request")
		}
		generated.Add(1)
		text := `[{"request_id":"recognition-0","action":"propose","search_title":"Known Identity","year":2024,"media_type":"movie"}]`
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7,"thoughtsTokenCount":3,"totalTokenCount":21}}`, text)
	}))
	defer server.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		remoteCalls.Add(1)
		body := `{"results":[]}`
		if r.URL.Path == "/3/search/movie" && r.URL.Query().Get("query") == "Known Identity" {
			body = `{"results":[{"id":83,"title":"Known Identity","original_title":"Known Identity","release_date":"2024-01-01"}]}`
		} else if r.URL.Path == "/3/movie/83" {
			body = `{"id":83,"title":"Відома історія","original_title":"Known Identity","alternative_titles":{"titles":[{"title":"Unexpected"}]},"translations":{"translations":[]},"credits":{"cast":[]},"release_date":"2024-01-01","overview":"Український опис."}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	const name = "Unexpected.2024.mkv"
	a.diskFileScanner = func(context.Context) ([]string, error) {
		return []string{filepath.Join(dir, name)}, nil
	}
	a.RunScan()
	a.wg.Wait()
	units, batches, saved := events("recognition_completed"), events("ai_batch_member"), events("recognition_saved")
	if len(units) != 1 || len(batches) != 1 || len(saved) != 2 {
		t.Fatalf("incomplete event chain: units=%d members=%d saves=%d", len(units), len(batches), len(saved))
	}
	unit, member := units[0], batches[0]
	if unit["outcome"] != "ai_accepted" || unit["persistence"] != "committed" || unit["saved_tmdb_id"] != float64(83) ||
		unit["saved_media_type"] != "movie" || unit["ai_reason"] != "tmdb_no_match" ||
		unit["recognition_id"] != member["member_recognition_id"] || unit["recognition_id"] != saved[len(saved)-1]["recognition_id"] ||
		unit["trace_id"] != saved[len(saved)-1]["trace_id"] || unit["file_key"] != utils.FileKey(name) {
		t.Fatalf("unpaired or incorrect recognition: %v %v %v", unit, member, saved[len(saved)-1])
	}
	var tmdbEvents, aiEvents int
	requestIDs := map[any]bool{}
	for _, event := range events("api_request_completed") {
		if requestIDs[event["api_request_id"]] || event["scan_id"] != unit["scan_id"] {
			t.Fatalf("request scope or identity: %v", event)
		}
		requestIDs[event["api_request_id"]] = true
		switch event["provider"] {
		case "tmdb":
			tmdbEvents++
			if event["recognition_id"] != unit["recognition_id"] {
				t.Fatalf("TMDB unit scope missing: %v", event)
			}
		case "gemini":
			aiEvents++
			usage := event["usage"].(map[string]any)
			if event["batch_id"] != member["batch_id"] || event["recognition_id"] != nil ||
				usage["total_tokens"] != float64(21) || usage["thinking_tokens"] != float64(3) ||
				usage["cached_input_tokens"] != nil {
				t.Fatalf("batch attribution or usage: %v", event)
			}
		}
	}
	summary := events("scan_completed")
	if len(summary) != 1 || summary[0]["ai_accepted"] != float64(1) || summary[0]["outcome"] != "completed" ||
		tmdbEvents != int(remoteCalls.Load()) || aiEvents != int(generated.Load()) || aiEvents != 1 {
		t.Fatalf("summary or event counts: %v TMDB=%d/%d AI=%d/%d", summary, tmdbEvents, remoteCalls.Load(), aiEvents, generated.Load())
	}
	metrics, ok := summary[0]["requests_and_outcomes"].(map[string]any)
	if !ok || metrics["gemini.generation"] != float64(aiEvents) ||
		metrics["tmdb.search"] == nil || metrics["tmdb.details"] == nil ||
		metrics["tmdb.search"].(float64)+metrics["tmdb.details"].(float64) != float64(tmdbEvents) {
		t.Fatalf("scan counters did not reconcile with request events: %v", metrics)
	}
}

func TestObservabilityRecognitionStorageAndCancellation(t *testing.T) {
	for _, kind := range []string{"storage_error", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			a, _ := newTestAppDB(t, nil)
			_, events := captureObservability(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, log := startRecognitionLog(ctx)
			unit := startRecognitionUnit(ctx, "failure.mkv")
			unit.selected = storage.Movie{Filename: "failure.mkv", TmdbID: 51, MediaType: "movie"}
			unit.outcome = "tmdb_accepted"
			if kind == "cancelled" {
				cancel()
			} else {
				a.db.Close()
			}
			if err := a.saveRecognitionBatch(ctx, []storage.Movie{unit.selected}, "test"); err == nil {
				t.Fatal("expected a persistence failure")
			}
			log.finish(ctx)
			final := events("recognition_completed")
			if len(final) != 1 || final[0]["outcome"] != kind || final[0]["saved_tmdb_id"] != nil ||
				final[0]["tmdb_id"] != float64(51) || len(events("recognition_saved")) != 0 {
				t.Fatalf("incorrect final event: %v", final)
			}
		})
	}
}

func TestObservabilityManualCorrection(t *testing.T) {
	const name = "example.mkv"
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: name, TmdbID: 19, MediaType: "movie", NeedsReview: true}})
	_, events := captureObservability(t)
	if _, err := a.ConfirmMovieReview(name, 19, "movie"); err != nil {
		t.Fatal(err)
	}
	a.cfg.PostersDir = t.TempDir()
	a.tmdbClient = tmdb.NewClient(a.cfg)
	defer a.tmdbClient.Close()
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/3/tv/19" {
			return nil, errors.New("unexpected request")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			`{"id":19,"name":"Українська назва","original_name":"Series","first_air_date":"2024-01-01","overview":"Український опис."}`))}, nil
	}))
	if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: name, TMDBID: 19, MediaType: "tv"}); err != nil {
		t.Fatal(err)
	}
	final := events("manual_correction_completed")
	if len(final) != 2 || final[0]["correction_kind"] != "confirm_identity" || final[0]["old_needs_review"] != true ||
		final[0]["new_needs_review"] != false || final[0]["persistence"] != "committed" ||
		final[1]["correction_kind"] != "replace_identity" || final[1]["old_media_type"] != "movie" ||
		final[1]["new_media_type"] != "tv" || final[0]["file_key"] != final[1]["file_key"] {
		t.Fatalf("manual corrections: %v", final)
	}
}
