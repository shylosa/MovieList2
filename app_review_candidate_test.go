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
		"abstain", "manual_abstain", "api_error", "invalid_action", "other_year", "other_type", "tmdb_missing"} {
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
				year := 2009
				row := ai.RecognizedTitle{RequestID: "recognition-0", Action: "propose", SearchTitle: title, MediaType: "movie", Year: &year}
				switch scenario {
				case "abstain", "manual_abstain":
					row = ai.RecognizedTitle{RequestID: "recognition-0", Action: "abstain"}
				case "invalid_action":
					row.Action = "guess"
				case "other_year":
					year = 2024
				case "other_type":
					row.MediaType = "tv"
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
					if strings.EqualFold(req.URL.Query().Get("query"), title) && scenario != "tmdb_missing" && scenario != "manual_abstain" {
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
			case "cancelled", "abstain", "manual_abstain", "api_error", "concurrent_confirmation":
				_, err := a.db.SaveUnconfirmedRecognition(ctx, []storage.Movie{buildUnresolvedMovie(key, key)}, nil, map[string]storage.ReviewCandidate{key: prior})
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "manual_abstain" {
				if err := a.updateMovie(ctx, key, ""); err != nil || calls.Load() != 1 {
					t.Fatalf("manual verification: AI=%d err=%v", calls.Load(), err)
				}
				_, hint, err := a.db.GetMovieAndReviewCandidate(ctx, key)
				if err != nil || hint != prior {
					t.Fatalf("prior candidate lost: %+v, %v", hint, err)
				}
				return
			}
			result := a.recognizeAutomaticScan(ctx, []string{filepath.Join(dir, key)})
			movie, candidate, err := a.db.GetMovieAndReviewCandidate(t.Context(), key)
			if err != nil || movie == nil || result.tmdbAccepted != 0 || result.aiAccepted != 0 || len(result.translationQueue) != 0 || calls.Load() != 1 {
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
			case "cancelled", "api_error", "abstain":
				if candidate != prior {
					t.Fatalf("prior candidate lost: %+v", candidate)
				}
				return
			case "invalid_action", "tmdb_missing":
				assertNullReviewCandidate(t, a.cfg.DBPath, key)
				return
			}
			if candidate.TMDBID != candidateID || candidate.MediaType != "movie" || candidate.Year != 2009 {
				t.Fatalf("unexpected persisted candidate: %+v", candidate)
			}
			if scenario == "other_year" || scenario == "other_type" {
				return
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
			if err != nil || len(list) != 1 || list[0].TMDBID != candidateID || searchRequests != 14 || calls.Load() != 1 {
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

func TestVariantsReturnsStoredHintOnPartialTMDBError(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status, tvAttempts int
	}{
		{"retryable", http.StatusServiceUnavailable, 3},
		{"authorization", http.StatusUnauthorized, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, dir := newTestAppDB(t, nil)
			a.ctx = t.Context()
			a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
			a.cfg.TMDBAPIKey = "fixture"
			a.tmdbClient = tmdb.NewClient(a.cfg)
			const file = "Zabiraja.Chjensa.2009.mkv"
			hint := storage.ReviewCandidate{TMDBID: 25405, MediaType: "movie", Title: "Taking Chance", Year: 2009}
			if _, err := a.db.SaveUnconfirmedRecognition(t.Context(), []storage.Movie{buildUnresolvedMovie(file, file)},
				nil, map[string]storage.ReviewCandidate{file: hint}); err != nil {
				t.Fatal(err)
			}
			var calls []string
			a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.URL.Path+" "+req.URL.Query().Get("page"))
				if req.URL.Path == "/3/search/movie" {
					return fixtureResponse(`{"total_pages":3,"results":[{"id":2,"title":"Weak match","release_date":"2009-01-01"}]}`)
				}
				return &http.Response{StatusCode: tc.status, Body: http.NoBody}, nil
			}))
			got, err := a.SearchTMDBVariants(CandidateSearchRequest{Filename: file, MediaType: "auto"})
			wantCalls := []string{"/3/search/movie "}
			for range tc.tvAttempts {
				wantCalls = append(wantCalls, "/3/search/tv ")
			}
			if err != nil || got.Warning == "" || len(got.Candidates) != 2 ||
				got.Candidates[0].TMDBID != 2 || got.Candidates[1].TMDBID != 25405 ||
				!slices.Equal(calls, wantCalls) {
				t.Fatalf("result=%+v err=%v requests=%v", got, err, calls)
			}
		})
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
		if strings.EqualFold(req.URL.Query().Get("query"), "Regular Film") || strings.EqualFold(req.URL.Query().Get("query"), "User Supplied Title") {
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
			_, err := a.db.SaveUnconfirmedRecognition(t.Context(), []storage.Movie{buildUnresolvedMovie(key, key)}, nil,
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

func TestDomKoncaVremjonUnverifiedProposalSavedWithReview(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	a.ctx = t.Context()
	a.cfg.MediaFolderPath = dir
	a.cfg.DBPath = filepath.Join(dir, "movies.db")
	a.cfg.PostersDir = filepath.Join(dir, "posters")
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
	a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)

	const filename = "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi"
	const movieID = 207686
	const originalTitle = "La casa del fin de los tiempos"
	year := 2013
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := json.Marshal([]ai.RecognizedTitle{{
			RequestID:   "recognition-0",
			Action:      "propose",
			SearchTitle: originalTitle,
			MediaType:   "movie",
			Year:        &year,
		}})
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, payload)
	}))
	defer server.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	a.aiClient = ai.NewClient(a.cfg)
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if req.URL.Query().Get("query") == originalTitle {
				return fixtureResponse(fmt.Sprintf(`{"results":[{"id":%d,"title":"The House at the End of Time","original_title":%q,"release_date":"2013-06-21","vote_count":450}]}`, movieID, originalTitle))
			}
		case fmt.Sprintf("/3/movie/%d", movieID):
			return fixtureResponse(fmt.Sprintf(`{"id":%d,"title":"Будинок у кінці часів","original_title":%q,"release_date":"2013-06-21","runtime":101,"overview":"Повний український опис фільму.","vote_count":450,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`, movieID, originalTitle))
		case fmt.Sprintf("/3/movie/%d/credits", movieID):
			return fixtureResponse(fmt.Sprintf(`{"id":%d,"cast":[]}`, movieID))
		}
		return fixtureResponse(`{"results":[]}`)
	}))

	result := a.recognizeAutomaticScan(t.Context(), []string{filepath.Join(dir, filename)})
	if result.aiAccepted != 1 || result.unresolved != 0 || len(result.translationQueue) != 1 || result.translationQueue[0] != filename {
		t.Fatalf("unexpected scan result: %+v", result)
	}
	movie, candidate, err := a.db.GetMovieAndReviewCandidate(t.Context(), filename)
	if err != nil || movie == nil || movie.TmdbID != movieID || movie.MediaType != "movie" ||
		!movie.NeedsReview || movie.ReviewReason != "filename_title_unverified" || candidate.Valid() {
		t.Fatalf("expected NeedsReview acceptance without B1, got movie=%+v candidate=%+v err=%v", movie, candidate, err)
	}
	assertNullReviewCandidate(t, a.cfg.DBPath, filename)
}
