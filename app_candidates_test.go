package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
)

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
