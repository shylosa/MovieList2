package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
)

// --- app_candidates_test.go ---

func TestOculusAmbiguityCanBeResolvedManually(t *testing.T) {
	const filename = "Oculus 2013 BDRip.avi"
	const featureID, shortID = 157547, 385938
	const searchResults = `{"results":[
		{"id":157547,"title":"Oculus","original_title":"Oculus","release_date":"2014-01-01","original_language":"en","popularity":5},
		{"id":385938,"title":"Oculus","original_title":"Oculus","release_date":"2013-01-01","original_language":"nl"}
	]}`
	a, db := newConfirmTestApp(t)
	ctx := t.Context()
	a.ctx = ctx
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.cfg.MediaFolderPath = t.TempDir()
	a.cfg.TMDBAPIKey = "fixture"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	path := filepath.Join(a.cfg.MediaFolderPath, filename)

	var calls []string
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		endpoint := req.URL.Path
		query := req.URL.Query()
		calls = append(calls, endpoint+" "+query.Get("language")+" "+query.Get("year"))
		var body string
		switch endpoint {
		case "/3/search/movie", "/3/search/tv":
			if query.Get("query") != "Oculus" {
				return nil, fmt.Errorf("unexpected title in %s", endpoint)
			}
			body = `{"results":[]}`
			if endpoint == "/3/search/movie" {
				body = searchResults
			}
		case "/3/movie/385938", "/3/movie/157547":
			date, runtime := "2013-01-01", 14
			if endpoint == "/3/movie/157547" {
				date, runtime = "2014-01-01", 105
			}
			body = fmt.Sprintf(`{"id":%s,"title":"Окулус","original_title":"Oculus","release_date":%q,"runtime":%d,"overview":"Український опис."}`,
				strings.TrimPrefix(endpoint, "/3/movie/"), date, runtime)
		case "/3/movie/157547/credits":
			body = `{"id":157547,"cast":[]}`
		default:
			return nil, fmt.Errorf("unexpected local request %s", endpoint)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))

	scan := a.recognizeAutomaticScan(ctx, a.filterUnprocessed(ctx, []string{path}))
	if scan.tmdbAccepted != 1 || scan.aiAccepted != 0 || scan.unresolved != 0 {
		t.Fatalf("scan: %+v", scan)
	}
	got, err := db.GetMovieByFilename(ctx, filename)
	if err != nil || got == nil || got.TmdbID != featureID || got.MediaType != "movie" {
		t.Fatalf("automatic identity: %+v, %v", got, err)
	}
	if got.NeedsReview || got.ReviewReason != "" {
		t.Errorf("automatic review: %+v", got)
	}

	variants, err := a.SearchTMDBCandidates(CandidateSearchRequest{Filename: filename, MediaType: "auto"})
	if err != nil || !slices.ContainsFunc(variants, func(candidate tmdb.TMDBCandidate) bool {
		return candidate.TMDBID == shortID && candidate.MediaType == tmdb.MediaTypeMovie
	}) {
		t.Fatalf("short missing from variants: %+v, %v", variants, err)
	}
	if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: filename, TMDBID: shortID, MediaType: "movie"}); err != nil {
		t.Fatal(err)
	}
	manual, err := db.GetMovieByFilename(ctx, filename)
	if err != nil || manual == nil || manual.TmdbID != shortID || manual.MediaType != "movie" ||
		manual.RecognitionSource != "manual_id" || manual.NeedsReview || manual.ReviewReason != "" {
		t.Fatalf("manual confirmation: %+v, %v", manual, err)
	}

	pending := a.filterUnprocessed(ctx, []string{path})
	if len(pending) != 0 {
		t.Fatalf("confirmed file queued for recognition: %v", pending)
	}
	a.recognizeAutomaticScan(ctx, pending)
	if again, err := db.GetMovieByFilename(ctx, filename); err != nil || again == nil || *again != *manual {
		t.Fatalf("confirmed record after repeat scan: %+v, %v", again, err)
	}
	wantCalls := []string{"/3/search/movie en-US 2013", "/3/movie/385938 uk-UA ",
		"/3/search/movie en-US ", "/3/movie/157547 uk-UA ", "/3/movie/157547/credits uk-UA ",
		"/3/search/movie en-US ", "/3/search/tv en-US ", "/3/movie/385938 uk-UA "}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("HTTP sequence: got %q, want %q", calls, wantCalls)
	}
}

func TestStage26CountryPolicyAutomaticAndManual(t *testing.T) {
	a, db := newConfirmTestApp(t)
	ctx := t.Context()
	a.ctx = ctx
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.cfg.MediaFolderPath = t.TempDir()
	a.cfg.TMDBAPIKey = "fixture"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	const filename = "Red Gate.2014.mkv"
	path := filepath.Join(a.cfg.MediaFolderPath, filename)
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/3/search/movie":
			body = `{"results":[{"id":265180,"title":"Red Gate","release_date":"2014-01-01"}]}`
		case "/3/search/tv":
			body = `{"results":[]}`
		case "/3/movie/265180":
			body = `{"id":265180,"title":"Червона брама","original_title":"Red Gate","overview":"Розповідь про українські міста","release_date":"2014-01-01","runtime":110,"production_countries":[{"iso_3166_1":"RU"}]}`
		default:
			t.Errorf("unexpected endpoint %s", req.URL.Path)
			return nil, tmdb.ErrNotFound
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	scan := a.recognizeAutomaticScan(ctx, []string{path})
	if scan.tmdbAccepted != 0 || scan.aiAccepted != 0 || scan.unresolved != 1 {
		t.Fatalf("scan: %+v", scan)
	}
	row, err := db.GetMovieByFilename(ctx, filename)
	if err != nil || row == nil || row.TmdbID != 0 || !row.NeedsReview {
		t.Fatalf("policy placeholder: %+v %v", row, err)
	}
	lookup := a.tmdbClient.NewFileRecognition(ctx, tmdb.ParseFilename(path), path)
	_, hint, _, err := lookup.VerifyHypothesis(ctx, "", "Red Gate", 2014)
	if err != nil || hint.TMDBID != 0 {
		t.Fatalf("country policy admitted a B1: %+v, %v", hint, err)
	}
	if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: filename, TMDBID: 265180, MediaType: "movie"}); err != nil {
		t.Fatal(err)
	}
	row, err = db.GetMovieByFilename(ctx, filename)
	if err != nil || row == nil || row.TmdbID != 265180 || row.NeedsReview || row.RecognitionSource != "manual_id" {
		t.Fatalf("manual policy exception: %+v %v", row, err)
	}
}

func TestSearchTMDBCandidatesUsesFilenameInsteadOfWrongStoredTitle(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("query") != "The Bureau" {
			t.Errorf("query=%q", r.URL.Query().Get("query"))
		}
		if r.URL.Path == "/3/search/tv" {
			io.WriteString(w, `{"results":[{"id":62476,"name":"The Bureau","original_name":"Le Bureau des légendes","first_air_date":"2015-04-27","popularity":35}]}`)
			return
		}
		io.WriteString(w, `{"results":[]}`)
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	db, err := storage.New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMovie(ctx, storage.Movie{Filename: "The.Bureau.2015.mkv", TmdbID: 802663, TitleEN: "The Bureau", MediaType: "movie"}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{TMDBAPIKey: "test", PostersDir: t.TempDir()}
	client := tmdb.NewClient(cfg)
	client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
	app := NewApp()
	app.ctx = ctx
	app.db = db
	app.tmdbClient = client
	got, err := app.SearchTMDBCandidates(CandidateSearchRequest{Filename: "The.Bureau.2015.mkv", MediaType: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TMDBID != 62476 {
		t.Fatalf("candidates=%+v", got)
	}
}

func TestSearchTMDBCandidatesRestoresSoftSignInFilenameFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/3/search/movie" || q.Has("year") {
			t.Errorf("unexpected search endpoint or year filter: %s", r.URL.Path)
		}
		if q.Get("query") == "Гениальный план" && q.Get("language") == "en-US" {
			io.WriteString(w, `{"results":[{"id":1561726,"title":"Masterplan","release_date":"2026-01-01"}]}`)
			return
		}
		io.WriteString(w, `{"results":[]}`)
	}))
	defer server.Close()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	client := tmdb.NewClient(&config.Config{TMDBAPIKey: "test", PostersDir: t.TempDir()})
	defer client.Close()
	client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
	app := NewApp()
	app.ctx, app.db, app.tmdbClient = ctx, db, client
	got, err := app.SearchTMDBCandidates(CandidateSearchRequest{
		Filename: "Genialnyj.plan.2026.mkv", Title: "", MediaType: "movie",
	})
	if err != nil || len(got) != 1 || got[0].TMDBID != 1561726 || got[0].MediaType != tmdb.MediaTypeMovie {
		t.Fatalf("candidates = %+v, %v; want movie:1561726", got, err)
	}
}

func TestSearchTMDBCandidatesIgnoresHistoricalAIResolution(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	queries := make([]string, 0, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		query := r.URL.Query().Get("query")
		mu.Lock()
		queries = append(queries, query)
		mu.Unlock()
		switch query {
		case "AI Only Alias":
			// Кандидат, який повертає лише історична L2-назва. R6: її не має бути у запитах.
			io.WriteString(w, `{"results":[{"id":777777,"title":"AI Only Alias","original_title":"AI Only Alias","release_date":"2020-01-01"}]}`)
		case "Le Bureau des légendes":
			if r.URL.Path == "/3/search/movie" {
				io.WriteString(w, `{"results":[]}`)
				return
			}
			io.WriteString(w, `{"results":[{"id":62476,"name":"Le Bureau des légendes","original_name":"Le Bureau des légendes","first_air_date":"2015-04-27"},{"id":89844,"name":"The Bureau","original_name":"The Bureau","first_air_date":"2015-01-01"}]}`)
		default:
			io.WriteString(w, `{"results":[]}`)
		}
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	dbDir := t.TempDir()
	db, err := storage.New(filepath.Join(dbDir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	filename := "Bjuro legend.HDTVRip.GeneralFilm/Bjuro legend.08.HDTVRip.GeneralFilm.avi"
	if err := db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: filename, TmdbID: 62476, TitleEN: "Le Bureau des légendes", TitleUA: "Бюро легенд", Year: "2015", MediaType: "tv"}}); err != nil {
		t.Fatal(err)
	}
	// Історичний запис ai_resolutions у старій БД: редактор R6 його не читає.
	raw, err := sql.Open("sqlite", filepath.Join(dbDir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.ExecContext(ctx, `INSERT INTO ai_resolutions (original_filename, resolved_title, year, media_type, confidence, pipeline_version, provider, model, updated_at) VALUES (?, 'AI Only Alias', 2020, 'movie', 0.99, 25, 'gemini', 'gemini-2.5-flash', '2026-01-01T00:00:00Z')`, filename)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{TMDBAPIKey: "test", PostersDir: t.TempDir()}
	client := tmdb.NewClient(cfg)
	client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
	app := NewApp()
	app.ctx, app.db, app.tmdbClient = ctx, db, client
	got, err := app.SearchTMDBCandidates(CandidateSearchRequest{Filename: filename, MediaType: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	// Поточний запис відфільтровано; лишається лише 89844 зі stored_title-запиту.
	if len(got) != 1 || got[0].TMDBID != 89844 {
		t.Fatalf("candidates=%+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, q := range queries {
		if q == "AI Only Alias" {
			t.Fatalf("historical L2 title used as candidate query: %v", queries)
		}
	}
	if len(queries) == 0 || queries[0] != "Le Bureau des légendes" {
		t.Fatalf("queries=%v", queries)
	}
}

func TestDuplicateMovieIdentitiesNeedReview(t *testing.T) {
	movies := []storage.Movie{
		{Filename: "Ebigejl.2024.mkv", TmdbID: 100, MediaType: "movie", TitleUA: "Улюблені фільми"},
		{Filename: "Completely.Different.2020.mkv", TmdbID: 100, MediaType: "movie", TitleUA: "Улюблені фільми", RecognitionSource: "gemini"},
		{Filename: "Show.S01E01.mkv", TmdbID: 200, MediaType: "tv"},
		{Filename: "Show.S01E02.mkv", TmdbID: 200, MediaType: "tv"},
		{Filename: "Manual.Copy.mkv", TmdbID: 100, MediaType: "movie", RecognitionSource: "manual_id"},
		{Filename: "Confirmed.Copy.mkv", TmdbID: 100, MediaType: "movie", RecognitionSource: "manual_confirmed"},
	}
	patches := duplicateMovieIdentitiesForReview(movies)
	if len(patches) != 2 {
		t.Fatalf("patches=%+v", patches)
	}
	for _, patch := range patches {
		if !patch.NeedsReview || patch.ReviewReason != "duplicate_tmdb_id" {
			t.Fatalf("patch=%+v", patch)
		}
	}
}

func TestExcludeCurrentCandidate(t *testing.T) {
	candidates := []tmdb.TMDBCandidate{
		{TMDBID: 1002109, MediaType: tmdb.MediaTypeMovie},
		{TMDBID: 42, MediaType: tmdb.MediaTypeMovie},
		{TMDBID: 1002109, MediaType: tmdb.MediaTypeTV},
	}
	got := excludeCurrentCandidate(candidates, &storage.Movie{TmdbID: 1002109, MediaType: "movie"})
	if len(got) != 2 || got[0].TMDBID != 42 || got[1].MediaType != tmdb.MediaTypeTV {
		t.Fatalf("filtered candidates=%+v", got)
	}
}

func TestCurrentNeedsReviewCandidateCanBeConfirmed(t *testing.T) {
	current := &storage.Movie{TmdbID: 62476, TitleUA: "Бюро легенд", TitleEN: "Le Bureau des légendes", Year: "2015", MediaType: "tv", NeedsReview: true}
	got := currentReviewCandidate(current)
	if len(got) != 1 || got[0].TMDBID != 62476 || got[0].MediaType != tmdb.MediaTypeTV || got[0].Title != "Бюро легенд" {
		t.Fatalf("current review candidate=%+v", got)
	}
	current.NeedsReview = false
	if got := currentReviewCandidate(current); len(got) != 0 {
		t.Fatalf("trusted current candidate leaked into alternatives: %+v", got)
	}
}

func TestConfirmCandidateKeepsExistingUkrainianPlot(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":586353,"title":"The Master and Margarita","original_title":"Мастер и Маргарита","release_date":"2024-01-25","overview":"Москва, 1930-е годы. Драматурга обвиняют в антисоветчине."}`)
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	db, err := storage.New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	filename := "Master.i.Margarita.2023.WEB-DLRip.AVC.mkv"
	wantTitle := "Майстер і Маргарита"
	wantPlot := "Москва, 1930-ті роки. Драматурга звинувачують в антирадянщині."
	if err := db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: filename, TmdbID: 586353, MediaType: "movie", TitleUA: wantTitle, Plot: wantPlot}}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{TMDBAPIKey: "test", PostersDir: t.TempDir()}
	client := tmdb.NewClient(cfg)
	defer client.Close()
	client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
	app := NewApp()
	app.ctx, app.db, app.cfg, app.tmdbClient = ctx, db, cfg, client
	if err := app.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: filename, TMDBID: 586353, MediaType: "movie"}); err != nil {
		t.Fatal(err)
	}
	movie, err := db.GetMovieByFilename(ctx, filename)
	if err != nil || movie == nil || movie.TitleUA != wantTitle || movie.Plot != wantPlot {
		t.Fatalf("Ukrainian localization was lost: movie=%+v err=%v", movie, err)
	}
}

func TestConfirmCandidateReturnsBeforeBackgroundTranslation(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":1002109,"title":"Суперкопы 80","original_title":"Police Flash 80","release_date":"2026-03-18","overview":"Русский текст с буквой ы","genres":[],"credits":{"cast":[]}}`)
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	db, err := storage.New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	filename := "Superkopy.80.2026.mkv"
	if err := db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: filename, NeedsReview: true}}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{TMDBAPIKey: "test", PostersDir: t.TempDir()}
	client := tmdb.NewClient(cfg)
	defer client.Close()
	client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
	app := NewApp()
	app.ctx, app.db, app.cfg, app.tmdbClient = ctx, db, cfg, client
	app.aiClient = ai.NewClient(cfg)
	started, release := make(chan struct{}), make(chan struct{})
	app.candidateTranslationRunner = func(context.Context, []string, map[string]int) {
		close(started)
		<-release
	}
	updated := make(chan struct{}, 1)
	app.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
		if name == "movie-updated" {
			updated <- struct{}{}
		}
	}
	returned := make(chan error, 1)
	go func() {
		returned <- app.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: filename, TMDBID: 1002109, MediaType: "movie"})
	}()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("confirmation waited for background translation")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background translation did not start")
	}
	movie, err := db.GetMovieByFilename(ctx, filename)
	if err != nil || movie == nil || movie.TmdbID != 1002109 {
		t.Fatalf("foreground selection not persisted: movie=%+v err=%v", movie, err)
	}
	close(release)
	app.wg.Wait()
	select {
	case <-updated:
	default:
		t.Fatal("movie-updated event not emitted")
	}
}

func TestBackgroundTranslationRejectsStaleCandidate(t *testing.T) {
	movies := map[string]storage.Movie{"Film.mkv": {Filename: "Film.mkv", TmdbID: 22, MediaType: "tv"}}
	if _, ok := translationTargetCurrent(movies, "Film.mkv", 11, "tv"); ok {
		t.Fatal("translation for replaced TMDB candidate was accepted")
	}
	if _, ok := translationTargetCurrent(movies, "Film.mkv", 22, "movie"); ok {
		t.Fatal("translation for a different media type with the same numeric ID was accepted")
	}
	if movie, ok := translationTargetCurrent(movies, "Film.mkv", 22, "tv"); !ok || movie.TmdbID != 22 {
		t.Fatalf("current translation target rejected: movie=%+v ok=%v", movie, ok)
	}
}

func TestExplicitMediaTypeWithoutHintUsesDirectFixPath(t *testing.T) {
	if !fixRequestUsesDirectPath(FixRequest{Filename: "Unknown.mkv", MediaType: "tv"}, nil) {
		t.Fatal("explicit TV type without a hint was routed to the untyped Gemini batch")
	}
	if fixRequestUsesDirectPath(FixRequest{Filename: "Unknown.mkv", MediaType: "auto"}, nil) {
		t.Fatal("auto request without a hint should retain the batch fallback")
	}
}

func TestMovieFromTMDBPreservesAmbiguousReviewState(t *testing.T) {
	movie := movieFromTMDB("Ambiguous.2024.mkv", &tmdb.MovieInfo{TMDBID: 42, MediaType: tmdb.MediaTypeMovie, AmbiguousExact: true})
	if !movie.NeedsReview || movie.ReviewReason != "ambiguous_exact" || movie.RecognitionSource != "tmdb" {
		t.Fatalf("movie=%+v", movie)
	}
}

func TestCandidateSearchTitleIgnoresUnresolvedPlaceholder(t *testing.T) {
	filename := "Daniels.Gotta.Die.2022.Dub.WEB-DLRip/Daniels.Gotta.Die.2022.Dub.WEB-DLRip.avi"
	if got := candidateSearchTitle("Unresolved: "+filename, filename); got != "" {
		t.Fatalf("technical placeholder used as query: %q", got)
	}
	if got := candidateSearchTitle(filename, filename); got != "" {
		t.Fatalf("filename placeholder used as query: %q", got)
	}
	parsed := tmdb.ParseFilename(filename)
	if parsed.CleanTitle != "Daniels Gotta Die" {
		t.Fatalf("parsed fallback=%q", parsed.CleanTitle)
	}
}

func TestCandidateSearchTitleRejectsFullAndBasenamePlaceholders(t *testing.T) {
	filename := "Bjuro legend.HDTVRip.GeneralFilm/Bjuro legend.08.HDTVRip.GeneralFilm.avi"
	for _, title := range []string{filename, filepath.Base(filename), "BJuro_LEGEND.08.HDTVRip.GeneralFilm.AVI"} {
		if got := candidateSearchTitle(title, filename); got != "" {
			t.Fatalf("placeholder %q used as query: %q", title, got)
		}
	}
}

func TestCandidateSearchQueriesAreCleanAndDeterministic(t *testing.T) {
	filename := "Bjuro legend.HDTVRip.GeneralFilm/Bjuro legend.08.HDTVRip.GeneralFilm.avi"
	queries := candidateSearchQueries(filepath.Base(filename), filename, nil)
	if len(queries) == 0 || queries[0].source != "filename" || queries[0].title != "Bjuro legend" {
		t.Fatalf("queries=%+v", queries)
	}
	for _, query := range queries {
		lower := strings.ToLower(query.title)
		for _, forbidden := range []string{"08", "hdtvrip", "generalfilm", "avi"} {
			if strings.Contains(lower, forbidden) {
				t.Fatalf("dirty query %+v contains %q", query, forbidden)
			}
		}
	}
}

func TestCandidateSearchQueriesPreferManualThenStoredTitle(t *testing.T) {
	current := &storage.Movie{TmdbID: 62476, TitleEN: "The Bureau", TitleUA: "Бюро легенд", Year: "2015", MediaType: "tv"}
	manualOnly := candidateSearchQueries("Le Bureau des légendes", "Bjuro legend.08.avi", current)
	wantManual := []candidateQuery{{"manual", "Le Bureau des légendes"}}
	if !slices.Equal(manualOnly, wantManual) {
		t.Fatalf("explicit queries=%+v want %+v", manualOnly, wantManual)
	}
	autoQueries := candidateSearchQueries("", "Bjuro legend.08.avi", current)
	wantAuto := []candidateQuery{{"stored_title", "The Bureau"}, {"stored_title", "Бюро легенд"}, {"filename", "Bjuro legend"}}
	if !slices.Equal(autoQueries, wantAuto) {
		t.Fatalf("auto queries=%+v want %+v", autoQueries, wantAuto)
	}
	if year := candidateSearchYear(0, current); year != 2015 {
		t.Fatalf("candidate year=%d", year)
	}
}

func TestBackfillMissingRatingsPreservesReviewAndDoesNotRepeat(t *testing.T) {
	ctx := context.Background()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":157547,"title":"Oculus","original_title":"Oculus","vote_average":6.5,"vote_count":3100}`)
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	db, err := storage.New(filepath.Join(t.TempDir(), "ratings.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMovie(ctx, storage.Movie{Filename: "Oculus.mkv", TmdbID: 157547, MediaType: "movie", NeedsReview: true, ReviewReason: "ambiguous_exact"}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{TMDBAPIKey: "test", PostersDir: t.TempDir()}
	client := tmdb.NewClient(cfg)
	client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
	app := NewApp()
	app.ctx, app.db, app.tmdbClient = ctx, db, client
	if err := app.backfillMissingRatings(ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.backfillMissingRatings(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetMovieByFilename(ctx, "Oculus.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if got.VoteAverage != 6.5 || got.VoteCount != 3100 || !got.NeedsReview || got.ReviewReason != "ambiguous_exact" {
		t.Fatalf("backfilled movie=%+v", got)
	}
	if requests != 1 {
		t.Fatalf("requests=%d, want 1", requests)
	}
}

func TestVariantsReverseFallbackAfterWeakResults(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	a.ctx = t.Context()
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	calls := make(map[string]int)
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query().Get("query")
		key := req.URL.Path + " " + query + " " + req.URL.Query().Get("language")
		calls[key]++
		switch query {
		case "Genialnyj plan":
			return fixtureResponse(`{"results":[{"id":41,"title":"Weak","release_date":"2026-01-01"}]}`)
		case "Гениалный план":
			return fixtureResponse(`{"results":[]}`)
		case "Гениальный план":
			return fixtureResponse(`{"results":[{"id":42,"title":"Гениальный план","release_date":"2026-01-01"}]}`)
		default:
			t.Errorf("unexpected query %q", query)
			return fixtureResponse(`{"results":[]}`)
		}
	}))
	result, err := a.SearchTMDBVariants(CandidateSearchRequest{Filename: "Genialnyj.plan.2026.mkv", MediaType: "movie"})
	if err != nil || len(result.Candidates) != 2 || result.Candidates[0].TMDBID != 42 ||
		result.Candidates[1].TMDBID != 41 || len(calls) != 5 {
		t.Fatalf("result=%+v requests=%v error=%v", result, calls, err)
	}
	for request, count := range calls {
		if count != 1 {
			t.Errorf("duplicate %s, count=%d", request, count)
		}
	}
	if got := cleanCandidateFilenameTitle("Iz.Tmy.2O16.D.avi"); got != "Iz Tmy" {
		t.Fatalf("technical year tail remained: %q", got)
	}
}

func TestBackfillZeroVoteTVDoesNotRepeatOnSecondScan(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	mediaDir := filepath.Join(dir, "media")
	postersDir := filepath.Join(dir, "posters")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a.cfg.BaseDir = dir
	a.cfg.MediaFolderPath = mediaDir
	a.cfg.PostersDir = postersDir
	a.cfg.TMDBAPIKey = "test-key"

	showPath := filepath.Join(mediaDir, "How.to.Get.to.Heaven.From.Belfast.S01E01.mkv")
	if err := os.WriteFile(showPath, []byte("episode"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.db.SaveMovie(t.Context(), storage.Movie{
		Filename:  "How.to.Get.to.Heaven.From.Belfast.S01E01.mkv",
		TmdbID:    246810,
		MediaType: "tv",
		TitleUA:   "Як потрапити на небеса з Белфаста",
		TitleEN:   "How to Get to Heaven from Belfast",
		Plot:      "Український опис серіалу.",
		VoteCount: 0,
	}); err != nil {
		t.Fatal(err)
	}

	requests := 0
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		return fixtureResponse(`{"id":246810,"name":"How to Get to Heaven from Belfast","original_name":"How to Get to Heaven from Belfast","vote_average":0,"vote_count":0}`)
	}))

	// First scan checks TMDB once and records rating_checked_at without looping.
	a.RunScan()
	a.wg.Wait()
	if requests != 1 {
		t.Fatalf("first scan TMDB requests = %d, want 1", requests)
	}

	// Second scan must make 0 TMDB requests for the zero-vote TV entry.
	requests = 0
	a.RunScan()
	a.wg.Wait()
	if requests != 0 {
		t.Fatalf("second scan TMDB requests = %d, want 0", requests)
	}

	// Changing typed identity must reset rating_checked_at so the new ID is checked once.
	if err := a.db.SaveMovie(t.Context(), storage.Movie{
		Filename:  "How.to.Get.to.Heaven.From.Belfast.S01E01.mkv",
		TmdbID:    246811,
		MediaType: "tv",
		TitleUA:   "Інший серіал",
		TitleEN:   "Other Show",
		Plot:      "Опис іншого серіалу.",
		VoteCount: 0,
	}); err != nil {
		t.Fatal(err)
	}
	requests = 0
	if err := a.backfillMissingRatings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("after identity change TMDB requests = %d, want 1", requests)
	}
}

func TestSearchTMDBVariantsCyrillicYoFallback(t *testing.T) {
	const movieID = 207686
	for _, tc := range []struct {
		name, filename, matchTitle string
		wantID                     int
	}{
		{"dom_konca_vremjon_ye", "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi", "Дом конца времен", movieID},
		{"dom_konca_vremjon_yo", "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi", "Дом конца времён", movieID},
		{"bojcovskij_club_c_k", "Bojcovskij.club.1999.mkv", "Бойцовский клуб", 550},
		{"pojezd_je", "Pojezd.v.Pusan.2016.mkv", "Поезд в Пусан", 396535},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newConfirmTestApp(t)
			ctx := t.Context()
			a.ctx = ctx
			a.eventEmitter = func(context.Context, string, ...interface{}) {}
			a.cfg.MediaFolderPath = t.TempDir()
			a.cfg.TMDBAPIKey = "fixture"
			a.tmdbClient = tmdb.NewClient(a.cfg)
			t.Cleanup(a.tmdbClient.Close)

			a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				body := `{"results":[]}`
				if req.URL.Path == "/3/search/movie" && req.URL.Query().Get("query") == tc.matchTitle {
					body = fmt.Sprintf(`{"results":[{"id":%d,"title":%q,"original_title":"Original","release_date":"2013-06-21","vote_count":450}]}`, tc.wantID, tc.matchTitle)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))

			result, err := a.SearchTMDBVariants(CandidateSearchRequest{Filename: tc.filename, MediaType: "auto"})
			if err != nil {
				t.Fatalf("SearchTMDBVariants error: %v", err)
			}
			if !slices.ContainsFunc(result.Candidates, func(c tmdb.TMDBCandidate) bool {
				return c.TMDBID == tc.wantID && c.MediaType == tmdb.MediaTypeMovie
			}) {
				t.Fatalf("expected candidate %d (%s), got %+v", tc.wantID, tc.matchTitle, result.Candidates)
			}
		})
	}
}

func TestParseManualCandidateInput(t *testing.T) {
	cases := []struct {
		name           string
		filename       string
		rawTitle       string
		wantTitle      string
		wantYear       int
		wantExplicit   bool
		wantRefinement bool
		wantBareSplit  bool
	}{
		{
			name:           "standalone_year_refines_cyrillic_filename",
			filename:       "Женщины.avi",
			rawTitle:       "2008",
			wantTitle:      "Женщины",
			wantYear:       2008,
			wantExplicit:   true,
			wantRefinement: true,
		},
		{
			name:           "standalone_year_refines_tv_filename",
			filename:       "Ghosts.S01.mkv",
			rawTitle:       "2021",
			wantTitle:      "Ghosts",
			wantYear:       2021,
			wantExplicit:   true,
			wantRefinement: true,
		},
		{
			name:         "standalone_year_equals_filename_literal_title",
			filename:     "1917.mkv",
			rawTitle:     "1917",
			wantTitle:    "1917",
			wantYear:     0,
			wantExplicit: true,
		},
		{
			name:         "standalone_year_empty_filename_literal_title",
			filename:     ".mkv",
			rawTitle:     "1917",
			wantTitle:    "1917",
			wantYear:     0,
			wantExplicit: true,
		},
		{
			name:         "comma_separated_title_year",
			filename:     "Женщины.avi",
			rawTitle:     "Женщины, 2008",
			wantTitle:    "Женщины",
			wantYear:     2008,
			wantExplicit: true,
		},
		{
			name:         "parenthesized_title_year",
			filename:     "Женщины.avi",
			rawTitle:     "The Women (2008)",
			wantTitle:    "The Women",
			wantYear:     2008,
			wantExplicit: true,
		},
		{
			name:          "bare_trailing_year",
			filename:      "Женщины.avi",
			rawTitle:      "Женщины 2008",
			wantTitle:     "Женщины",
			wantYear:      2008,
			wantExplicit:  true,
			wantBareSplit: true,
		},
		{
			name:         "numeric_title_with_comma_year",
			filename:     "1917.mkv",
			rawTitle:     "1917, 2019",
			wantTitle:    "1917",
			wantYear:     2019,
			wantExplicit: true,
		},
		{
			name:         "future_year_stays_in_title",
			filename:     "Blade.Runner.mkv",
			rawTitle:     "Blade Runner 2049",
			wantTitle:    "Blade Runner 2049",
			wantYear:     0,
			wantExplicit: true,
		},
		{
			name:          "bare_plausible_year_in_title_marks_bare_split",
			filename:      "Wonder.Woman.mkv",
			rawTitle:      "Wonder Woman 1984",
			wantTitle:     "Wonder Woman",
			wantYear:      1984,
			wantExplicit:  true,
			wantBareSplit: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := tmdb.ParseFilename(tc.filename)
			got := parseManualCandidateInput(tc.rawTitle, tc.filename, parsed)
			if got.title != tc.wantTitle || got.year != tc.wantYear ||
				got.explicit != tc.wantExplicit || got.yearRefinement != tc.wantRefinement ||
				got.bareYearSplit != tc.wantBareSplit {
				t.Fatalf("parseManualCandidateInput(%q, %q) = %+v, want title=%q year=%d explicit=%t refinement=%t bareSplit=%t",
					tc.rawTitle, tc.filename, got, tc.wantTitle, tc.wantYear, tc.wantExplicit, tc.wantRefinement, tc.wantBareSplit)
			}
		})
	}
}

func TestSearchTMDBVariantsManualYearAndStandaloneRefinement(t *testing.T) {
	t.Run("comma_year_and_standalone_year_send_year_filter_without_bare_noise", func(t *testing.T) {
		for _, input := range []string{"Женщины, 2008", "2008"} {
			t.Run(input, func(t *testing.T) {
				a, _ := newTestAppDB(t, nil)
				a.ctx = t.Context()
				a.tmdbClient = tmdb.NewClient(a.cfg)
				t.Cleanup(a.tmdbClient.Close)

				var seenQueries []string
				a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					q := req.URL.Query()
					query := q.Get("query")
					yearParam := q.Get("year")
					if req.URL.Path == "/3/search/tv" {
						yearParam = q.Get("first_air_date_year")
					}
					seenQueries = append(seenQueries, req.URL.Path+"|"+query+"|"+yearParam)
					if query == "2008" {
						t.Errorf("must not search literal title %q", query)
					}
					if yearParam != "2008" {
						t.Errorf("expected year filter 2008 on manual search, got query=%q year=%q path=%s", query, yearParam, req.URL.Path)
					}
					if req.URL.Path == "/3/search/movie" && query == "Женщины" && yearParam == "2008" {
						return fixtureResponse(`{"results":[{"id":12154,"title":"Женщины","original_title":"The Women","release_date":"2008-09-12","vote_count":420}]}`)
					}
					return fixtureResponse(`{"results":[]}`)
				}))

				res, err := a.SearchTMDBVariants(CandidateSearchRequest{
					Filename:  "Женщины.avi",
					Title:     input,
					MediaType: "auto",
				})
				if err != nil {
					t.Fatalf("SearchTMDBVariants error: %v", err)
				}
				if len(res.Candidates) != 1 || res.Candidates[0].TMDBID != 12154 || res.Candidates[0].Year != 2008 {
					t.Fatalf("candidates=%+v queries=%v, want movie:12154 (2008)", res.Candidates, seenQueries)
				}
			})
		}
	})

	t.Run("standalone_year_matching_filename_searches_literal_title", func(t *testing.T) {
		a, _ := newTestAppDB(t, nil)
		a.ctx = t.Context()
		a.tmdbClient = tmdb.NewClient(a.cfg)
		t.Cleanup(a.tmdbClient.Close)

		a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query()
			if q.Get("query") != "1917" {
				t.Errorf("expected literal query 1917, got %q", q.Get("query"))
			}
			if q.Has("year") || q.Has("first_air_date_year") {
				t.Errorf("unexpected year filter for literal title 1917: %s", req.URL.RawQuery)
			}
			if req.URL.Path == "/3/search/movie" {
				return fixtureResponse(`{"results":[{"id":530915,"title":"1917","original_title":"1917","release_date":"2019-12-25","vote_count":12000}]}`)
			}
			return fixtureResponse(`{"results":[]}`)
		}))

		res, err := a.SearchTMDBVariants(CandidateSearchRequest{
			Filename:  "1917.mkv",
			Title:     "1917",
			MediaType: "movie",
		})
		if err != nil || len(res.Candidates) != 1 || res.Candidates[0].TMDBID != 530915 {
			t.Fatalf("res=%+v err=%v, want movie:530915", res, err)
		}
	})

	t.Run("bare_trailing_year_retries_unsplit_query_on_zero_hits", func(t *testing.T) {
		a, _ := newTestAppDB(t, nil)
		a.ctx = t.Context()
		a.tmdbClient = tmdb.NewClient(a.cfg)
		t.Cleanup(a.tmdbClient.Close)

		var seen []string
		a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query()
			seen = append(seen, q.Get("query")+"|"+q.Get("year"))
			if q.Get("query") == "Wonder Woman 1984" && q.Get("year") == "" {
				return fixtureResponse(`{"results":[{"id":464052,"title":"Wonder Woman 1984","original_title":"Wonder Woman 1984","release_date":"2020-12-16","vote_count":8500}]}`)
			}
			return fixtureResponse(`{"results":[]}`)
		}))

		res, err := a.SearchTMDBVariants(CandidateSearchRequest{
			Filename:  "WW84.mkv",
			Title:     "Wonder Woman 1984",
			MediaType: "movie",
		})
		if err != nil || len(res.Candidates) != 1 || res.Candidates[0].TMDBID != 464052 {
			t.Fatalf("res=%+v seen=%v err=%v, want movie:464052", res, seen, err)
		}
		if !slices.Contains(seen, "Wonder Woman|1984") || !slices.Contains(seen, "Wonder Woman 1984|") {
			t.Fatalf("expected split attempt then unsplit retry, got %v", seen)
		}
	})

	t.Run("future_year_blade_runner_2049_not_split", func(t *testing.T) {
		a, _ := newTestAppDB(t, nil)
		a.ctx = t.Context()
		a.tmdbClient = tmdb.NewClient(a.cfg)
		t.Cleanup(a.tmdbClient.Close)

		a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			q := req.URL.Query()
			if q.Get("query") != "Blade Runner 2049" || q.Has("year") {
				t.Errorf("unexpected query=%q raw=%s", q.Get("query"), req.URL.RawQuery)
			}
			return fixtureResponse(`{"results":[{"id":335984,"title":"Blade Runner 2049","original_title":"Blade Runner 2049","release_date":"2017-10-04","vote_count":13000}]}`)
		}))

		res, err := a.SearchTMDBVariants(CandidateSearchRequest{
			Filename:  "BR.mkv",
			Title:     "Blade Runner 2049",
			MediaType: "movie",
		})
		if err != nil || len(res.Candidates) != 1 || res.Candidates[0].TMDBID != 335984 {
			t.Fatalf("res=%+v err=%v, want movie:335984", res, err)
		}
	})
}

func TestSearchTMDBVariantsManualAIFallback(t *testing.T) {
	for _, tc := range []struct {
		name           string
		filename       string
		input          string
		wantAIQuery    string
		wantAIYear     int
		proposedTitle  string
		proposedYear   int
		wantTMDBID     int
		forbiddenQuery string
	}{
		{
			name:           "manual_hint_zero_tmdb_hits_escalates_to_ai_without_bare_filename",
			filename:       "Женщины.avi",
			input:          "Жинки ремейк, 2008",
			wantAIQuery:    "Жинки ремейк",
			wantAIYear:     2008,
			proposedTitle:  "The Women",
			proposedYear:   2008,
			wantTMDBID:     12154,
			forbiddenQuery: "Женщины|",
		},
		{
			name:           "standalone_year_zero_tmdb_hits_escalates_to_ai_without_bare_filename",
			filename:       "Женщины.avi",
			input:          "2008",
			wantAIQuery:    "Женщины",
			wantAIYear:     2008,
			proposedTitle:  "The Women",
			proposedYear:   2008,
			wantTMDBID:     12154,
			forbiddenQuery: "Женщины|",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestAppDB(t, nil)
			a.ctx = t.Context()
			a.cfg.TMDBAPIKey = "fixture"
			a.cfg.GeminiAPIKey = "fixture"
			a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
			a.tmdbClient = tmdb.NewClient(a.cfg)
			t.Cleanup(a.tmdbClient.Close)

			var aiCalls int
			var aiPrompt string
			aiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				aiCalls++
				body, _ := io.ReadAll(r.Body)
				aiPrompt = string(body)
				year := tc.proposedYear
				payload, _ := json.Marshal([]ai.RecognizedTitle{{
					RequestID:   "manual-candidate-0",
					Action:      "propose",
					SearchTitle: tc.proposedTitle,
					Year:        &year,
				}})
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, payload)
			}))
			defer aiServer.Close()
			t.Setenv("GOOGLE_GEMINI_BASE_URL", aiServer.URL)
			a.aiClient = ai.NewClient(a.cfg)
			t.Cleanup(a.aiClient.Close)

			var tmdbCalls []string
			a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				q := req.URL.Query()
				query := q.Get("query")
				yearParam := q.Get("year")
				if req.URL.Path == "/3/search/tv" {
					yearParam = q.Get("first_air_date_year")
				}
				entry := query + "|" + yearParam
				tmdbCalls = append(tmdbCalls, entry)
				if entry == tc.forbiddenQuery {
					t.Errorf("fell back to bare unfiltered filename query %q", entry)
				}
				if req.URL.Path == "/3/search/movie" && query == tc.proposedTitle && yearParam == strconv.Itoa(tc.proposedYear) {
					return fixtureResponse(fmt.Sprintf(`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-09-12","vote_count":420}]}`,
						tc.wantTMDBID, tc.proposedTitle, tc.proposedTitle, tc.proposedYear))
				}
				return fixtureResponse(`{"results":[]}`)
			}))

			res, err := a.SearchTMDBVariants(CandidateSearchRequest{
				Filename:  tc.filename,
				Title:     tc.input,
				MediaType: "movie",
			})
			if err != nil {
				t.Fatalf("SearchTMDBVariants error: %v", err)
			}
			if aiCalls != 1 {
				t.Fatalf("aiCalls=%d, want 1", aiCalls)
			}
			if !strings.Contains(aiPrompt, tc.wantAIQuery) || !strings.Contains(aiPrompt, strconv.Itoa(tc.wantAIYear)) {
				t.Fatalf("AI prompt missing expected query/year (%q, %d): %s", tc.wantAIQuery, tc.wantAIYear, aiPrompt)
			}
			if len(res.Candidates) != 1 || res.Candidates[0].TMDBID != tc.wantTMDBID {
				t.Fatalf("candidates=%+v tmdbCalls=%v, want movie:%d", res.Candidates, tmdbCalls, tc.wantTMDBID)
			}
		})
	}
}

// --- app_confirm_test.go ---

func newConfirmTestApp(t *testing.T) (*App, *storage.DB) {
	t.Helper()
	ctx := context.Background()
	tempDB := filepath.Join(t.TempDir(), "movies.db")
	db, err := storage.New(tempDB)
	if err != nil {
		t.Fatalf("failed to init db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("failed to init schema: %v", err)
	}
	app := NewApp()
	app.db = db
	app.cfg = &config.Config{DBPath: tempDB, PostersDir: t.TempDir()}
	return app, db
}

func seedReviewMovie(t *testing.T, db *storage.DB, movie storage.Movie) {
	t.Helper()
	if err := db.SaveMovie(context.Background(), movie); err != nil {
		t.Fatalf("seed movie: %v", err)
	}
}

func reviewTestMovie() storage.Movie {
	return storage.Movie{
		Filename:              "the-change-up.2011.mkv",
		TmdbID:                12345,
		TitleUA:               "Зміна долі",
		TitleEN:               "The Change-Up",
		Year:                  "2011",
		Plot:                  "Два друга міняються тілами.",
		Genres:                "Комедія",
		Cast:                  "Ryan Reynolds, Jason Bateman",
		PosterURL:             "https://image.tmdb.org/t/p/w500/poster.jpg",
		LocalPosterPath:       "posters/12345_the-change-up.2011.mkv.jpg",
		MediaType:             "movie",
		RecognitionSource:     "auto",
		RecognitionConfidence: 0.9,
		VerificationScore:     0.4,
		NeedsReview:           true,
		ReviewReason:          "low_verification_score",
		VoteAverage:           6.4,
		VoteCount:             1200,
	}
}

func TestConfirmMovieReviewClearsFlagAndKeepsMetadata(t *testing.T) {
	app, db := newConfirmTestApp(t)
	seedReviewMovie(t, db, reviewTestMovie())

	updated, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "movie")
	if err != nil {
		t.Fatalf("ConfirmMovieReview failed: %v", err)
	}
	if updated == nil || updated.NeedsReview {
		t.Fatalf("expected NeedsReview=false, got %+v", updated)
	}
	if updated.ReviewReason != "" {
		t.Fatalf("expected ReviewReason cleared, got %q", updated.ReviewReason)
	}

	stored, err := db.GetMovieByFilename(context.Background(), "the-change-up.2011.mkv")
	if err != nil || stored == nil {
		t.Fatalf("reload failed: %v %v", stored, err)
	}
	want := reviewTestMovie()
	want.NeedsReview = false
	want.ReviewReason = ""
	want.RecognitionSource = "manual_confirmed"
	stored.ID = 0 // rowid не є частиною review-контракту
	if *stored != want {
		t.Fatalf("stored record changed beyond review state:\n got %+v\nwant %+v", *stored, want)
	}
	if stored.TmdbID != 12345 || stored.MediaType != "movie" || stored.TitleUA != "Зміна долі" ||
		stored.Plot != "Два друга міняються тілами." || stored.PosterURL == "" || stored.VoteCount != 1200 {
		t.Fatalf("metadata must stay untouched, got %+v", *stored)
	}
}

func TestConfirmMovieReviewSurvivesDuplicateIdentityAudit(t *testing.T) {
	app, db := newConfirmTestApp(t)
	ctx := t.Context()
	first := storage.Movie{
		Filename:          "BloodShot.2020.mkv",
		TmdbID:            338762,
		TitleUA:           "Бладшот",
		TitleEN:           "Bloodshot",
		Year:              "2020",
		MediaType:         "movie",
		RecognitionSource: "tmdb",
	}
	second := storage.Movie{
		Filename:          "Бладшот - Bloodshot.2020.mkv",
		TmdbID:            338762,
		TitleUA:           "Бладшот",
		TitleEN:           "Bloodshot",
		Year:              "2020",
		MediaType:         "movie",
		RecognitionSource: "tmdb",
	}
	seedReviewMovie(t, db, first)
	seedReviewMovie(t, db, second)

	if err := app.auditDuplicateMovieIdentities(ctx); err != nil {
		t.Fatalf("initial auditDuplicateMovieIdentities: %v", err)
	}
	for _, filename := range []string{first.Filename, second.Filename} {
		row, err := db.GetMovieByFilename(ctx, filename)
		if err != nil || row == nil || !row.NeedsReview || row.ReviewReason != "duplicate_tmdb_id" {
			t.Fatalf("expected %s flagged as duplicate_tmdb_id, got %+v (err=%v)", filename, row, err)
		}
		updated, err := app.ConfirmMovieReview(filename, 338762, "movie")
		if err != nil || updated == nil || updated.NeedsReview || updated.RecognitionSource != "manual_confirmed" {
			t.Fatalf("ConfirmMovieReview(%s) = (%+v, %v), want NeedsReview=false manual_confirmed", filename, updated, err)
		}
	}

	// Simulate app restart: duplicate audit must not re-flag confirmed records.
	if err := app.auditDuplicateMovieIdentities(ctx); err != nil {
		t.Fatalf("restart auditDuplicateMovieIdentities: %v", err)
	}
	for _, filename := range []string{first.Filename, second.Filename} {
		row, err := db.GetMovieByFilename(ctx, filename)
		if err != nil || row == nil || row.NeedsReview || row.ReviewReason != "" || row.RecognitionSource != "manual_confirmed" {
			t.Fatalf("confirmed %s re-flagged after restart audit: %+v (err=%v)", filename, row, err)
		}
	}
}

func TestConfirmMovieReviewIsIdempotent(t *testing.T) {
	app, db := newConfirmTestApp(t)
	seedReviewMovie(t, db, reviewTestMovie())

	if _, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "movie"); err != nil {
		t.Fatalf("first confirm failed: %v", err)
	}
	again, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "movie")
	if err != nil {
		t.Fatalf("repeat confirm must succeed idempotently: %v", err)
	}
	if again.NeedsReview {
		t.Fatalf("repeat confirm must keep NeedsReview=false")
	}
	stored, _ := db.GetMovieByFilename(context.Background(), "the-change-up.2011.mkv")
	if stored == nil || stored.NeedsReview {
		t.Fatalf("repeat confirm must not re-flag the record")
	}
}

func TestConfirmMovieReviewRejectsInvalidInput(t *testing.T) {
	app, db := newConfirmTestApp(t)
	seedReviewMovie(t, db, reviewTestMovie())

	for name, args := range map[string][3]interface{}{
		"empty filename": {"", 12345, "movie"},
		"zero tmdb id":   {"the-change-up.2011.mkv", 0, "movie"},
		"bad media type": {"the-change-up.2011.mkv", 12345, "auto"},
	} {
		if _, err := app.ConfirmMovieReview(args[0].(string), args[1].(int), args[2].(string)); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
	stored, _ := db.GetMovieByFilename(context.Background(), "the-change-up.2011.mkv")
	if stored == nil || !stored.NeedsReview {
		t.Fatalf("invalid input must not clear the review flag")
	}

	app.db = nil
	if _, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "movie"); err == nil {
		t.Fatalf("expected error without database")
	}
}

func TestConfirmMovieReviewUnresolvedRecord(t *testing.T) {
	app, db := newConfirmTestApp(t)
	seedReviewMovie(t, db, storage.Movie{Filename: "unknown.mkv", TitleUA: "Unresolved: unknown", MediaType: "movie"})

	if _, err := app.ConfirmMovieReview("unknown.mkv", 0, "movie"); err == nil {
		t.Fatalf("tmdb_id=0 must be rejected by validation")
	}
	stored, _ := db.GetMovieByFilename(context.Background(), "unknown.mkv")
	if stored == nil || stored.TmdbID != 0 {
		t.Fatalf("unresolved record must stay untouched, got %+v", stored)
	}
}

func TestConfirmMovieReviewMissingRecord(t *testing.T) {
	app, _ := newConfirmTestApp(t)
	if _, err := app.ConfirmMovieReview("ghost.mkv", 12345, "movie"); err == nil {
		t.Fatalf("expected error for missing record")
	} else if !strings.Contains(err.Error(), "не знайдено") {
		t.Fatalf("expected not-found message, got %v", err)
	}
}

func TestConfirmMovieReviewStaleIdentity(t *testing.T) {
	app, db := newConfirmTestApp(t)
	seedReviewMovie(t, db, reviewTestMovie())

	// UI побачив інший tmdb_id, ніж зараз у БД: підтвердження заборонене.
	if _, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 99999, "movie"); err == nil {
		t.Fatalf("stale tmdb_id must not be confirmed")
	}
	if _, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "tv"); err == nil {
		t.Fatalf("stale media_type must not be confirmed")
	}
	stored, _ := db.GetMovieByFilename(context.Background(), "the-change-up.2011.mkv")
	if stored == nil || !stored.NeedsReview || stored.ReviewReason != "low_verification_score" {
		t.Fatalf("stale confirm must keep review state, got %+v", stored)
	}

	// Якщо identity в БД змінилась після відображення — та ж перевірка.
	changed := reviewTestMovie()
	changed.TmdbID = 777
	if err := db.SaveMovie(context.Background(), changed); err != nil {
		t.Fatalf("change identity: %v", err)
	}
	if _, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "movie"); err == nil {
		t.Fatalf("confirm against outdated identity must fail")
	}
	stored, _ = db.GetMovieByFilename(context.Background(), "the-change-up.2011.mkv")
	if stored == nil || !stored.NeedsReview {
		t.Fatalf("outdated confirm must not clear the flag")
	}
}

func TestConfirmMovieReviewSQLiteError(t *testing.T) {
	app, db := newConfirmTestApp(t)
	seedReviewMovie(t, db, reviewTestMovie())
	db.Close() // наступний запит завершиться помилкою SQLite

	if _, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "movie"); err == nil {
		t.Fatalf("expected SQLite error to propagate")
	}
}

func TestConfirmMovieReviewEmitsMovieUpdated(t *testing.T) {
	app, db := newConfirmTestApp(t)
	app.ctx = context.Background()
	seedReviewMovie(t, db, reviewTestMovie())

	type event struct {
		name string
		data []interface{}
	}
	var events []event
	app.eventEmitter = func(_ context.Context, name string, data ...interface{}) {
		events = append(events, event{name, data})
	}

	if _, err := app.ConfirmMovieReview("the-change-up.2011.mkv", 12345, "movie"); err != nil {
		t.Fatalf("confirm failed: %v", err)
	}
	if len(events) != 1 || events[0].name != "movie-updated" {
		t.Fatalf("expected single movie-updated event, got %+v", events)
	}
	payload, ok := events[0].data[0].(map[string]any)
	if !ok || payload["filename"] != "the-change-up.2011.mkv" || payload["tmdb_id"] != 12345 {
		t.Fatalf("unexpected movie-updated payload: %+v", events[0].data)
	}
}

func TestConfirmMovieReviewEnrichesDisplayFields(t *testing.T) {
	app, db := newConfirmTestApp(t)
	mediaRoot := t.TempDir()
	app.cfg.MediaFolderPath = mediaRoot
	movie := reviewTestMovie()
	movie.Filename = "The.Change-Up.2011/the-change-up.2011.mkv"
	seedReviewMovie(t, db, movie)

	updated, err := app.ConfirmMovieReview(movie.Filename, 12345, "movie")
	if err != nil {
		t.Fatalf("ConfirmMovieReview failed: %v", err)
	}
	if updated.FileLabel != "The.Change-Up.2011" {
		t.Fatalf("expected FileLabel=%q, got %q", "The.Change-Up.2011", updated.FileLabel)
	}
	wantPath := filepath.Join(mediaRoot, "The.Change-Up.2011", "the-change-up.2011.mkv")
	if updated.FilePath != wantPath {
		t.Fatalf("expected FilePath=%q, got %q", wantPath, updated.FilePath)
	}
}

// --- app_manual_fix_test.go ---

func TestManualTitleFixComparison(t *testing.T) {
	const hit = `{"id":157547,"title":"Oculus","original_title":"Oculus","release_date":"2014-01-01","popularity":8}`
	const competitor = `{"id":900001,"title":"Oculus","original_title":"Oculus","release_date":"2014-01-01","popularity":7.5}`
	const details = `{"id":157547,"title":"Окулус","original_title":"Oculus","original_language":"en","release_date":"2014-01-01","runtime":105,"overview":"Український опис фільму.","credits":{"cast":[]}}`
	for _, tt := range []struct {
		name, results, outcome, reason string
		requests                       int
	}{
		{"unique", hit, "confirmed", "", 2},
		{"explicit_id", "", "confirmed", "", 1},
		{"explicit_url", "", "confirmed", "", 1},
		{"ambiguity", competitor + "," + hit, "unchanged", "ambiguous_exact", 1},
		{"miss", "", "unchanged", "not_found", 1},
		{"unresolved_miss", "", "unresolved", "not_found", 1},
		{"year", strings.ReplaceAll(hit, "2014", "2006"), "unchanged", "year_conflict", 1},
		{"technical", "", "error", "tmdb_error", 3},
		{"cancelled", "", "cancelled", "", 1},
		{"timeout", "", "timeout", "", 3},
		{"read_error", "", "error", "storage_error", 0},
		{"write_error", hit, "error", "storage_error", 2},
		{"changed", hit, "changed", "", 2},
		{"deleted", hit, "changed", "", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var aiCalls atomic.Int32
			a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				aiCalls.Add(1)
				http.Error(w, "unexpected inference", http.StatusBadRequest)
			})
			const filename = "Oculus.2013.BDRip.mkv"
			initial := storage.Movie{Filename: filename, TmdbID: 157547, MediaType: "movie",
				TitleUA: "Окулус", Plot: "Збережений український опис.", LocalPosterPath: "posters/oculus.jpg"}
			if tt.name == "unresolved_miss" {
				initial = buildUnresolvedMovie(filename, filename)
			}
			if err := a.db.SaveMovie(t.Context(), initial); err != nil {
				t.Fatal(err)
			}
			before, err := a.db.GetMovieByFilename(t.Context(), filename)
			if err != nil {
				t.Fatal(err)
			}
			want := before
			closed := tt.name == "read_error" || tt.name == "write_error"
			if tt.name == "read_error" {
				a.db.Close()
			}
			var calls []string
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls = append(calls, r.URL.Path)
				if r.URL.Path == "/3/search/movie" {
					switch tt.name {
					case "technical":
						return fixtureResponse("malformed payload fixture-secret")
					case "cancelled":
						a.StopScan()
						return nil, r.Context().Err()
					case "timeout":
						return nil, context.DeadlineExceeded
					}
					return fixtureResponse(`{"results":[` + tt.results + `]}`)
				}
				if r.URL.Path != "/3/movie/157547" {
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					return nil, errors.New("unexpected endpoint")
				}
				switch tt.name {
				case "write_error":
					a.db.Close()
				case "changed":
					newer := *before
					newer.TmdbID, newer.TitleUA, newer.NeedsReview = 75, "Новий запис", true
					if err := a.db.SaveMovie(t.Context(), newer); err != nil {
						t.Fatal(err)
					}
					want, err = a.db.GetMovieByFilename(t.Context(), filename)
					if err != nil {
						t.Fatal(err)
					}
				case "deleted":
					if err := a.db.DeleteMovieByFilename(t.Context(), filename); err != nil {
						t.Fatal(err)
					}
					want = nil
				}
				return fixtureResponse(details)
			}))
			var lifecycle []string
			var finished []any
			a.eventEmitter = func(_ context.Context, name string, data ...any) {
				switch name {
				case "scan-started", "scan-finished":
					lifecycle = append(lifecycle, name)
					if name == "scan-finished" {
						finished = data
					}
				}
			}
			var logs bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(logger) })
			request := FixRequest{Filename: filename, Hint: "Oculus", MediaType: "movie"}
			recognitionSource := "manual_title"
			switch tt.name {
			case "explicit_id":
				request.Hint, recognitionSource = "157547", "manual_id"
			case "explicit_url":
				request.Hint, recognitionSource = "https://www.themoviedb.org/movie/157547", "manual_id"
			}
			result := a.FixIndividual(request)
			wire, _ := json.Marshal(result)
			var dto struct {
				ReasonCode string `json:"reason_code"`
			}
			_ = json.Unmarshal(wire, &dto)
			var after *storage.Movie
			if !closed {
				after, err = a.db.GetMovieByFilename(t.Context(), filename)
				if err != nil {
					t.Fatal(err)
				}
			}
			identity := ""
			review, unchanged := false, reflect.DeepEqual(after, before)
			if after != nil {
				identity, review = after.MediaType+":"+strconv.Itoa(after.TmdbID), after.NeedsReview
			}
			t.Logf("outcome=%s reason=%s identity=%s review=%t unchanged=%t HTTP=%v AI=%d event=%v",
				result.Outcome, dto.ReasonCode, identity, review, unchanged, calls, aiCalls.Load(), finished)
			bridgeReason := tt.reason
			if tt.outcome == "unchanged" || tt.outcome == "unresolved" {
				bridgeReason = ""
				if !strings.Contains(logs.String(), `"outcome":"no_write"`) || strings.Contains(logs.String(), `"level":"ERROR"`) {
					t.Error("expected a neutral correction log")
				}
			}
			if !strings.Contains(logs.String(), `"outcome":"`+tt.outcome+`","reason_code":"`+tt.reason+`"`) {
				t.Errorf("completion log lacks outcome %q and reason %q", tt.outcome, tt.reason)
			}
			if result.Outcome != tt.outcome || dto.ReasonCode != bridgeReason ||
				!reflect.DeepEqual(finished, []any{"Пошук у TMDB", "individual_fix", tt.outcome, bridgeReason}) {
				t.Errorf("result=%+v finished=%v", result, finished)
			}
			if len(calls) != tt.requests || aiCalls.Load() != 0 ||
				!reflect.DeepEqual(lifecycle, []string{"scan-started", "scan-finished"}) || a.isScanning {
				t.Errorf("HTTP=%v AI=%d lifecycle=%v busy=%t", calls, aiCalls.Load(), lifecycle, a.isScanning)
			}
			if strings.Contains(string(wire), "fixture-secret") || strings.Contains(string(wire), "malformed payload") {
				t.Error("technical detail leaked into the DTO")
			}
			if tt.outcome == "confirmed" {
				if after == nil || after.TmdbID != 157547 || after.MediaType != "movie" || after.NeedsReview || after.RecognitionSource != recognitionSource {
					t.Errorf("unexpected committed record: %+v", after)
				}
			} else if !closed && !reflect.DeepEqual(after, want) {
				t.Errorf("unexpected persistence: got %+v, want %+v", after, want)
			}
		})
	}
}

func TestManualFixWeakEpisodeAndGroupedTVDetection(t *testing.T) {
	const tvSearchHit = `{"results":[{"id":777,"name":"Скарпетта","original_name":"Scarpetta","first_air_date":"2026-03-01"}]}`
	const tvDetails = `{"id":777,"name":"Скарпетта","original_name":"Scarpetta","original_language":"en","first_air_date":"2026-03-01","overview":"Детективний серіал про судову експертизу.","genres":[],"credits":{"cast":[]}}`

	t.Run("FixIndividual_single_weak_episode_accepts_with_review", func(t *testing.T) {
		a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unexpected AI call", http.StatusBadRequest)
		})
		root := t.TempDir()
		a.cfg.MediaFolderPath = root
		a.cfg.MediaSources = []string{root}
		a.tmdbClient.SetMediaRoots(root, []string{root})
		showDir := filepath.Join(root, "Скарпетта")
		if err := os.MkdirAll(showDir, 0o755); err != nil {
			t.Fatal(err)
		}
		ep8 := filepath.Join(showDir, "Скарпетта 8.WEB-DLRip.mkv")
		if err := os.WriteFile(ep8, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		id := a.getFileIdentifier(ep8)
		if err := a.db.SaveMovie(t.Context(), buildUnresolvedMovie(id, ep8)); err != nil {
			t.Fatal(err)
		}
		a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/3/search/movie":
				return fixtureResponse(`{"results":[]}`)
			case "/3/search/tv":
				if r.URL.Query().Get("query") == "Скарпетта" {
					return fixtureResponse(tvSearchHit)
				}
				return fixtureResponse(`{"results":[]}`)
			case "/3/tv/777":
				return fixtureResponse(tvDetails)
			default:
				return fixtureResponse(`{"results":[]}`)
			}
		}))
		a.eventEmitter = func(context.Context, string, ...any) {}

		res := a.FixIndividual(FixRequest{Filename: id})
		if res.Outcome != "accepted_with_review" || res.Movie == nil || res.Movie.TmdbID != 777 || res.Movie.MediaType != "tv" || !res.Movie.NeedsReview {
			t.Fatalf("FixIndividual single episode = %+v, want accepted_with_review tv:777", res)
		}
	})

	t.Run("FixIndividual_and_FixSelected_apply_detectGroupedTV_for_adjacent_episodes", func(t *testing.T) {
		for _, mode := range []string{"individual", "selected"} {
			t.Run(mode, func(t *testing.T) {
				a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "unexpected AI call", http.StatusBadRequest)
				})
				root := t.TempDir()
				a.cfg.MediaFolderPath = root
				a.cfg.MediaSources = []string{root}
				a.tmdbClient.SetMediaRoots(root, []string{root})
				showDir := filepath.Join(root, "Скарпетта")
				if err := os.MkdirAll(showDir, 0o755); err != nil {
					t.Fatal(err)
				}
				ep7 := filepath.Join(showDir, "Скарпетта 7.WEB-DLRip.mkv")
				ep8 := filepath.Join(showDir, "Скарпетта 8.WEB-DLRip.mkv")
				if err := os.WriteFile(ep7, []byte("video"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ep8, []byte("video"), 0o644); err != nil {
					t.Fatal(err)
				}
				id := a.getFileIdentifier(ep8)
				if err := a.db.SaveMovie(t.Context(), buildUnresolvedMovie(id, ep8)); err != nil {
					t.Fatal(err)
				}
				var sawMovieSearch atomic.Int32
				a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/3/search/movie":
						sawMovieSearch.Add(1)
						return fixtureResponse(`{"results":[]}`)
					case "/3/search/tv":
						if r.URL.Query().Get("query") == "Скарпетта" {
							return fixtureResponse(tvSearchHit)
						}
						return fixtureResponse(`{"results":[]}`)
					case "/3/tv/777":
						return fixtureResponse(tvDetails)
					default:
						return fixtureResponse(`{"results":[]}`)
					}
				}))
				a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
				a.eventEmitter = func(context.Context, string, ...any) {}

				if mode == "individual" {
					res := a.FixIndividual(FixRequest{Filename: id})
					if res.Outcome != "confirmed" || res.Movie == nil || res.Movie.TmdbID != 777 || res.Movie.MediaType != "tv" || res.Movie.NeedsReview {
						t.Fatalf("FixIndividual grouped = %+v, want confirmed tv:777 without review", res)
					}
				} else {
					a.FixSelected([]FixRequest{{Filename: id}})
					stored, err := a.db.GetMovieByFilename(t.Context(), id)
					if err != nil {
						t.Fatal(err)
					}
					if stored == nil || stored.TmdbID != 777 || stored.MediaType != "tv" || stored.NeedsReview {
						t.Fatalf("FixSelected grouped = %+v, want tv:777 without review", stored)
					}
				}
				if sawMovieSearch.Load() != 0 {
					t.Fatalf("expected grouped TV to skip /3/search/movie, got %d movie searches", sawMovieSearch.Load())
				}
			})
		}
	})
}

func TestManualRoutesResetQuotaLock(t *testing.T) {
	for _, route := range []string{"FixIndividual", "FixSelected", "RepairMetadata"} {
		t.Run(route, func(t *testing.T) {
			var geminiCalls atomic.Int32
			a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
				n := geminiCalls.Add(1)
				if n == 1 {
					// First call trips Gemini quota lock.
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Quota exceeded"}}`))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"[{\"filename\":\"quota.mkv\",\"title\":\"Українська назва\",\"plot\":\"Український опис.\"}]"}]}}]}`))
			})
			a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
			a.eventEmitter = func(context.Context, string, ...any) {}
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/3/movie/55555":
					switch r.URL.Query().Get("language") {
					case "en-US":
						return fixtureResponse(`{"id":55555,"title":"Quota Movie","original_title":"Quota Movie","original_language":"en","release_date":"2024-01-01","overview":"English overview.","credits":{"cast":[]}}`)
					default:
						return fixtureResponse(`{"id":55555,"title":"Quota Movie","original_title":"Quota Movie","original_language":"en","release_date":"2024-01-01","overview":"","credits":{"cast":[]}}`)
					}
				default:
					return fixtureResponse(`{"results":[]}`)
				}
			}))

			// Seed DB record and trigger a real 429 on Gemini so quotaLocked becomes true.
			const filename = "quota.mkv"
			if err := a.db.SaveMovie(t.Context(), storage.Movie{
				Filename: filename, TmdbID: 55555, MediaType: "movie", TitleEN: "Quota Movie", TitleUA: "Quota Movie", Plot: "English overview.",
			}); err != nil {
				t.Fatal(err)
			}
			_, _ = a.aiClient.TranslateBulk(t.Context(), []ai.BulkTranslateItem{{Filename: filename, Title: "Quota Movie", Plot: "English overview."}})
			if geminiCalls.Load() != 1 {
				t.Fatalf("expected 1 priming Gemini call to lock quota, got %d", geminiCalls.Load())
			}

			switch route {
			case "FixIndividual":
				_ = a.FixIndividual(FixRequest{Filename: filename, Hint: "55555"})
			case "FixSelected":
				a.FixSelected([]FixRequest{{Filename: filename, Hint: "55555"}})
			case "RepairMetadata":
				_, _ = a.RepairMetadata(filename)
			}
			if geminiCalls.Load() < 2 {
				t.Fatalf("%s did not reset Gemini quota lock (geminiCalls=%d)", route, geminiCalls.Load())
			}
		})
	}
}

// --- app_updatemovie_test.go ---

type mockTransport struct {
	base   http.RoundTripper
	scheme string
	host   string
}

func (m *mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	newReq := req.Clone(req.Context())
	newReq.URL.Scheme = m.scheme
	newReq.URL.Host = m.host
	return m.base.RoundTrip(newReq)
}

func TestUpdateMovie_BypassesGeminiOnCyrillicTMDB(t *testing.T) {
	ctx := context.Background()

	// 1. Create a mock HTTP server to represent TMDB
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"id": 12345,
			"title": "Зміна долі",
			"original_title": "The Change-Up",
			"release_date": "2011-08-05",
			"overview": "Два друга міняються тілами."
		}`)
	})

	srv := httptest.NewServer(handler)
	defer srv.Close()

	// safe to ignore: httptest.Server always provides a valid URL.
	u, _ := url.Parse(srv.URL)

	// 2. Set up App config, storage, and tmdb client
	tempDB := filepath.Join(t.TempDir(), "movies.db")
	db, err := storage.New(tempDB)
	if err != nil {
		t.Fatalf("failed to init db: %v", err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("failed to init schema: %v", err)
	}

	app := NewApp()
	app.db = db
	app.cfg = &config.Config{
		DBPath:     tempDB,
		TMDBAPIKey: "fake-key",
		PostersDir: t.TempDir(),
	}
	app.tmdbClient = tmdb.NewClient(app.cfg)
	app.tmdbClient.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})

	// 3. Call updateMovie with a TMDB ID hint (no Wails ctx — avoids EventsEmit in tests).
	// Since we mocked TMDB to return a Ukrainian title ("Зміна долі"),
	// it must save the movie and return nil without calling Gemini.
	err = app.updateMovie(ctx, "the-change-up.mkv", "12345")
	if err != nil {
		t.Fatalf("UpdateMovie failed: %v", err)
	}

	m, err := db.GetMovieByFilename(ctx, "the-change-up.mkv")
	if err != nil {
		t.Fatalf("GetMovieByFilename failed: %v", err)
	}
	if m == nil {
		t.Fatalf("movie was not saved")
	}

	if m.TmdbID != 12345 {
		t.Errorf("expected TmdbID 12345, got %d", m.TmdbID)
	}
	if m.TitleUA != "Зміна долі" {
		t.Errorf("expected TitleUA 'Зміна долі', got '%s'", m.TitleUA)
	}
	if m.Plot != "Два друга міняються тілами." {
		t.Errorf("expected Plot 'Два друга міняються тілами.', got '%s'", m.Plot)
	}
}

func TestApplyTMDBToMovieKeepsUkrainianLocalizationForSameIdentity(t *testing.T) {
	movie := storage.Movie{
		TmdbID: 586353, MediaType: "movie",
		TitleUA: "Майстер і Маргарита",
		Plot:    "Москва, 1930-ті роки. Драматурга звинувачують в антирадянщині.",
	}
	info := &tmdb.MovieInfo{
		TMDBID: 586353, MediaType: tmdb.MediaTypeMovie,
		TitleUA: "The Master and Margarita",
		Plot:    "Москва, 1930-е годы. Драматурга обвиняют в антисоветчине.",
	}
	applyTMDBToMovie(&movie, info)
	if movie.TitleUA != "Майстер і Маргарита" || movie.Plot != "Москва, 1930-ті роки. Драматурга звинувачують в антирадянщині." {
		t.Fatalf("Ukrainian localization was replaced: title=%q plot=%q", movie.TitleUA, movie.Plot)
	}
	if needsTranslation(movie.Plot) {
		t.Fatalf("preserved plot should not require translation: %q", movie.Plot)
	}

	info.TMDBID = 586354
	applyTMDBToMovie(&movie, info)
	if movie.TitleUA != info.TitleUA || movie.Plot != info.Plot {
		t.Fatalf("localization from a different movie leaked into replacement: title=%q plot=%q", movie.TitleUA, movie.Plot)
	}
}

func TestUpdateMovieAuthoritativeManualTitleNeverCallsGemini(t *testing.T) {
	ctx := context.Background()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/search/movie"):
			io.WriteString(w, `{"results":[{"id":181886,"title":"Enemy","original_title":"Enemy","release_date":"2014-03-14","popularity":25},{"id":103663,"title":"Enemy","original_title":"Shatru","release_date":"2013-08-23","popularity":2}]}`)
		case strings.HasSuffix(r.URL.Path, "/search/tv"):
			io.WriteString(w, `{"results":[]}`)
		case strings.HasSuffix(r.URL.Path, "/movie/181886"):
			io.WriteString(w, `{"id":181886,"title":"Enemy","original_title":"Enemy","release_date":"2014-03-14"}`)
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	u, _ := url.Parse(server.URL)
	db, err := storage.New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.db = db
	app.cfg = &config.Config{TMDBAPIKey: "fake", PostersDir: t.TempDir()}
	app.tmdbClient = tmdb.NewClient(app.cfg)
	app.tmdbClient.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
	app.aiClient = nil // A successful manual title must not need or call Gemini.
	if err := app.updateMovie(ctx, "Vrag.2013.mkv", "Enemy"); err != nil {
		t.Fatal(err)
	}
	movie, err := db.GetMovieByFilename(ctx, "Vrag.2013.mkv")
	if err != nil || movie == nil || movie.TmdbID != 181886 {
		t.Fatalf("saved movie=%+v err=%v; want TMDB 181886", movie, err)
	}
}

func TestSameMovieIdentityRequiresTypeAndID(t *testing.T) {
	existing := &storage.Movie{TmdbID: 22, MediaType: "movie"}
	if !sameMovieIdentity(existing, storage.Movie{TmdbID: 22, MediaType: "movie"}) {
		t.Fatal("same identity was not recognized")
	}
	if sameMovieIdentity(existing, storage.Movie{TmdbID: 22, MediaType: "tv"}) || sameMovieIdentity(existing, storage.Movie{TmdbID: 23, MediaType: "movie"}) {
		t.Fatal("different identity was treated as the same movie")
	}
}

func TestNeedsStoredLocalizationSkipsMissingPlotWithUkrainianTitle(t *testing.T) {
	if needsStoredLocalization("Майстер і Маргарита", "") {
		t.Fatal("a missing plot alone must not trigger another AI call on every scan")
	}
	if !needsStoredLocalization("", "") {
		t.Fatal("a missing Ukrainian title still needs localization")
	}
	if !needsStoredLocalization("Майстер і Маргарита", "A story about a writer in Moscow.") {
		t.Fatal("an existing English plot still needs translation")
	}
}

func TestIdentityReplacementConflictKeepsStableRecord(t *testing.T) {
	existing := &storage.Movie{Filename: "Bjuro.avi", TmdbID: 62476, Year: "2015", MediaType: "tv"}
	if !identityReplacementConflicts(existing, storage.Movie{TmdbID: 802663, Year: "2020", MediaType: "movie"}) {
		t.Fatal("movie replacement must conflict with recognized TV identity")
	}
	if identityReplacementConflicts(existing, storage.Movie{TmdbID: 62476, Year: "2015", MediaType: "tv"}) {
		t.Fatal("stable identity was reported as a conflict")
	}
}

func TestUpdateMovieSameExplicitTypeClearsReviewWithoutAI(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	filename := "Bjuro legend/Bjuro legend.08.avi"
	if err := db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: filename, TmdbID: 62476, TitleEN: "Le Bureau des légendes", Year: "2015", MediaType: "tv", NeedsReview: true, ReviewReason: "media_type_conflict"}}); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx, app.db = ctx, db
	if err := app.updateMovieWithMediaType(ctx, filename, "", "tv"); err != nil {
		t.Fatal(err)
	}
	movie, err := db.GetMovieByFilename(ctx, filename)
	if err != nil || movie == nil {
		t.Fatalf("movie=%+v err=%v", movie, err)
	}
	if movie.NeedsReview || movie.ReviewReason != "" || movie.TmdbID != 62476 || movie.MediaType != "tv" || movie.RecognitionSource != "manual_id" {
		t.Fatalf("confirmed movie=%+v", movie)
	}
}

func TestExtractIMDBID(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"https://www.imdb.com/title/tt4925252", "tt4925252"},
		{"https://www.imdb.com/title/tt2316411/?ref_=ext_shr_lnk", "tt2316411"},
		{"TT2316411", "tt2316411"},
		{"https://www.imdb.com/title/not-an-id", ""},
		{"Enemy 2013", ""},
	}
	for _, tt := range tests {
		if got := extractIMDBID(tt.input); got != tt.want {
			t.Errorf("extractIMDBID(%q) = %q; want %q", tt.input, got, tt.want)
		}
	}
}

func TestUpdateMovieIMDbHintUsesFindAndBypassesSearch(t *testing.T) {
	ctx := context.Background()
	searchCalled := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/search/"):
			searchCalled = true
			t.Fatalf("IMDb hint must not use text search: %s", r.URL.Path)
		case r.URL.Path == "/3/find/tt2316411":
			if r.URL.Query().Get("external_source") != "imdb_id" {
				t.Fatalf("missing external_source=imdb_id")
			}
			_, _ = io.WriteString(w, `{"movie_results":[{"id":103663}],"tv_results":[]}`)
		case r.URL.Path == "/3/movie/103663":
			_, _ = io.WriteString(w, `{
				"id":103663,
				"title":"Ворог",
				"original_title":"Enemy",
				"release_date":"2014-03-14",
				"overview":"Історія професора.",
				"genres":[{"name":"Thriller"}],
				"credits":{"cast":[]}
			}`)
		default:
			t.Fatalf("unexpected request: %s", r.URL.Path)
		}
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	tempDB := filepath.Join(t.TempDir(), "movies.db")
	db, err := storage.New(tempDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.db = db
	app.cfg = &config.Config{MediaFolderPath: t.TempDir(), TMDBAPIKey: "fake-key", PostersDir: t.TempDir()}
	app.tmdbClient = tmdb.NewClient(app.cfg)
	app.tmdbClient.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})

	filename := "Vrag.2013.mkv"
	if err := app.updateMovie(ctx, filename, "https://www.imdb.com/title/tt2316411/"); err != nil {
		t.Fatal(err)
	}
	movie, err := db.GetMovieByFilename(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	if movie == nil || movie.TmdbID != 103663 || movie.TitleEN != "Enemy" {
		t.Fatalf("unexpected saved movie: %+v", movie)
	}
	if searchCalled {
		t.Fatal("text search was called")
	}
}

func TestUpdateMovieUnknownIMDbHintDoesNotFallBack(t *testing.T) {
	ctx := context.Background()
	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		if r.URL.Path != "/3/find/tt9999999" {
			t.Errorf("unexpected fallback request: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"movie_results":[],"tv_results":[]}`)
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)

	tempDB := filepath.Join(t.TempDir(), "movies.db")
	db, err := storage.New(tempDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.db = db
	app.cfg = &config.Config{TMDBAPIKey: "fake-key", PostersDir: t.TempDir()}
	app.tmdbClient = tmdb.NewClient(app.cfg)
	app.tmdbClient.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})

	err = app.updateMovie(ctx, "unknown.mkv", "tt9999999")
	if err == nil {
		t.Fatal("unknown IMDb ID must return an explicit error")
	}
	if requestCount != 1 {
		t.Fatalf("request count = %d; want only one /find request", requestCount)
	}
}

func TestFetchByIMDBSupportsTVResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/find/tt7654321":
			_, _ = io.WriteString(w, `{"movie_results":[],"tv_results":[{"id":76543}]}`)
		case "/3/tv/76543":
			_, _ = io.WriteString(w, `{"id":76543,"name":"Тестовий серіал","original_name":"Test Series","first_air_date":"2020-01-01","overview":"Опис","credits":{"cast":[]}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	cfg := &config.Config{TMDBAPIKey: "fake-key", PostersDir: t.TempDir()}
	client := tmdb.NewClient(cfg)
	client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})

	info, err := client.FetchByIMDB(context.Background(), "TT7654321", "")
	if err != nil {
		t.Fatal(err)
	}
	if info == nil || info.TMDBID != 76543 || info.MediaType != tmdb.MediaTypeTV {
		t.Fatalf("unexpected TV result: %+v", info)
	}
}

func TestUpdateMovie_IMDBHintPreferredTypeSelectsTVWhenBothPresent(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/find/tt1234567":
			_, _ = io.WriteString(w, `{"movie_results":[{"id":101,"title":"Dual Movie"}],"tv_results":[{"id":202,"name":"Dual Series"}]}`)
		case "/3/movie/101":
			_, _ = io.WriteString(w, `{"id":101,"title":"Фільм двійник","original_title":"Dual Movie","release_date":"2020-01-01","overview":"Український опис фільму.","credits":{"cast":[]}}`)
		case "/3/tv/202":
			_, _ = io.WriteString(w, `{"id":202,"name":"Серіал двійник","original_name":"Dual Series","first_air_date":"2021-01-01","overview":"Український опис серіалу.","credits":{"cast":[]}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)

	tempDB := filepath.Join(t.TempDir(), "movies.db")
	db, err := storage.New(tempDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.db = db
	app.cfg = &config.Config{TMDBAPIKey: "fake-key", PostersDir: t.TempDir()}
	app.tmdbClient = tmdb.NewClient(app.cfg)
	app.tmdbClient.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})

	// With mediaType="tv", manual IMDb /find must prefer TvResults[0] over MovieResults[0].
	if err := app.updateMovieWithMediaType(ctx, "dual-tv.mkv", "tt1234567", "tv"); err != nil {
		t.Fatalf("updateMovieWithMediaType(tv) failed: %v", err)
	}
	tvRec, err := db.GetMovieByFilename(ctx, "dual-tv.mkv")
	if err != nil || tvRec == nil || tvRec.TmdbID != 202 || tvRec.MediaType != "tv" {
		t.Fatalf("got TV record %+v err=%v, want tv:202", tvRec, err)
	}

	// Default/empty mediaType preserves backwards-compatible movie-first order.
	if err := app.updateMovieWithMediaType(ctx, "dual-default.mkv", "tt1234567", ""); err != nil {
		t.Fatalf("updateMovieWithMediaType(default) failed: %v", err)
	}
	movieRec, err := db.GetMovieByFilename(ctx, "dual-default.mkv")
	if err != nil || movieRec == nil || movieRec.TmdbID != 101 || movieRec.MediaType != "movie" {
		t.Fatalf("got default record %+v err=%v, want movie:101", movieRec, err)
	}
}

// --- app_review_candidate_test.go ---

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
