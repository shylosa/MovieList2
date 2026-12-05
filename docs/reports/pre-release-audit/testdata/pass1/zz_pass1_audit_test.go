package storage

// PASS 1 pre-release audit fixture (read-only audit artefact, not production
// code). It is injected into package storage via `go test -overlay=...` and
// never exists on the production path. Reference DDL is extracted verbatim
// from the release commits:
//   3.0.5: git show cac0da9b248a52c8fca2140344072218cfbcd444:internal/storage/storage.go
//   2.0:   git show 83669d5c3e6cf99512da435820b1e9ad5f6b755e:internal/storage/storage.go
// (see storage_3.0.5_reference.go.txt / storage_2.0_reference.go.txt beside this file)

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// Exact CREATE TABLE block of release 3.0.5 InitSchema (baseline cac0da9...).
const ddl305 = `
	CREATE TABLE IF NOT EXISTS movies (
		filename TEXT PRIMARY KEY,
		tmdb_id INTEGER, -- added column
		title_ua TEXT,
		title_en TEXT,
		year TEXT,
		genres TEXT,
		cast TEXT,
		plot TEXT,
		poster_url TEXT,
		local_poster_path TEXT,
		media_type TEXT
		, recognition_source TEXT NOT NULL DEFAULT ''
		, recognition_confidence REAL NOT NULL DEFAULT 0
		, verification_score REAL NOT NULL DEFAULT 0
		, needs_review INTEGER NOT NULL DEFAULT 0
		, review_reason TEXT NOT NULL DEFAULT ''
		, vote_average REAL NOT NULL DEFAULT 0
		, vote_count INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_tmdb_id ON movies(tmdb_id);
	CREATE INDEX IF NOT EXISTS idx_title_en ON movies(title_en);
	CREATE TABLE IF NOT EXISTS ai_resolutions (
		original_filename TEXT PRIMARY KEY,
		resolved_title TEXT,
		year INTEGER,
		media_type TEXT,
		confidence REAL,
		pipeline_version INTEGER NOT NULL DEFAULT 0,
		provider TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE IF NOT EXISTS app_state (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL DEFAULT ''
	)
`

// Exact lazy-migration list of release 3.0.5 InitSchema (baseline cac0da9...).
var alter305 = []string{
	`ALTER TABLE movies ADD COLUMN tmdb_id INTEGER;`,
	`ALTER TABLE movies ADD COLUMN media_type TEXT;`,
	`ALTER TABLE movies ADD COLUMN recognition_source TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE movies ADD COLUMN recognition_confidence REAL NOT NULL DEFAULT 0;`,
	`ALTER TABLE movies ADD COLUMN verification_score REAL NOT NULL DEFAULT 0;`,
	`ALTER TABLE movies ADD COLUMN needs_review INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE movies ADD COLUMN review_reason TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE movies ADD COLUMN vote_average REAL NOT NULL DEFAULT 0;`,
	`ALTER TABLE movies ADD COLUMN vote_count INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE movies ADD COLUMN localization_fingerprint TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE movies ADD COLUMN review_candidate TEXT DEFAULT NULL;`,
	`ALTER TABLE ai_resolutions ADD COLUMN pipeline_version INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE ai_resolutions ADD COLUMN provider TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE ai_resolutions ADD COLUMN model TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE ai_resolutions ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';`,
}

// Exact merge-upsert of release 3.0.5 (baseline cac0da9...), used to prove a
// downgrade to 3.0.5 can still read and write a database migrated by HEAD.
const upsert305Template = `
	INSERT INTO movies
		(filename, tmdb_id, title_ua, title_en, year, genres, "cast", plot, poster_url, local_poster_path, media_type,
		 recognition_source, recognition_confidence, verification_score, needs_review, review_reason, vote_average, vote_count)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(filename) DO UPDATE SET
		tmdb_id = CASE WHEN excluded.tmdb_id != 0 THEN excluded.tmdb_id ELSE movies.tmdb_id END,
		title_ua = CASE
			WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.title_ua
			WHEN {{identity_change}} THEN excluded.title_ua
			ELSE COALESCE(NULLIF(excluded.title_ua, ''), movies.title_ua)
		END,
		title_en = CASE
			WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.title_en
			WHEN {{identity_change}} THEN excluded.title_en
			ELSE COALESCE(NULLIF(excluded.title_en, ''), movies.title_en)
		END,
		year = CASE
			WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.year
			WHEN {{identity_change}} THEN excluded.year
			ELSE COALESCE(NULLIF(excluded.year, ''), movies.year)
		END,
		genres = CASE WHEN {{identity_change}} THEN excluded.genres ELSE COALESCE(NULLIF(excluded.genres, ''), movies.genres) END,
		"cast" = CASE WHEN {{identity_change}} THEN excluded."cast" ELSE COALESCE(NULLIF(excluded."cast", ''), movies."cast") END,
		plot = CASE WHEN {{identity_change}} THEN excluded.plot ELSE COALESCE(NULLIF(excluded.plot, ''), movies.plot) END,
		poster_url = CASE WHEN {{identity_change}} THEN excluded.poster_url ELSE COALESCE(NULLIF(excluded.poster_url, ''), movies.poster_url) END,
		local_poster_path = CASE WHEN {{identity_change}} THEN excluded.local_poster_path ELSE COALESCE(NULLIF(excluded.local_poster_path, ''), movies.local_poster_path) END,
		media_type = CASE
			WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.media_type
			WHEN excluded.tmdb_id > 0 AND excluded.tmdb_id != movies.tmdb_id THEN excluded.media_type
			ELSE COALESCE(NULLIF(excluded.media_type, ''), movies.media_type)
		END,
		recognition_source = CASE
			WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.recognition_source
			WHEN {{identity_change}} THEN excluded.recognition_source
			ELSE COALESCE(NULLIF(excluded.recognition_source, ''), movies.recognition_source)
		END,
		recognition_confidence = CASE WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.recognition_confidence ELSE excluded.recognition_confidence END,
		verification_score = CASE WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.verification_score ELSE excluded.verification_score END,
		needs_review = CASE WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.needs_review ELSE excluded.needs_review END,
		review_reason = CASE WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.review_reason ELSE excluded.review_reason END,
		vote_average = CASE WHEN {{identity_change}} THEN excluded.vote_average WHEN excluded.vote_average > 0 THEN excluded.vote_average ELSE movies.vote_average END,
		vote_count = CASE WHEN {{identity_change}} THEN excluded.vote_count WHEN excluded.vote_count > 0 THEN excluded.vote_count ELSE movies.vote_count END,
		review_candidate = CASE WHEN excluded.tmdb_id > 0 OR movies.tmdb_id > 0 THEN NULL ELSE movies.review_candidate END
`

const identityChangeSQL305 = `excluded.tmdb_id > 0 AND (excluded.tmdb_id != movies.tmdb_id OR (movies.media_type != '' AND excluded.media_type != '' AND excluded.media_type != movies.media_type))`

func upsert305() string {
	return strings.ReplaceAll(upsert305Template, "{{identity_change}}", identityChangeSQL305)
}

// Exact GetAllMovies SELECT of release 3.0.5 (baseline cac0da9...).
const select305 = `SELECT rowid, filename, COALESCE(tmdb_id, 0), title_ua, title_en, year, genres, "cast", plot, poster_url, local_poster_path, COALESCE(media_type, ''), COALESCE(recognition_source, ''), COALESCE(recognition_confidence, 0), COALESCE(verification_score, 0), COALESCE(needs_review, 0), COALESCE(review_reason, ''), COALESCE(vote_average, 0), COALESCE(vote_count, 0) FROM movies ORDER BY rowid ASC`

// create305Database builds a database in the exact on-disk state a 3.0.5
// installation reaches after its own startup migrations, and fills it with
// representative 3.0.5 records.
func create305Database(t *testing.T, dbPath string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(ddl305); err != nil {
		t.Fatalf("3.0.5 DDL: %v", err)
	}
	for _, stmt := range alter305 {
		// 3.0.5 InitSchema intentionally ignores "duplicate column name" errors.
		if _, err := raw.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			t.Fatalf("3.0.5 ALTER %q: %v", stmt, err)
		}
	}
	ins := `INSERT INTO movies (filename, tmdb_id, title_ua, title_en, year, genres, "cast", plot, poster_url, local_poster_path, media_type, recognition_source, recognition_confidence, verification_score, needs_review, review_reason, vote_average, vote_count, localization_fingerprint, review_candidate) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	rows := [][]any{
		{`Movie.A.2020.1080p.BluRay.mkv`, 12345, `Фільм А`, `Movie A`, `2020`, `Драма`, `Актор Один`, `Сюжет фільму`, `https://image.tmdb.org/t/p/w500/a.jpg`, `posters/12345_movie.jpg`, `movie`, `manual_id`, 1.0, 0.9, 1, `duplicate_tmdb_id`, 7.5, 120, `deadbeef`, nil},
		{`Series.S01.mkv`, 67890, `Серіал`, `Series`, `2019`, `Детектив`, `Актор Два`, `Опис серіалу`, `https://image.tmdb.org/t/p/w500/s.jpg`, `C:/OldInstall/posters/legacy.jpg`, `tv`, `tmdb`, 1.0, 1.0, 0, ``, 8.1, 900, `cafe`, nil},
		{`Unknown.2021.mkv`, 0, `Unknown.2021.mkv`, `Unresolved: Unknown.2021.mkv`, `2021`, ``, ``, ``, ``, ``, ``, ``, 0.0, 0.0, 1, `unresolved`, 0.0, 0, ``, `{"tmdb_id":555,"media_type":"movie","title":"Підказка","year":2021}`},
		{`Gone.mkv`, 11111, `Зниклий`, `Gone`, `2018`, ``, ``, ``, ``, ``, `movie`, `tmdb`, 1.0, 1.0, 0, ``, 6.0, 10, ``, nil},
	}
	for _, r := range rows {
		if _, err := raw.Exec(ins, r...); err != nil {
			t.Fatalf("seed movies %v: %v", r[0], err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO ai_resolutions (original_filename, resolved_title, year, media_type, confidence, pipeline_version, provider, model, updated_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		`Unknown.2021.mkv`, `Old Hint`, 2021, `movie`, 0.8, 3, `gemini`, `gemini-2.5-flash`, `2026-01-01T00:00:00Z`); err != nil {
		t.Fatalf("seed ai_resolutions: %v", err)
	}
	state := map[string]string{
		`last_scan_at`:            `2026-12-01 10:00`,
		`media_folder_path`:       `D:/Media`,
		`scan_folders`:            `{"root":"D:/Media","folders":["D:/Media","E:/More"],"sources":["D:/Media","E:/More"]}`,
		`selected_gemini_models`:  `["gemini-2.5-flash"]`,
		`excluded_folders`:        `["sample"]`,
	}
	for k, v := range state {
		if _, err := raw.Exec(`INSERT INTO app_state (key, value) VALUES (?, ?)`, k, v); err != nil {
			t.Fatalf("seed app_state %s: %v", k, err)
		}
	}
}

func TestPass1UpgradeFrom305PreservesData(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "movies.db")
	create305Database(t, dbPath)

	db, err := New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Idempotency: run the current migration twice.
	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema #1: %v", err)
	}
	if err := db.InitSchema(ctx); err != nil {
		t.Fatalf("InitSchema #2 (idempotency): %v", err)
	}

	movies, err := db.GetAllMovies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(movies) != 4 {
		t.Fatalf("movie count = %d, want 4", len(movies))
	}
	byName := map[string]Movie{}
	for _, m := range movies {
		byName[m.Filename] = m
	}
	m := byName[`Movie.A.2020.1080p.BluRay.mkv`]
	if m.TmdbID != 12345 || m.TitleUA != `Фільм А` || m.TitleEN != `Movie A` || m.Year != `2020` ||
		m.Genres != `Драма` || m.Cast != `Актор Один` || m.Plot != `Сюжет фільму` ||
		m.PosterURL != `https://image.tmdb.org/t/p/w500/a.jpg` || m.LocalPosterPath != `posters/12345_movie.jpg` ||
		m.MediaType != `movie` || m.RecognitionSource != `manual_id` || m.RecognitionConfidence != 1.0 ||
		m.VerificationScore != 0.9 || !m.NeedsReview || m.ReviewReason != `duplicate_tmdb_id` ||
		m.VoteAverage != 7.5 || m.VoteCount != 120 {
		t.Fatalf("confirmed movie row not preserved: %+v", m)
	}
	tv := byName[`Series.S01.mkv`]
	if tv.TmdbID != 67890 || tv.MediaType != `tv` || tv.NeedsReview || tv.LocalPosterPath != `C:/OldInstall/posters/legacy.jpg` {
		t.Fatalf("tv row not preserved: %+v", tv)
	}
	un := byName[`Unknown.2021.mkv`]
	if un.TmdbID != 0 || !un.NeedsReview || un.ReviewReason != `unresolved` {
		t.Fatalf("unresolved row not preserved: %+v", un)
	}
	_, cand, err := db.GetMovieAndReviewCandidate(ctx, `Unknown.2021.mkv`)
	if err != nil || !cand.Valid() || cand.TMDBID != 555 || cand.MediaType != `movie` || cand.Title != `Підказка` || cand.Year != 2021 {
		t.Fatalf("B1 review candidate lost: %+v err=%v", cand, err)
	}
	if got := db.GetState(ctx, `last_scan_at`); got != `2026-12-01 10:00` {
		t.Fatalf("last_scan_at = %q", got)
	}
	if got := db.GetState(ctx, `scan_folders`); !strings.Contains(got, `E:/More`) {
		t.Fatalf("scan_folders = %q", got)
	}

	// Schema: all columns 3.0.5 knows about must exist.
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	cols := map[string]bool{}
	rows, err := raw.Query(`PRAGMA table_info(movies)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		cols[name] = true
	}
	rows.Close()
	for _, c := range []string{`filename`, `tmdb_id`, `title_ua`, `title_en`, `year`, `genres`, `cast`, `plot`, `poster_url`, `local_poster_path`, `media_type`, `recognition_source`, `recognition_confidence`, `verification_score`, `needs_review`, `review_reason`, `vote_average`, `vote_count`, `localization_fingerprint`, `review_candidate`} {
		if !cols[c] {
			t.Fatalf("column %q missing after migration", c)
		}
	}
	var aiCount int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM ai_resolutions`).Scan(&aiCount); err != nil || aiCount != 1 {
		t.Fatalf("ai_resolutions rows = %d err=%v", aiCount, err)
	}

	// Post-upgrade writes through the current code.
	// 1) Partial write with tmdb_id=0 must not touch the confirmed identity.
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: `Movie.A.2020.1080p.BluRay.mkv`, TitleUA: `Зламати`}}); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetMovieByFilename(ctx, `Movie.A.2020.1080p.BluRay.mkv`)
	if err != nil || after.TmdbID != 12345 || after.TitleUA != `Фільм А` || !after.NeedsReview {
		t.Fatalf("confirmed identity not protected: %+v err=%v", after, err)
	}
	// 2) New identity on the unresolved row clears the B1 hint.
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: `Unknown.2021.mkv`, TmdbID: 777, MediaType: `movie`, TitleUA: `Новий`, TitleEN: `New`, Year: `2021`, RecognitionSource: `manual_id`}}); err != nil {
		t.Fatal(err)
	}
	_, cand2, err := db.GetMovieAndReviewCandidate(ctx, `Unknown.2021.mkv`)
	if err != nil || cand2.Valid() {
		t.Fatalf("review candidate not cleared after identity: %+v err=%v", cand2, err)
	}
	un2, _ := db.GetMovieByFilename(ctx, `Unknown.2021.mkv`)
	if un2.TmdbID != 777 || un2.MediaType != `movie` {
		t.Fatalf("identity assignment failed: %+v", un2)
	}
	// 3) Guarded review confirm: right and wrong expected identity.
	if _, _, err := db.ConfirmMovieReviewWithChange(ctx, `Movie.A.2020.1080p.BluRay.mkv`, 12345, `movie`); err != nil {
		t.Fatalf("confirm review: %v", err)
	}
	if m, _ := db.GetMovieByFilename(ctx, `Movie.A.2020.1080p.BluRay.mkv`); m.NeedsReview {
		t.Fatalf("needs_review not cleared: %+v", m)
	}
	if _, _, err := db.ConfirmMovieReviewWithChange(ctx, `Series.S01.mkv`, 99999, `tv`); err == nil {
		t.Fatal("stale identity confirm must fail")
	}
	// 4) Repair CAS: current snapshot succeeds, stale fails.
	before, _ := db.GetMovieByFilename(ctx, `Series.S01.mkv`)
	repaired := *before
	repaired.Plot = `Оновлений опис`
	if err := db.SaveRepairedMovie(ctx, *before, repaired); err != nil {
		t.Fatalf("repair with current snapshot: %v", err)
	}
	stale := *before
	stale.Plot = `Ще один опис`
	if err := db.SaveRepairedMovie(ctx, stale, repaired); err == nil {
		t.Fatal("repair with stale snapshot must fail")
	}
	// 5) Targeted delete used by scan cleanup.
	deleted, err := db.DeleteMissingMovieKeys(ctx, []string{`Gone.mkv`, `NotThere.mkv`})
	if err != nil || len(deleted) != 1 || deleted[0] != `Gone.mkv` {
		t.Fatalf("DeleteMissingMovieKeys = %v, %v", deleted, err)
	}
	if n, _, _, _ := db.GetStatsCounts(ctx); n != 3 {
		t.Fatalf("total after cleanup = %d, want 3", n)
	}
}

func TestPass1DowngradeTo305ReadWrite(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "movies.db")
	create305Database(t, dbPath)
	db, err := New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// A HEAD-era write: localization fingerprint v2 + review_candidate cleared by identity.
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: `Unknown.2021.mkv`, TmdbID: 777, MediaType: `movie`, TitleUA: `Новий`, TitleEN: `New`, RecognitionSource: `manual_id`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveLocalizationBatch(ctx, []LocalizationWrite{{Before: Movie{Filename: `Series.S01.mkv`, TmdbID: 67890, MediaType: `tv`, TitleUA: `Серіал`, TitleEN: `Series`, Plot: `Опис серіалу`}, After: Movie{Filename: `Series.S01.mkv`, TmdbID: 67890, MediaType: `tv`, TitleUA: `Серіал`, TitleEN: `Series`, Plot: `Опис серіалу`}, Completed: true}}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Downgrade: open the migrated file with the exact 3.0.5 statements only.
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	rows, err := raw.Query(select305)
	if err != nil {
		t.Fatalf("3.0.5 SELECT failed on HEAD-migrated DB: %v", err)
	}
	count := 0
	for rows.Next() {
		var m Movie
		if err := rows.Scan(&m.ID, &m.Filename, &m.TmdbID, &m.TitleUA, &m.TitleEN, &m.Year, &m.Genres, &m.Cast, &m.Plot, &m.PosterURL, &m.LocalPosterPath, &m.MediaType, &m.RecognitionSource, &m.RecognitionConfidence, &m.VerificationScore, &m.NeedsReview, &m.ReviewReason, &m.VoteAverage, &m.VoteCount); err != nil {
			t.Fatalf("3.0.5 scan: %v", err)
		}
		if m.Filename == `Unknown.2021.mkv` && m.TmdbID != 777 {
			t.Fatalf("3.0.5 read lost HEAD identity: %+v", m)
		}
		count++
	}
	rows.Close()
	if count != 4 {
		t.Fatalf("3.0.5 read count = %d, want 4", count)
	}
	// 3.0.5 merge-upsert: partial write must not damage the confirmed row.
	if _, err := raw.Exec(upsert305(), `Movie.A.2020.1080p.BluRay.mkv`, 0, `Зламати`, ``, ``, ``, ``, ``, ``, ``, ``, ``, 0.0, 0.0, 0, ``, 0.0, 0); err != nil {
		t.Fatalf("3.0.5 upsert failed: %v", err)
	}
	var titleUA string
	var tmdbID int
	if err := raw.QueryRow(`SELECT title_ua, tmdb_id FROM movies WHERE filename = ?`, `Movie.A.2020.1080p.BluRay.mkv`).Scan(&titleUA, &tmdbID); err != nil {
		t.Fatal(err)
	}
	if titleUA != `Фільм А` || tmdbID != 12345 {
		t.Fatalf("3.0.5 upsert damaged confirmed row: title=%q tmdb=%d", titleUA, tmdbID)
	}
	// 3.0.5-style review-candidate read must see the column.
	var rc sql.NullString
	if err := raw.QueryRow(`SELECT review_candidate FROM movies WHERE filename = ?`, `Unknown.2021.mkv`).Scan(&rc); err != nil {
		t.Fatalf("3.0.5 review_candidate read: %v", err)
	}
	if rc.Valid {
		t.Fatalf("3.0.5 saw stale candidate after identity: %q", rc.String)
	}
}

func TestPass1UpgradeFromLegacy20(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "movies.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	// Exact original 2.0 DDL (commit 83669d5...).
	if _, err := raw.Exec(`CREATE TABLE IF NOT EXISTS movies (
		filename TEXT PRIMARY KEY,
		tmdb_id INTEGER,
		title_ua TEXT,
		title_en TEXT,
		year TEXT,
		genres TEXT,
		cast TEXT,
		plot TEXT,
		poster_url TEXT,
		local_poster_path TEXT
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO movies (filename, tmdb_id, title_ua, title_en, year, genres, cast, plot, poster_url, local_poster_path) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		`Old.Movie.2010.mkv`, 42, `Старий`, `Old Movie`, `2010`, `Комедія`, `А`, `Б`, `https://x/p.jpg`, `posters/42.jpg`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	db, err := New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	m, err := db.GetMovieByFilename(ctx, `Old.Movie.2010.mkv`)
	if err != nil || m == nil {
		t.Fatalf("legacy row missing: %v", err)
	}
	if m.TmdbID != 42 || m.TitleUA != `Старий` || m.LocalPosterPath != `posters/42.jpg` || m.MediaType != `` || m.NeedsReview {
		t.Fatalf("legacy row not preserved: %+v", m)
	}
}
