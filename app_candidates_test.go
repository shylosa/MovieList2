package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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
		Filename: "Genialnyj.plan.2026.mkv", Title: "Геніальний план", MediaType: "movie",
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
	queries := candidateSearchQueries("Le Bureau des légendes", "Bjuro legend.08.avi", current)
	want := []candidateQuery{{"manual", "Le Bureau des légendes"}, {"stored_title", "The Bureau"}, {"stored_title", "Бюро легенд"}, {"filename", "Bjuro legend"}}
	if len(queries) != len(want) {
		t.Fatalf("queries=%+v", queries)
	}
	for i := range want {
		if queries[i] != want[i] {
			t.Fatalf("queries[%d]=%+v want %+v", i, queries[i], want[i])
		}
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
