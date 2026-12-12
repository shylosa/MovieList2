package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"movielist-app/internal/config"

	_ "modernc.org/sqlite"
)

func TestCleanMissingMoviesKeepsRelativePathKeys(t *testing.T) {
	ctx := context.Background()

	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer db.Close()

	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	if err := db.SaveMoviesBatch(ctx, []Movie{
		{Filename: "Series/episode01.mkv", TmdbID: 101, TitleEN: "Pilot"},
		{Filename: "deleted.mkv", TmdbID: 202, TitleEN: "Deleted"},
	}); err != nil {
		t.Fatalf("SaveMoviesBatch() error = %v", err)
	}

	deleted, err := db.CleanMissingMovies(ctx, []string{"Series/episode01.mkv"})
	if err != nil {
		t.Fatalf("CleanMissingMovies() error = %v", err)
	}
	if deleted != 1 {
		t.Fatalf("CleanMissingMovies() deleted = %d, want 1", deleted)
	}

	kept, err := db.GetMovieByFilename(ctx, "Series/episode01.mkv")
	if err != nil {
		t.Fatalf("GetMovieByFilename(relative) error = %v", err)
	}
	if kept == nil || kept.TmdbID != 101 {
		t.Fatalf("relative-path movie was not preserved: %+v", kept)
	}

	removed, err := db.GetMovieByFilename(ctx, "deleted.mkv")
	if err != nil {
		t.Fatalf("GetMovieByFilename(deleted) error = %v", err)
	}
	if removed != nil {
		t.Fatalf("stale movie was not deleted: %+v", removed)
	}
}

func TestRecognitionFieldsPreserved(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	want := Movie{Filename: "The Bureau/01.mkv", TmdbID: 62476, MediaType: "tv", RecognitionSource: "gemini", RecognitionConfidence: .91, VerificationScore: .88, NeedsReview: true, ReviewReason: "ambiguous_exact", VoteAverage: 8.2, VoteCount: 450}
	if err := db.SaveMovie(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetMovieByFilename(ctx, want.Filename)
	if err != nil || got == nil {
		t.Fatalf("lookup: %+v, %v", got, err)
	}
	if got.RecognitionSource != want.RecognitionSource || !got.NeedsReview || got.ReviewReason != want.ReviewReason || got.VoteAverage != want.VoteAverage || got.VoteCount != want.VoteCount {
		t.Fatalf("recognition fields lost: %+v", got)
	}
}

func TestInitSchemaUpgradesRound24Database(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE movies (filename TEXT PRIMARY KEY, tmdb_id INTEGER, title_ua TEXT, title_en TEXT, year TEXT, genres TEXT, cast TEXT, plot TEXT, poster_url TEXT, local_poster_path TEXT, media_type TEXT); CREATE TABLE ai_resolutions (original_filename TEXT PRIMARY KEY, resolved_title TEXT, year INTEGER, media_type TEXT, confidence REAL); INSERT INTO movies VALUES('old.mkv',7,'','Old','','','','','','','movie'); INSERT INTO ai_resolutions VALUES('old.mkv','Old',2003,'movie',0.9);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	m, err := db.GetMovieByFilename(ctx, "old.mkv")
	if err != nil || m == nil || m.TmdbID != 7 || m.TitleEN != "Old" {
		t.Fatalf("old movie lost: %+v %v", m, err)
	}
	// Історична таблиця ai_resolutions має зберігатися як є: рядок не втрачено,
	// lazy ALTER додав колонки, але робоча логіка таблицю більше не використовує.
	var cacheRows, pipelineVersion int
	if err := db.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MAX(pipeline_version), 0) FROM ai_resolutions").Scan(&cacheRows, &pipelineVersion); err != nil {
		t.Fatalf("historical ai_resolutions not readable after migration: %v", err)
	}
	if cacheRows != 1 || pipelineVersion != 0 {
		t.Fatalf("historical ai_resolutions changed: rows=%d pipeline_version=%d", cacheRows, pipelineVersion)
	}
}

func TestSaveMoviesBatchUnresolvedDoesNotDowngradeRecognized(t *testing.T) {
	ctx := context.Background()

	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer db.Close()

	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	if err := db.SaveMoviesBatch(ctx, []Movie{
		{Filename: "Series/episode01.mkv", TmdbID: 101, MediaType: "movie", TitleUA: "Pilot UA", TitleEN: "Pilot"},
	}); err != nil {
		t.Fatalf("initial SaveMoviesBatch() error = %v", err)
	}

	if err := db.SaveMoviesBatch(ctx, []Movie{
		{Filename: "Series/episode01.mkv", TmdbID: 0, MediaType: "tv", TitleUA: "Series/episode01.mkv", TitleEN: "Unresolved: Series/episode01.mkv"},
	}); err != nil {
		t.Fatalf("unresolved SaveMoviesBatch() error = %v", err)
	}

	kept, err := db.GetMovieByFilename(ctx, "Series/episode01.mkv")
	if err != nil {
		t.Fatalf("GetMovieByFilename() error = %v", err)
	}
	if kept == nil {
		t.Fatal("movie missing after unresolved upsert")
	}
	if kept.TmdbID != 101 {
		t.Fatalf("TmdbID = %d, want 101", kept.TmdbID)
	}
	if kept.MediaType != "movie" {
		t.Fatalf("MediaType = %q, want movie", kept.MediaType)
	}
	if kept.TitleUA != "Pilot UA" {
		t.Fatalf("TitleUA = %q, want %q", kept.TitleUA, "Pilot UA")
	}
	if kept.TitleEN != "Pilot" {
		t.Fatalf("TitleEN = %q, want %q", kept.TitleEN, "Pilot")
	}
}

func TestSaveMoviesBatchIdentityReplacementClearsOldMetadata(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	filename := "Collision.mkv"
	old := Movie{Filename: filename, TmdbID: 1, MediaType: "movie", TitleUA: "Стара назва", TitleEN: "Old", Year: "2020", Plot: "Old plot", Genres: "Old genres", Cast: "Old cast", PosterURL: "old.jpg", LocalPosterPath: "old-local.jpg", VoteAverage: 8.5, VoteCount: 100}
	if err := db.SaveMoviesBatch(ctx, []Movie{old}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: filename, TmdbID: 2, MediaType: "tv", TitleEN: "New"}}); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetMovieByFilename(ctx, filename)
	if err != nil || got == nil {
		t.Fatalf("replacement lookup: movie=%+v err=%v", got, err)
	}
	if got.TmdbID != 2 || got.MediaType != "tv" || got.TitleEN != "New" {
		t.Fatalf("replacement identity not saved: %+v", got)
	}
	if got.TitleUA != "" || got.Year != "" || got.Plot != "" || got.Genres != "" || got.Cast != "" || got.PosterURL != "" || got.LocalPosterPath != "" || got.VoteAverage != 0 || got.VoteCount != 0 {
		t.Fatalf("old identity metadata leaked into replacement: %+v", got)
	}

	got.Plot = "Fresh plot"
	if err := db.SaveMoviesBatch(ctx, []Movie{*got}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: filename, TmdbID: 2, MediaType: "tv", TitleEN: "New"}}); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetMovieByFilename(ctx, filename)
	if err != nil || got == nil || got.Plot != "Fresh plot" {
		t.Fatalf("same identity should merge missing metadata: movie=%+v err=%v", got, err)
	}
}

func TestSaveMoviesBatchTypeChangeWithSameTMDBID(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: "SameID.mkv", TmdbID: 42, MediaType: "movie", TitleEN: "Old", Plot: "Old plot"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: "SameID.mkv", TmdbID: 42, MediaType: "tv", TitleEN: "New"}}); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetMovieByFilename(ctx, "SameID.mkv")
	if err != nil || got == nil || got.MediaType != "tv" || got.TitleEN != "New" || got.Plot != "" {
		t.Fatalf("type replacement kept stale metadata: movie=%+v err=%v", got, err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: "SameID.mkv", TmdbID: 43, TitleEN: "Unknown type"}}); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetMovieByFilename(ctx, "SameID.mkv")
	if err != nil || got == nil || got.TmdbID != 43 || got.MediaType != "" {
		t.Fatalf("new ID inherited stale media type: movie=%+v err=%v", got, err)
	}
}

func TestForEachRecognizedLocalization(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{
		{Filename: "recognized.mkv", TmdbID: 42, TitleUA: "Українська назва", Plot: "Опис українською", Cast: "Large unrelated cast"},
		{Filename: "unresolved.mkv", TitleUA: "Unresolved"},
	}); err != nil {
		t.Fatal(err)
	}
	var visited []string
	err = db.ForEachRecognizedLocalization(ctx, func(filename, titleUA, plot string) error {
		visited = append(visited, filename)
		if titleUA != "Українська назва" || plot != "Опис українською" {
			t.Fatalf("unexpected localization fields: %q %q", titleUA, plot)
		}
		return nil
	})
	if err != nil || len(visited) != 1 || visited[0] != "recognized.mkv" {
		t.Fatalf("visited=%v err=%v", visited, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.ForEachRecognizedLocalization(cancelled, func(string, string, string) error { t.Fatal("called after cancellation"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
}

func TestPatchMovie_MergesNonEmptyFields(t *testing.T) {
	ctx := context.Background()

	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer db.Close()

	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	// Insert base record.
	base := Movie{
		Filename: "films/Dune.mkv",
		TmdbID:   1234,
		TitleEN:  "Dune",
		TitleUA:  "Дюна",
		Year:     "2021",
		Plot:     "Original plot.",
	}
	if err := db.SaveMovie(ctx, base); err != nil {
		t.Fatalf("SaveMovie() error = %v", err)
	}

	// Patch: only TitleUA and Plot are non-empty — they must overwrite.
	// TmdbID=0 and TitleEN="" — they must be preserved from base.
	patch := Movie{
		Filename: "films/Dune.mkv",
		TitleUA:  "Дюна: Частина перша",
		Plot:     "Updated plot.",
	}
	if err := db.PatchMovie(ctx, patch); err != nil {
		t.Fatalf("PatchMovie() error = %v", err)
	}

	got, err := db.GetMovieByFilename(ctx, "films/Dune.mkv")
	if err != nil {
		t.Fatalf("GetMovieByFilename() error = %v", err)
	}
	if got == nil {
		t.Fatal("record missing after PatchMovie")
	}

	// Non-empty patch fields must overwrite.
	if got.TitleUA != "Дюна: Частина перша" {
		t.Errorf("TitleUA = %q, want %q", got.TitleUA, "Дюна: Частина перша")
	}
	if got.Plot != "Updated plot." {
		t.Errorf("Plot = %q, want %q", got.Plot, "Updated plot.")
	}

	// Empty patch fields must preserve base values.
	if got.TmdbID != 1234 {
		t.Errorf("TmdbID = %d, want 1234", got.TmdbID)
	}
	if got.TitleEN != "Dune" {
		t.Errorf("TitleEN = %q, want %q", got.TitleEN, "Dune")
	}
	if got.Year != "2021" {
		t.Errorf("Year = %q, want %q", got.Year, "2021")
	}
}

func TestPatchMovie_InsertsWhenMissing(t *testing.T) {
	ctx := context.Background()

	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer db.Close()

	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	// PatchMovie on a non-existent filename must insert.
	patch := Movie{
		Filename: "films/NewMovie.mkv",
		TmdbID:   9999,
		TitleEN:  "New Movie",
		TitleUA:  "Новий фільм",
	}
	if err := db.PatchMovie(ctx, patch); err != nil {
		t.Fatalf("PatchMovie() on missing record error = %v", err)
	}

	got, err := db.GetMovieByFilename(ctx, "films/NewMovie.mkv")
	if err != nil {
		t.Fatalf("GetMovieByFilename() error = %v", err)
	}
	if got == nil {
		t.Fatal("record not inserted by PatchMovie")
	}
	if got.TmdbID != 9999 {
		t.Errorf("TmdbID = %d, want 9999", got.TmdbID)
	}
	if got.TitleUA != "Новий фільм" {
		t.Errorf("TitleUA = %q, want %q", got.TitleUA, "Новий фільм")
	}
}

func TestSetAndGetState(t *testing.T) {
	ctx := context.Background()

	db, err := New(filepath.Join(t.TempDir(), "movies.db"))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer db.Close()

	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema() error = %v", err)
	}

	if err := db.SetState(ctx, "last_scan_at", "2026-07-04 12:00"); err != nil {
		t.Fatalf("SetState failed: %v", err)
	}
	got := db.GetState(ctx, "last_scan_at")
	if got != "2026-07-04 12:00" {
		t.Errorf("GetState = %q; want %q", got, "2026-07-04 12:00")
	}

	if err := db.SetState(ctx, "last_scan_at", "2026-07-04 15:30"); err != nil {
		t.Fatalf("SetState upsert failed: %v", err)
	}
	got = db.GetState(ctx, "last_scan_at")
	if got != "2026-07-04 15:30" {
		t.Errorf("GetState after upsert = %q; want %q", got, "2026-07-04 15:30")
	}

	got = db.GetState(ctx, "nonexistent_key")
	if got != "" {
		t.Errorf("GetState(nonexistent) = %q; want empty string", got)
	}
}

func TestCleanOrphanPostersReportsCheckedAndPreservesDatabasePaths(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := New(filepath.Join(dir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	posters := filepath.Join(dir, "posters")
	if err := os.Mkdir(posters, 0o755); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(posters, "valid.jpg")
	orphan := filepath.Join(posters, "orphan.jpg")
	if err := os.WriteFile(valid, []byte("valid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan, []byte("orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: "Valid.mkv", TmdbID: 1, LocalPosterPath: valid}}); err != nil {
		t.Fatal(err)
	}
	checked, deleted, err := db.CleanOrphanPosters(ctx, &config.Config{BaseDir: dir, PostersDir: posters})
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 || deleted != 1 {
		t.Fatalf("checked=%d deleted=%d", checked, deleted)
	}
	if _, err := os.Stat(valid); err != nil {
		t.Fatalf("valid poster removed: %v", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan still exists: %v", err)
	}
}

func TestCleanOrphanPostersHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	db, err := New(filepath.Join(dir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	posters := filepath.Join(dir, "posters")
	if err := os.Mkdir(posters, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(posters, "orphan.jpg")
	if err := os.WriteFile(orphan, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	checked, deleted, err := db.CleanOrphanPosters(ctx, &config.Config{BaseDir: dir, PostersDir: posters})
	if !errors.Is(err, context.Canceled) || checked != 0 || deleted != 0 {
		t.Fatalf("checked=%d deleted=%d err=%v", checked, deleted, err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("cancelled cleanup removed poster: %v", err)
	}
}

func TestNewDSNEnablesSynchronousNormalAndForeignKeys(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cases := []struct {
		name string
		dsn  string
	}{
		{name: "plain_path", dsn: filepath.Join(dir, "plain.db")},
		{name: "file_uri", dsn: "file:" + filepath.ToSlash(filepath.Join(dir, "uri.db"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := New(tc.dsn)
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			defer db.Close()

			var syncMode int
			if err := db.db.QueryRowContext(ctx, "PRAGMA synchronous;").Scan(&syncMode); err != nil {
				t.Fatalf("PRAGMA synchronous error = %v", err)
			}
			if syncMode != 1 {
				t.Fatalf("PRAGMA synchronous = %d, want 1 (NORMAL)", syncMode)
			}

			var foreignKeys int
			if err := db.db.QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&foreignKeys); err != nil {
				t.Fatalf("PRAGMA foreign_keys error = %v", err)
			}
			if foreignKeys != 1 {
				t.Fatalf("PRAGMA foreign_keys = %d, want 1 (ON)", foreignKeys)
			}
		})
	}
}

func TestLegacyNullColumnsReadStatsAndIdentityTransition(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "legacy_nulls.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	_, err = db.db.ExecContext(ctx, `
		INSERT INTO movies (filename, tmdb_id, title_ua, title_en, year, genres, "cast", plot, poster_url, local_poster_path, media_type)
		VALUES ('legacy-null.mkv', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL)
	`)
	if err != nil {
		t.Fatalf("insert legacy null row: %v", err)
	}

	all, err := db.GetAllMovies(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("GetAllMovies() len=%d err=%v", len(all), err)
	}
	if all[0].Filename != "legacy-null.mkv" || all[0].TmdbID != 0 || all[0].TitleUA != "" || all[0].Plot != "" {
		t.Fatalf("unexpected legacy row from GetAllMovies: %+v", all[0])
	}

	single, err := db.GetMovieByFilename(ctx, "legacy-null.mkv")
	if err != nil || single == nil || single.TmdbID != 0 || single.TitleEN != "" {
		t.Fatalf("GetMovieByFilename() movie=%+v err=%v", single, err)
	}

	byName, err := db.GetMoviesByFilenames(ctx, []string{"legacy-null.mkv", "legacy-null.mkv"})
	if err != nil || len(byName) != 1 || byName["legacy-null.mkv"].TmdbID != 0 {
		t.Fatalf("GetMoviesByFilenames() map=%+v err=%v", byName, err)
	}

	total, unrec, suspicious, err := db.GetStatsCounts(ctx)
	if err != nil {
		t.Fatalf("GetStatsCounts() error = %v", err)
	}
	if total != 1 || unrec != 1 || suspicious != 0 {
		t.Fatalf("GetStatsCounts() = (%d, %d, %d), want (1, 1, 0)", total, unrec, suspicious)
	}

	// Transitioning from NULL tmdb_id to a valid identity must replace stale fields.
	_, err = db.db.ExecContext(ctx, `UPDATE movies SET plot = 'stale placeholder plot' WHERE filename = 'legacy-null.mkv'`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMovie(ctx, Movie{Filename: "legacy-null.mkv", TmdbID: 77, MediaType: "movie", TitleEN: "Resolved"}); err != nil {
		t.Fatalf("SaveMovie() error = %v", err)
	}
	resolved, err := db.GetMovieByFilename(ctx, "legacy-null.mkv")
	if err != nil || resolved == nil {
		t.Fatalf("GetMovieByFilename(resolved) = %+v, %v", resolved, err)
	}
	if resolved.TmdbID != 77 || resolved.MediaType != "movie" || resolved.TitleEN != "Resolved" || resolved.Plot != "" {
		t.Fatalf("NULL->recognized transition leaked placeholder metadata: %+v", resolved)
	}
	total, unrec, suspicious, err = db.GetStatsCounts(ctx)
	if err != nil || total != 1 || unrec != 0 || suspicious != 0 {
		t.Fatalf("GetStatsCounts() after resolve = (%d, %d, %d, %v), want (1, 0, 0, nil)", total, unrec, suspicious, err)
	}
}

func TestSaveMoviesBatchUnresolvedWithMetadataDoesNotOverwriteRecognized(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	want := Movie{
		Filename:              "Confirmed.mkv",
		TmdbID:                505,
		MediaType:             "movie",
		TitleUA:               "Підтверджений фільм",
		TitleEN:               "Confirmed Movie",
		Year:                  "2023",
		Genres:                "Драма",
		Cast:                  "Actor One",
		Plot:                  "Оригінальний український опис",
		PosterURL:             "https://image.tmdb.org/good.jpg",
		LocalPosterPath:       "posters/good.jpg",
		RecognitionSource:     "tmdb",
		RecognitionConfidence: 0.95,
		VerificationScore:     0.91,
		NeedsReview:           false,
		ReviewReason:          "",
		VoteAverage:           7.8,
		VoteCount:             420,
	}
	if err := db.SaveMovie(ctx, want); err != nil {
		t.Fatal(err)
	}

	intruder := Movie{
		Filename:              "Confirmed.mkv",
		TmdbID:                0,
		MediaType:             "tv",
		TitleUA:               "Unresolved UA",
		TitleEN:               "Unresolved EN",
		Year:                  "1999",
		Genres:                "Bad Genre",
		Cast:                  "Bad Cast",
		Plot:                  "Bad Plot",
		PosterURL:             "https://image.tmdb.org/bad.jpg",
		LocalPosterPath:       "posters/bad.jpg",
		RecognitionSource:     "unresolved",
		RecognitionConfidence: 0.1,
		VerificationScore:     0.1,
		NeedsReview:           true,
		ReviewReason:          "unresolved",
		VoteAverage:           9.9,
		VoteCount:             9999,
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{intruder}); err != nil {
		t.Fatalf("SaveMoviesBatch() error = %v", err)
	}

	got, err := db.GetMovieByFilename(ctx, "Confirmed.mkv")
	if err != nil || got == nil {
		t.Fatalf("GetMovieByFilename() = %+v, %v", got, err)
	}
	got.ID = 0
	if *got != want {
		t.Fatalf("unresolved upsert modified recognized movie:\n got %+v\nwant %+v", *got, want)
	}
}

func TestPatchMovieIdentityChangeIsolatesMetadataAndBlocksUnresolved(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "patch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	base := Movie{
		Filename:        "Switch.mkv",
		TmdbID:          42,
		MediaType:       "movie",
		TitleUA:         "Старий фільм",
		TitleEN:         "Old Movie",
		Year:            "2020",
		Genres:          "Драма",
		Cast:            "Old Actor",
		Plot:            "Old plot",
		PosterURL:       "https://image.tmdb.org/old.jpg",
		LocalPosterPath: "posters/old.jpg",
		VoteAverage:     8.2,
		VoteCount:       300,
	}
	if err := db.SaveMovie(ctx, base); err != nil {
		t.Fatal(err)
	}

	// Unresolved placeholder must be rejected over an existing recognized row.
	err = db.PatchMovie(ctx, Movie{
		Filename:     "Switch.mkv",
		TmdbID:       0,
		TitleUA:      "Switch.mkv",
		TitleEN:      "Unresolved: Switch.mkv",
		NeedsReview:  true,
		ReviewReason: "unresolved",
	})
	if err == nil {
		t.Fatal("PatchMovie() allowed unresolved overwrite over recognized movie")
	}
	stillBase, err := db.GetMovieByFilename(ctx, "Switch.mkv")
	if err != nil || stillBase == nil || stillBase.TmdbID != 42 || stillBase.TitleUA != "Старий фільм" || stillBase.NeedsReview {
		t.Fatalf("rejected unresolved PatchMovie modified row: %+v, %v", stillBase, err)
	}

	// Changing typed identity movie -> tv with same TMDB ID must not leak old metadata.
	if err := db.PatchMovie(ctx, Movie{
		Filename:  "Switch.mkv",
		TmdbID:    42,
		MediaType: "tv",
		TitleEN:   "New Series",
	}); err != nil {
		t.Fatalf("PatchMovie(movie->tv) error = %v", err)
	}
	got, err := db.GetMovieByFilename(ctx, "Switch.mkv")
	if err != nil || got == nil {
		t.Fatalf("GetMovieByFilename() = %+v, %v", got, err)
	}
	if got.TmdbID != 42 || got.MediaType != "tv" || got.TitleEN != "New Series" {
		t.Fatalf("PatchMovie(movie->tv) identity not updated: %+v", got)
	}
	if got.TitleUA != "" || got.Year != "" || got.Genres != "" || got.Cast != "" ||
		got.Plot != "" || got.PosterURL != "" || got.LocalPosterPath != "" ||
		got.VoteAverage != 0 || got.VoteCount != 0 {
		t.Fatalf("PatchMovie(movie->tv) leaked stale metadata: %+v", got)
	}
}

func TestSaveMoviesBatchRejectsEmptyFilename(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "empty_key.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	err = db.SaveMoviesBatch(ctx, []Movie{
		{Filename: "Valid.mkv", TmdbID: 10},
		{Filename: "", TmdbID: 20},
	})
	if err == nil {
		t.Fatal("SaveMoviesBatch() accepted empty filename")
	}
	all, err := db.GetAllMovies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 0 {
		t.Fatalf("failed batch was not rolled back: got %d rows", len(all))
	}
}

func TestCleanOrphanPostersWindowsCaseInsensitiveAndReadDirError(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := New(filepath.Join(dir, "posters.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	// Non-existent PostersDir returns 0, 0, nil.
	checked, deleted, err := db.CleanOrphanPosters(ctx, &config.Config{
		BaseDir:    dir,
		PostersDir: filepath.Join(dir, "does-not-exist"),
	})
	if err != nil || checked != 0 || deleted != 0 {
		t.Fatalf("missing posters dir: checked=%d deleted=%d err=%v", checked, deleted, err)
	}

	// Non-ErrNotExist ReadDir error (regular file used as PostersDir) must propagate.
	notADir := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(notADir, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CleanOrphanPosters(ctx, &config.Config{BaseDir: dir, PostersDir: notADir}); err == nil {
		t.Fatal("CleanOrphanPosters() masked non-ErrNotExist os.ReadDir error")
	}

	posters := filepath.Join(dir, "posters")
	if err := os.Mkdir(posters, 0o755); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(posters, "active.jpg")
	nestedLegacy := filepath.Join(posters, "Series_ep01_mkv.jpg")
	orphan := filepath.Join(posters, "orphan.jpg")
	for _, p := range []string{active, nestedLegacy, orphan} {
		if err := os.WriteFile(p, []byte("img"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	storedPosterPath := active
	if runtime.GOOS == "windows" {
		// Flip drive letter and filename casing to exercise Windows case-insensitive protection.
		vol := filepath.VolumeName(active)
		rest := strings.TrimPrefix(active, vol)
		if vol != "" {
			if vol == strings.ToUpper(vol) {
				vol = strings.ToLower(vol)
			} else {
				vol = strings.ToUpper(vol)
			}
		}
		storedPosterPath = vol + strings.Replace(rest, "active.jpg", "ACTIVE.JPG", 1)
	}

	if err := db.SaveMoviesBatch(ctx, []Movie{
		{Filename: "Active.mkv", TmdbID: 1, LocalPosterPath: storedPosterPath},
		{Filename: "Series/ep01.mkv", TmdbID: 2},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{BaseDir: dir, PostersDir: posters}
	checked, deleted, err = db.CleanOrphanPosters(ctx, cfg)
	if err != nil {
		t.Fatalf("CleanOrphanPosters() error = %v", err)
	}
	if checked != 3 || deleted != 1 {
		t.Fatalf("checked=%d deleted=%d, want 3 and 1", checked, deleted)
	}
	for _, keep := range []string{active, nestedLegacy} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("protected poster %q was deleted: %v", keep, err)
		}
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan poster still exists: %v", err)
	}

	// DeleteMovieWithPoster must also compare poster paths case-insensitively on Windows.
	if runtime.GOOS == "windows" {
		if err := db.SaveMoviesBatch(ctx, []Movie{
			{Filename: "SharedTwo.mkv", TmdbID: 3, LocalPosterPath: active},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.DeleteMovieWithPoster(ctx, cfg, "Active.mkv"); err != nil {
			t.Fatalf("DeleteMovieWithPoster() error = %v", err)
		}
		if _, err := os.Stat(active); err != nil {
			t.Fatalf("DeleteMovieWithPoster() removed poster still referenced with different case: %v", err)
		}
	}
}
