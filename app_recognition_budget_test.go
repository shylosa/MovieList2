package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
)

func TestStage261StageDeadlinePersistsOnlyVerifiedResults(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath = dir
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
	a.cfg.GeminiModels = []string{"gemini-3.5-flash", "gemini-2.5-flash"}
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	const good, late, confirmed, hinted = "Signal.2024.mkv", "Late.2024.mkv", "Confirmed.2024.mkv", "Hinted.2024.mkv"
	prior := storage.ReviewCandidate{TMDBID: 47, MediaType: "movie", Title: "Earlier verified suggestion", Year: 2024}
	ctx, recognition := startRecognitionLog(t.Context())
	if err := a.db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: confirmed, TmdbID: 43, MediaType: "movie", TitleEN: "Confirmed"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.SaveUnconfirmedRecognition(ctx, []storage.Movie{buildUnresolvedMovie(hinted, hinted)}, nil,
		map[string]storage.ReviewCandidate{hinted: prior}); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(dir, good), filepath.Join(dir, late), filepath.Join(dir, confirmed), filepath.Join(dir, hinted)}
	for i := len(paths); i < 11; i++ {
		paths = append(paths, filepath.Join(dir, fmt.Sprintf("Unstarted %d.mkv", i)))
	}
	var aiCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aiCalls.Add(1)
		results := make([]ai.RecognizedTitle, 10)
		for i := range results {
			results[i] = ai.RecognizedTitle{RequestID: fmt.Sprintf("recognition-%d", i), Action: "abstain"}
		}
		year := 2024
		for i, title := range []string{"Verified Signal", "Late Proposal"} {
			results[i].SearchTitle, results[i].MediaType, results[i].Year = title, "movie", &year
			results[i].Action = "propose"
		}
		body, _ := json.Marshal(results)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, body)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	a.aiClient = ai.NewClient(a.cfg)
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"results":[]}`
		switch req.URL.Path {
		case "/3/search/movie":
			title := req.URL.Query().Get("query")
			if title != "Verified Signal" && title != "Late Proposal" {
				break
			}
			id := 41
			if title == "Late Proposal" {
				<-req.Context().Done()
				id = 42
			}
			body = fmt.Sprintf(`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"2024-01-01"}]}`, id, title, title)
		case "/3/movie/41":
			body = `{"id":41,"title":"Сигнал","original_title":"Verified Signal","alternative_titles":{"titles":[{"title":"Signal"}]},"translations":{"translations":[]},"release_date":"2024-01-01","overview":"Український опис подій.","credits":{"cast":[]}}`
		case "/3/movie/41/alternative_titles":
			body = `{"id":41,"titles":[]}`
		case "/3/search/tv", "/3/movie/41/credits":
		default:
			t.Errorf("unexpected TMDB request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	stage, cancel := ai.WithStageBudget(ctx, 1700*time.Millisecond)
	defer cancel()
	accepted := a.processAIQueue(ctx, stage, paths, a.aiClient)
	recognition.finish(ctx)
	if aiCalls.Load() != 1 || len(accepted) != 1 || accepted[0] != good || ai.BudgetReason(stage) != "stage_deadline" {
		t.Fatalf("accepted=%v calls=%d budget=%s", accepted, aiCalls.Load(), ai.BudgetReason(stage))
	}
	for key, expected := range map[string]int{good: 41, late: 0, confirmed: 43, hinted: 0} {
		movie, hint, err := a.db.GetMovieAndReviewCandidate(ctx, key)
		if err != nil || movie == nil || movie.TmdbID != expected || (expected == 0 && !movie.NeedsReview) {
			t.Fatalf("%s movie=%+v hint=%+v err=%v", key, movie, hint, err)
		}
		if key == hinted && hint != prior {
			t.Fatalf("B1 hint lost: %+v", hint)
		}
		if expected == 0 && recognitionUnitFor(ctx, key).reason != "stage_deadline" {
			t.Fatalf("%s did not record stage deadline", key)
		}
	}
}
