package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
)

func TestReviewCandidateTakingChance(t *testing.T) {
	for _, scenario := range []string{"restart", "unrelated", "concurrent_confirmation", "cancelled",
		"clean_retry", "manual_clean_retry", "api_error", "low_confidence", "other_year", "other_type", "tmdb_missing"} {
		t.Run(scenario, func(t *testing.T) {
			a, dir := newTestAppDB(t, nil)
			a.ctx = t.Context()
			a.cfg.MediaFolderPath = dir
			a.cfg.DBPath = filepath.Join(dir, "movies.db")
			a.cfg.PostersDir = filepath.Join(dir, "posters")
			a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
			a.cfg.GeminiModels = []string{"gemini-r10-flash"}
			a.tmdbClient = tmdb.NewClient(a.cfg)
			t.Cleanup(a.tmdbClient.Close)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			const key = "Zabiraja.Chjensa.2009.mkv"
			candidateID := 25405
			title := "Taking Chance"
			if scenario == "unrelated" {
				candidateID, title = 9115, "Plausible Harbour"
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				year := 2009
				row := ai.RecognizedTitle{RequestID: "recognition-0", OriginalFile: key, MediaType: "movie", Year: &year, Status: "unresolved"}
				if (strings.Contains(string(body), "previous_rejection") && scenario != "clean_retry") || scenario == "manual_clean_retry" {
					row.ENTitle, row.Confidence, row.Status = title, 1, "resolved"
					switch scenario {
					case "low_confidence":
						row.Confidence = 0.1
					case "other_year":
						year = 2024
					case "other_type":
						row.MediaType = "tv"
					}
				}
				payload, _ := json.Marshal([]ai.RecognizedTitle{row})
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, payload)
			}))
			defer server.Close()
			t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
			a.aiClient = ai.NewClient(a.cfg)
			a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				response := `{"results":[]}`
				switch req.URL.Path {
				case "/3/search/movie":
					if strings.EqualFold(req.URL.Query().Get("query"), title) && scenario != "tmdb_missing" && scenario != "manual_clean_retry" {
						if scenario == "api_error" {
							return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
						}
						response = fmt.Sprintf(`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"2009-01-01"}]}`, candidateID, title, title)
					}
				case "/3/search/tv":
				case "/3/movie/777":
					response = `{"id":777,"title":"Ручний вибір","original_title":"Manual choice","release_date":"2009-01-01","overview":"Повний український опис."}`
				case fmt.Sprintf("/3/movie/%d", candidateID):
					if scenario == "concurrent_confirmation" {
						if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: key, TMDBID: 777, MediaType: "movie"}); err != nil {
							return nil, err
						}
					}
					if scenario == "cancelled" {
						cancel()
					}
					response = fmt.Sprintf(`{"id":%d,"title":"Інший твір","original_title":%q,"release_date":"2009-01-01","overview":"Повний український опис."}`, candidateID, title)
				default:
					return nil, fmt.Errorf("unexpected fixture endpoint %s", req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
			}))
			prior := storage.ReviewCandidate{TMDBID: 999, MediaType: "movie", Title: "Prior title", Year: 2009}
			switch scenario {
			case "cancelled", "clean_retry", "manual_clean_retry", "api_error", "concurrent_confirmation":
				_, err := a.db.SaveRecognitionRetries(ctx, []storage.Movie{buildUnresolvedMovie(key, key)}, nil, map[string]storage.ReviewCandidate{key: prior})
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "manual_clean_retry" {
				if err := a.updateMovie(ctx, key, ""); err != nil || calls.Load() != 1 {
					t.Fatalf("manual verification: AI=%d err=%v", calls.Load(), err)
				}
				assertNullReviewCandidate(t, a.cfg.DBPath, key)
				return
			}
			result := a.recognizeAutomaticScan(ctx, []string{filepath.Join(dir, key)})
			movie, candidate, err := a.db.GetMovieAndReviewCandidate(t.Context(), key)
			if err != nil || movie == nil || result.tmdbAccepted != 0 || result.aiAccepted != 0 || len(result.translationQueue) != 0 || calls.Load() != 2 {
				t.Fatalf("recognition=%+v movie=%+v candidate=%+v AI=%d err=%v", result, movie, candidate, calls.Load(), err)
			}
			if scenario == "concurrent_confirmation" {
				if movie.TmdbID != 777 || movie.NeedsReview || candidate.Valid() {
					t.Fatalf("manual identity overwritten: %+v %+v", movie, candidate)
				}
				assertNullReviewCandidate(t, a.cfg.DBPath, key)
				return
			}
			if movie.TmdbID != 0 || !movie.NeedsReview || movie.ReviewReason != "unresolved" {
				t.Fatalf("automatic identity changed: %+v", movie)
			}
			switch scenario {
			case "cancelled", "api_error":
				if candidate != prior {
					t.Fatalf("prior candidate lost: %+v", candidate)
				}
				return
			case "clean_retry", "low_confidence", "other_year", "other_type", "tmdb_missing":
				assertNullReviewCandidate(t, a.cfg.DBPath, key)
				return
			}
			if candidate.TMDBID != candidateID || candidate.MediaType != "movie" || candidate.Year != 2009 {
				t.Fatalf("unexpected persisted candidate: %+v", candidate)
			}
			// Close all App resources and open the same SQLite file from a new App.
			a.shutdown(t.Context())
			restarted := NewApp()
			restarted.ctx, restarted.cfg, restarted.eventEmitter = t.Context(), a.cfg, a.eventEmitter
			restarted.db, err = storage.New(a.cfg.DBPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { restarted.shutdown(t.Context()) })
			if err := restarted.db.InitSchema(t.Context()); err != nil {
				t.Fatal(err)
			}
			// Test the restarted App with a new TMDB client and a new mock transport.
			restarted.tmdbClient = tmdb.NewClient(a.cfg)
			var searchRequests int
			restarted.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				body := `{"results":[]}`
				if strings.HasPrefix(req.URL.Path, "/3/search/") {
					searchRequests++
				} else if scenario == "restart" && req.URL.Path == "/3/movie/25405" {
					body = `{"id":25405,"title":"Забираючи Ченса","original_title":"Taking Chance","release_date":"2009-01-01","overview":"Повний український опис."}`
				} else {
					return nil, fmt.Errorf("unexpected manual endpoint %s", req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			list, err := restarted.SearchTMDBCandidates(CandidateSearchRequest{Filename: key, MediaType: "auto"})
			if err != nil || len(list) != 1 || list[0].TMDBID != candidateID || searchRequests != 8 || calls.Load() != 2 {
				t.Fatalf("manual list after restart: %+v searches=%d AI=%d err=%v", list, searchRequests, calls.Load(), err)
			}
			if scenario == "unrelated" {
				return
			}
			if err := restarted.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: key, TMDBID: 25405, MediaType: "movie"}); err != nil {
				t.Fatal(err)
			}
			movie, err = restarted.db.GetMovieByFilename(t.Context(), key)
			if err != nil || movie == nil || movie.TmdbID != 25405 || movie.MediaType != "movie" || movie.NeedsReview || movie.RecognitionSource != "manual_id" {
				t.Fatalf("manual confirmation: %+v %v", movie, err)
			}
			assertNullReviewCandidate(t, a.cfg.DBPath, key)
		})
	}
}

func assertNullReviewCandidate(t *testing.T, path, filename string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var absent bool
	if err := db.QueryRowContext(t.Context(), "SELECT review_candidate IS NULL FROM movies WHERE filename=?", filename).Scan(&absent); err != nil || !absent {
		t.Fatalf("expected SQL NULL for %s: %v", filename, err)
	}
}

func TestReviewCandidateVariantsPreserveBaseline(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	const key = "Regular Film.2009.mkv"
	var movieIDs []int
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		results := make([]map[string]any, 0)
		if strings.EqualFold(req.URL.Query().Get("query"), "Regular Film") {
			if req.URL.Path == "/3/search/movie" {
				for i, id := range movieIDs {
					results = append(results, map[string]any{"id": id, "title": "Regular Film", "release_date": "2009-01-01", "popularity": 10 - i})
				}
			} else {
				results = append(results, map[string]any{"id": 21, "name": "Regular Film", "first_air_date": "2009-01-01", "popularity": 2})
			}
		}
		body, _ := json.Marshal(map[string]any{"results": results})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	}))
	for _, tc := range []struct {
		name, filter, title string
		movieIDs            []int
		want                []string
	}{
		{"append_after_other_type", "auto", "", []int{22}, []string{"movie:22", "tv:21", "movie:21"}},
		{"dedup", "auto", "", []int{21}, []string{"movie:21", "tv:21"}},
		{"movie_filter", " MOVIE ", "", []int{22}, []string{"movie:22", "movie:21"}},
		{"tv_filter", "tv", "", nil, []string{"tv:21"}},
		{"full", "movie", "", []int{22, 23, 24, 25, 26}, []string{"movie:22", "movie:23", "movie:24", "movie:25", "movie:26"}},
		{"explicit_title", "movie", "User Supplied Title", []int{22}, []string{"movie:22"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movieIDs = tc.movieIDs
			_, err := a.db.SaveRecognitionRetries(t.Context(), []storage.Movie{buildUnresolvedMovie(key, key)}, nil,
				map[string]storage.ReviewCandidate{key: {TMDBID: 21, MediaType: "movie", Title: "Another film", Year: 2009}})
			if err != nil {
				t.Fatal(err)
			}
			list, err := a.SearchTMDBCandidates(CandidateSearchRequest{Filename: key, MediaType: tc.filter, Title: tc.title})
			var ids []string
			for _, candidate := range list {
				ids = append(ids, fmt.Sprintf("%s:%d", candidate.MediaType, candidate.TMDBID))
			}
			if err != nil || !slices.Equal(ids, tc.want) {
				t.Fatalf("list=%v want=%v err=%v", ids, tc.want, err)
			}
		})
	}
}
