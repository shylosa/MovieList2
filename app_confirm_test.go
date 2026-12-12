package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
)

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
	stored.ID = 0 // rowid не є частиною review-контракту
	if *stored != want {
		t.Fatalf("stored record changed beyond review state:\n got %+v\nwant %+v", *stored, want)
	}
	if stored.TmdbID != 12345 || stored.MediaType != "movie" || stored.TitleUA != "Зміна долі" ||
		stored.Plot != "Два друга міняються тілами." || stored.PosterURL == "" || stored.VoteCount != 1200 {
		t.Fatalf("metadata must stay untouched, got %+v", *stored)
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
