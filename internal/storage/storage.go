package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"movielist-app/internal/config"
	"movielist-app/internal/utils"

	_ "modernc.org/sqlite"
)

// Movie describes the movie record structure in the database (unified)
type Movie struct {
	ID                    int     `json:"id"`
	Filename              string  `json:"filename"`
	FileLabel             string  `json:"file_label,omitempty"` // computed for UI; not stored in SQLite
	FilePath              string  `json:"file_path,omitempty"`  // resolved source path for UI; not stored in SQLite
	TmdbID                int     `json:"tmdb_id"`
	TitleUA               string  `json:"title_ua"`
	TitleEN               string  `json:"title_en"`
	Year                  string  `json:"year"`
	Plot                  string  `json:"plot"`
	Genres                string  `json:"genres"`
	Cast                  string  `json:"cast"`
	PosterURL             string  `json:"poster_url"`
	LocalPosterPath       string  `json:"local_poster_path"`
	MediaType             string  `json:"media_type"`
	RecognitionSource     string  `json:"recognition_source"`
	RecognitionConfidence float64 `json:"recognition_confidence"`
	VerificationScore     float64 `json:"verification_score"`
	NeedsReview           bool    `json:"needs_review"`
	ReviewReason          string  `json:"review_reason,omitempty"`
	VoteAverage           float64 `json:"vote_average"`
	VoteCount             int     `json:"vote_count"`
}

// Таблиця ai_resolutions залишається в схемі для сумісності з наявними БД,
// але робоча логіка її більше не читає й не пише (R6). Фізичне видалення —
// окреме майбутнє рішення.

type DB struct {
	db                  *sql.DB
	posterMu            sync.Mutex
	confirmations       map[string]*CandidateConfirmation
	confirmedAt         map[string]uint64
	confirmSeq          uint64
	activeConfirmations int
}

const filenameChunkSize = 500

const movieSelectColumns = `rowid, filename, COALESCE(tmdb_id, 0), COALESCE(title_ua, ''), COALESCE(title_en, ''), COALESCE(year, ''), COALESCE(genres, ''), COALESCE("cast", ''), COALESCE(plot, ''), COALESCE(poster_url, ''), COALESCE(local_poster_path, ''), COALESCE(media_type, ''), COALESCE(recognition_source, ''), COALESCE(recognition_confidence, 0), COALESCE(verification_score, 0), COALESCE(needs_review, 0), COALESCE(review_reason, ''), COALESCE(vote_average, 0), COALESCE(vote_count, 0)`

var reLegacyPosterInvalidChars = regexp.MustCompile(`[^\w\-]`)

// movieUpsertQuery inserts a row or merges non-empty incoming fields into an existing row.
// Avoids INSERT OR REPLACE, which deletes the old row and wipes metadata when partial structs are saved.
const movieUpsertTemplate = `
	INSERT INTO movies
		(filename, tmdb_id, title_ua, title_en, year, genres, "cast", plot, poster_url, local_poster_path, media_type,
		 recognition_source, recognition_confidence, verification_score, needs_review, review_reason, vote_average, vote_count)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(filename) DO UPDATE SET
		tmdb_id = CASE WHEN excluded.tmdb_id != 0 THEN excluded.tmdb_id ELSE COALESCE(movies.tmdb_id, 0) END,
		title_ua = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.title_ua, '')
			WHEN {{identity_change}} THEN excluded.title_ua
			ELSE COALESCE(NULLIF(excluded.title_ua, ''), movies.title_ua, '')
		END,
		title_en = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.title_en, '')
			WHEN {{identity_change}} THEN excluded.title_en
			ELSE COALESCE(NULLIF(excluded.title_en, ''), movies.title_en, '')
		END,
		year = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.year, '')
			WHEN {{identity_change}} THEN excluded.year
			ELSE COALESCE(NULLIF(excluded.year, ''), movies.year, '')
		END,
		genres = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.genres, '')
			WHEN {{identity_change}} THEN excluded.genres
			ELSE COALESCE(NULLIF(excluded.genres, ''), movies.genres, '')
		END,
		"cast" = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies."cast", '')
			WHEN {{identity_change}} THEN excluded."cast"
			ELSE COALESCE(NULLIF(excluded."cast", ''), movies."cast", '')
		END,
		plot = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.plot, '')
			WHEN {{identity_change}} THEN excluded.plot
			ELSE COALESCE(NULLIF(excluded.plot, ''), movies.plot, '')
		END,
		poster_url = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.poster_url, '')
			WHEN {{identity_change}} THEN excluded.poster_url
			ELSE COALESCE(NULLIF(excluded.poster_url, ''), movies.poster_url, '')
		END,
		local_poster_path = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.local_poster_path, '')
			WHEN {{identity_change}} THEN excluded.local_poster_path
			ELSE COALESCE(NULLIF(excluded.local_poster_path, ''), movies.local_poster_path, '')
		END,
		media_type = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN COALESCE(movies.media_type, '')
			WHEN excluded.tmdb_id > 0 AND excluded.tmdb_id != COALESCE(movies.tmdb_id, 0) THEN excluded.media_type
			ELSE COALESCE(NULLIF(excluded.media_type, ''), movies.media_type, '')
		END,
		recognition_source = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.recognition_source
			WHEN {{identity_change}} THEN excluded.recognition_source
			ELSE COALESCE(NULLIF(excluded.recognition_source, ''), movies.recognition_source)
		END,
		recognition_confidence = CASE WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.recognition_confidence ELSE excluded.recognition_confidence END,
		verification_score = CASE WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.verification_score ELSE excluded.verification_score END,
		needs_review = CASE WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.needs_review ELSE excluded.needs_review END,
		review_reason = CASE WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.review_reason ELSE excluded.review_reason END,
		vote_average = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.vote_average
			WHEN {{identity_change}} THEN excluded.vote_average
			WHEN excluded.vote_average > 0 THEN excluded.vote_average
			ELSE movies.vote_average
		END,
		vote_count = CASE
			WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.vote_count
			WHEN {{identity_change}} THEN excluded.vote_count
			WHEN excluded.vote_count > 0 THEN excluded.vote_count
			ELSE movies.vote_count
		END,
		review_candidate = CASE WHEN excluded.tmdb_id > 0 OR COALESCE(movies.tmdb_id, 0) > 0 THEN NULL ELSE movies.review_candidate END,
		rating_checked_at = CASE WHEN {{identity_change}} THEN 0 ELSE COALESCE(movies.rating_checked_at, 0) END
`

const identityChangeSQL = `excluded.tmdb_id > 0 AND (excluded.tmdb_id != COALESCE(movies.tmdb_id, 0) OR (COALESCE(movies.media_type, '') != '' AND excluded.media_type != '' AND excluded.media_type != COALESCE(movies.media_type, '')))`

var movieUpsertQuery = buildMovieUpsertQuery()

func buildMovieUpsertQuery() string {
	parts := strings.Split(movieUpsertTemplate, "{{identity_change}}")
	var b strings.Builder
	b.Grow(len(movieUpsertTemplate) + (len(parts)-1)*len(identityChangeSQL))
	for i, part := range parts {
		if i > 0 {
			b.WriteString(identityChangeSQL)
		}
		b.WriteString(part)
	}
	return b.String()
}

func New(dbPath string) (*DB, error) {
	// Ensure the SQLite DSN contains busy timeout, WAL journal mode, NORMAL
	// synchronous mode, and foreign key enforcement so per-connection PRAGMAs
	// remain active if database/sql ever reopens the single connection.
	connStr := dbPath
	if !strings.HasPrefix(connStr, "file:") {
		path := url.URL{Path: filepath.ToSlash(connStr)}
		connStr = "file:" + path.EscapedPath() + "?_busy_timeout=5000&_journal_mode=WAL&_synchronous=NORMAL&_foreign_keys=1"
	} else {
		// If already a file: URI, append missing default PRAGMA parameters.
		for _, param := range [][2]string{
			{"_busy_timeout=", "_busy_timeout=5000"},
			{"_journal_mode=", "_journal_mode=WAL"},
			{"_synchronous=", "_synchronous=NORMAL"},
			{"_foreign_keys=", "_foreign_keys=1"},
		} {
			if !strings.Contains(connStr, param[0]) {
				sep := "?"
				if strings.Contains(connStr, "?") {
					sep = "&"
				}
				connStr += sep + param[1]
			}
		}
	}

	conn, err := sql.Open("sqlite", connStr)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	return &DB{db: conn}, nil
}

func (db *DB) Close() error {
	return db.db.Close()
}

func (db *DB) InitSchema(ctx context.Context) error {
	query := `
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
	`
	_, err := db.db.ExecContext(ctx, query)
	if err != nil {
		return err
	}

	// app_state stores runtime scan state only (e.g. last_scan_at);
	// non-sensitive application settings live exclusively in settings.json.
	_, err = db.db.ExecContext(ctx, `
	CREATE TABLE IF NOT EXISTS app_state (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		return fmt.Errorf("create app_state: %w", err)
	}

	var mode string
	if err := db.db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL;").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		slog.Warn("wal_mode_unavailable", slog.String("actual_mode", mode))
	}
	if _, err := db.db.ExecContext(ctx, "PRAGMA synchronous = NORMAL;"); err != nil {
		return err
	}
	if _, err := db.db.ExecContext(ctx, "PRAGMA busy_timeout = 5000;"); err != nil {
		return err
	}
	if _, err := db.db.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		return err
	}

	// Lazy migration for existing databases.
	// If the table already exists, explicitly add new columns.
	// We intentionally ignore errors here: if the column exists, SQLite returns "duplicate column name", which is OK.
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN tmdb_id INTEGER;`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN media_type TEXT;`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN recognition_source TEXT NOT NULL DEFAULT '';`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN recognition_confidence REAL NOT NULL DEFAULT 0;`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN verification_score REAL NOT NULL DEFAULT 0;`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN needs_review INTEGER NOT NULL DEFAULT 0;`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN review_reason TEXT NOT NULL DEFAULT '';`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN vote_average REAL NOT NULL DEFAULT 0;`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN vote_count INTEGER NOT NULL DEFAULT 0;`)
	if _, err := db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN localization_fingerprint TEXT NOT NULL DEFAULT '';`); err != nil {
		rows, checkErr := db.db.QueryContext(ctx, `SELECT localization_fingerprint FROM movies LIMIT 0`)
		if checkErr != nil {
			return fmt.Errorf("add localization_fingerprint: %w", err)
		}
		rows.Close()
	}
	if _, err := db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN review_candidate TEXT DEFAULT NULL;`); err != nil {
		rows, checkErr := db.db.QueryContext(ctx, `SELECT review_candidate FROM movies LIMIT 0`)
		if checkErr != nil {
			return fmt.Errorf("add review_candidate: %w", err)
		}
		rows.Close()
	}
	if _, err := db.db.ExecContext(ctx, `ALTER TABLE movies ADD COLUMN rating_checked_at INTEGER NOT NULL DEFAULT 0;`); err != nil {
		rows, checkErr := db.db.QueryContext(ctx, `SELECT rating_checked_at FROM movies LIMIT 0`)
		if checkErr != nil {
			return fmt.Errorf("add rating_checked_at: %w", err)
		}
		rows.Close()
	}
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE ai_resolutions ADD COLUMN pipeline_version INTEGER NOT NULL DEFAULT 0;`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE ai_resolutions ADD COLUMN provider TEXT NOT NULL DEFAULT '';`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE ai_resolutions ADD COLUMN model TEXT NOT NULL DEFAULT '';`)
	_, _ = db.db.ExecContext(ctx, `ALTER TABLE ai_resolutions ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';`)

	return nil
}

func (db *DB) GetAllMovies(ctx context.Context) ([]Movie, error) {
	query := `SELECT ` + movieSelectColumns + ` FROM movies ORDER BY rowid ASC`
	rows, err := db.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("GetAllMovies query failed: %w", err)
	}
	defer rows.Close()

	var movies []Movie
	for rows.Next() {
		var m Movie
		err := rows.Scan(
			&m.ID, &m.Filename, &m.TmdbID, &m.TitleUA, &m.TitleEN, &m.Year,
			&m.Genres, &m.Cast, &m.Plot, &m.PosterURL, &m.LocalPosterPath, &m.MediaType,
			&m.RecognitionSource, &m.RecognitionConfidence, &m.VerificationScore, &m.NeedsReview, &m.ReviewReason,
			&m.VoteAverage, &m.VoteCount,
		)
		if err != nil {
			return nil, fmt.Errorf("GetAllMovies scan failed: %w", err)
		}
		movies = append(movies, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("GetAllMovies rows iteration failed: %w", err)
	}
	if movies == nil {
		movies = []Movie{}
	}
	return movies, nil
}

// ForEachRecognizedLocalization streams only the fields needed to find stored
// movies requiring localization. The callback must not issue another DB query.
func (db *DB) ForEachRecognizedLocalization(ctx context.Context, visit func(filename, titleUA, plot string) error) error {
	rows, err := db.db.QueryContext(ctx, `SELECT filename, COALESCE(tmdb_id, 0), COALESCE(media_type, ''), COALESCE(title_ua, ''), COALESCE(title_en, ''), COALESCE(plot, ''), COALESCE(localization_fingerprint, '') FROM movies WHERE COALESCE(tmdb_id, 0) > 0 ORDER BY rowid ASC`)
	if err != nil {
		return fmt.Errorf("localization candidates query failed: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var movie Movie
		var fingerprint string
		if err := rows.Scan(&movie.Filename, &movie.TmdbID, &movie.MediaType, &movie.TitleUA, &movie.TitleEN, &movie.Plot, &fingerprint); err != nil {
			return fmt.Errorf("localization candidate scan failed: %w", err)
		}
		if fingerprint == localizationFingerprint(movie) {
			continue
		}
		if err := visit(movie.Filename, movie.TitleUA, movie.Plot); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("localization candidates iteration failed: %w", err)
	}
	return ctx.Err()
}

func (db *DB) SaveMovie(ctx context.Context, m Movie) error {
	return db.SaveMoviesBatch(ctx, []Movie{m})
}

// PatchMovie atomically updates only non-zero / non-empty fields on an existing row
// under db.posterMu, isolating metadata on typed identity changes and blocking
// unresolved overwrites of recognized records. Inserts a new row when missing.
func (db *DB) PatchMovie(ctx context.Context, patch Movie) error {
	if patch.Filename == "" {
		return fmt.Errorf("PatchMovie: filename required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	db.posterMu.Lock()
	defer db.posterMu.Unlock()

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("PatchMovie begin tx %q: %w", patch.Filename, err)
	}
	defer tx.Rollback()

	existing, err := getMovieByFilename(ctx, tx, patch.Filename)
	if err != nil {
		return fmt.Errorf("PatchMovie lookup %q: %w", patch.Filename, err)
	}

	target := patch
	if existing != nil {
		if existing.TmdbID > 0 && patch.TmdbID == 0 && (patch.NeedsReview || patch.ReviewReason == "unresolved") {
			return fmt.Errorf("PatchMovie: cannot overwrite recognized movie %q with unresolved state", patch.Filename)
		}
		identityChanged := patch.TmdbID > 0 && (patch.TmdbID != existing.TmdbID ||
			(existing.MediaType != "" && patch.MediaType != "" && patch.MediaType != existing.MediaType))
		if !identityChanged {
			target = mergeMoviePatch(*existing, patch)
		}
	}

	_, err = tx.ExecContext(ctx, movieUpsertQuery,
		target.Filename, target.TmdbID, target.TitleUA, target.TitleEN, target.Year,
		target.Genres, target.Cast, target.Plot, target.PosterURL, target.LocalPosterPath, target.MediaType,
		target.RecognitionSource, target.RecognitionConfidence, target.VerificationScore, normalizedNeedsReview(target), target.ReviewReason,
		target.VoteAverage, target.VoteCount,
	)
	if err != nil {
		return fmt.Errorf("PatchMovie upsert %q: %w", patch.Filename, err)
	}

	retireConfirmation := false
	if active := db.confirmations[patch.Filename]; active != nil {
		current, err := getMovieByFilename(ctx, tx, patch.Filename)
		if err != nil {
			return err
		}
		if current == nil || *active != candidatePosterOrigin(*current) {
			retireConfirmation = true
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("PatchMovie commit %q: %w", patch.Filename, err)
	}
	if retireConfirmation {
		delete(db.confirmations, patch.Filename)
	}
	return nil
}

func mergeMoviePatch(base, patch Movie) Movie {
	out := base
	if patch.TmdbID != 0 {
		out.TmdbID = patch.TmdbID
	}
	if patch.TitleUA != "" {
		out.TitleUA = patch.TitleUA
	}
	if patch.TitleEN != "" {
		out.TitleEN = patch.TitleEN
	}
	if patch.Year != "" {
		out.Year = patch.Year
	}
	if patch.Genres != "" {
		out.Genres = patch.Genres
	}
	if patch.Cast != "" {
		out.Cast = patch.Cast
	}
	if patch.Plot != "" {
		out.Plot = patch.Plot
	}
	if patch.PosterURL != "" {
		out.PosterURL = patch.PosterURL
	}
	if patch.LocalPosterPath != "" {
		out.LocalPosterPath = patch.LocalPosterPath
	}
	if patch.MediaType != "" {
		out.MediaType = patch.MediaType
	}
	if patch.RecognitionSource != "" {
		out.RecognitionSource = patch.RecognitionSource
	}
	if patch.RecognitionConfidence != 0 {
		out.RecognitionConfidence = patch.RecognitionConfidence
	}
	if patch.VerificationScore != 0 {
		out.VerificationScore = patch.VerificationScore
	}
	if patch.NeedsReview {
		out.NeedsReview = true
	}
	if patch.ReviewReason != "" {
		out.ReviewReason = patch.ReviewReason
	}
	if patch.VoteAverage > 0 {
		out.VoteAverage = patch.VoteAverage
	}
	if patch.VoteCount > 0 {
		out.VoteCount = patch.VoteCount
	}
	return out
}

func normalizedNeedsReview(m Movie) bool { return m.TmdbID == 0 || m.NeedsReview }

// SaveMoviesBatch — масовий запис через єдину транзакцію
func (db *DB) SaveMoviesBatch(ctx context.Context, movies []Movie) error {
	_, err := db.saveMoviesBatch(ctx, movies, nil, nil, nil, nil)
	return err
}

var ErrMovieChanged = errors.New("запис змінився під час виправлення")

type manualMovieSnapshot struct {
	movie     Movie
	candidate ReviewCandidate
}

// SaveManualMovie commits an individual correction only while the source row
// still matches the snapshot taken before the lookup.
func (db *DB) SaveManualMovie(ctx context.Context, before Movie, priorCandidate ReviewCandidate, after Movie, candidate ReviewCandidate) error {
	var candidates map[string]ReviewCandidate
	if after.TmdbID == 0 && candidate.Valid() {
		candidates = map[string]ReviewCandidate{after.Filename: candidate}
	}
	expected := manualMovieSnapshot{movie: before, candidate: priorCandidate}
	_, err := db.saveMoviesBatch(ctx, []Movie{after}, nil, nil, candidates, &expected)
	return err
}

// SaveUnconfirmedRecognition commits a mixed batch, applying guarded results
// only if their file still has no confirmed identity. It returns the rows written.
// The candidates map records completed unresolved attempts (zero clears a hint).
func (db *DB) SaveUnconfirmedRecognition(ctx context.Context, movies []Movie, unconfirmedOnly map[string]bool, candidates map[string]ReviewCandidate) ([]Movie, error) {
	return db.saveMoviesBatch(ctx, movies, nil, unconfirmedOnly, candidates, nil)
}

// SaveRepairedMovie uses the batch transaction and rejects concurrent changes.
// Identity and recognition state belong to identification, never metadata repair.
func (db *DB) SaveRepairedMovie(ctx context.Context, before, after Movie) error {
	if before.TmdbID <= 0 || before.Filename != after.Filename || before.TmdbID != after.TmdbID || before.MediaType != after.MediaType {
		return fmt.Errorf("repair cannot change identity")
	}
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := getMovieByFilename(ctx, tx, before.Filename)
	if err != nil {
		return err
	}
	if current == nil || *current != before {
		return fmt.Errorf("запис змінився під час оновлення; повторіть дію")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE movies SET title_ua = ?, title_en = ?, year = ?, plot = ?,
		genres = ?, "cast" = ?, poster_url = ?, local_poster_path = ?, vote_average = ?, vote_count = ?
		WHERE filename = ?`, after.TitleUA, after.TitleEN, after.Year, after.Plot, after.Genres, after.Cast,
		after.PosterURL, after.LocalPosterPath, after.VoteAverage, after.VoteCount, before.Filename); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if candidatePosterOrigin(before) != candidatePosterOrigin(after) {
		delete(db.confirmations, before.Filename)
	}
	return nil
}

// ConfirmMovieReview atomically clears the review flag of a recognized record.
// The UPDATE is guarded by the expected identity, so a stale UI snapshot can
// never confirm a record whose TMDB id or media type changed after rendering.
// Confirming an automatically recognized record marks recognition_source as
// "manual_confirmed" so startup duplicate audits do not re-flag it; explicit
// manual/IMDb sources and metadata stay as stored.
// It also clears any hint left by an older writer.
// Re-confirming an already confirmed record is an idempotent success.
func (db *DB) ConfirmMovieReview(ctx context.Context, filename string, expectedTmdbID int, expectedMediaType string) (*Movie, error) {
	movie, _, err := db.ConfirmMovieReviewWithChange(ctx, filename, expectedTmdbID, expectedMediaType)
	return movie, err
}

// ConfirmMovieReviewWithChange also reports whether the guarded UPDATE cleared a review flag.
func (db *DB) ConfirmMovieReviewWithChange(ctx context.Context, filename string, expectedTmdbID int, expectedMediaType string) (*Movie, bool, error) {
	if filename == "" || expectedTmdbID <= 0 {
		return nil, false, fmt.Errorf("ConfirmMovieReview: filename and positive tmdb_id required")
	}
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("confirm review %q: %w", filename, err)
	}
	defer tx.Rollback()
	current, raw, err := getMovieAndReviewCandidate(ctx, tx, filename, true)
	if err != nil {
		return nil, false, err
	}
	if current == nil {
		return nil, false, fmt.Errorf("запис не знайдено: %s", filename)
	}
	if current.TmdbID <= 0 {
		return nil, false, fmt.Errorf("запис не має валідної TMDB identity")
	}
	if current.TmdbID != expectedTmdbID || current.MediaType != expectedMediaType {
		return nil, false, fmt.Errorf("identity запису змінилась після відображення; оновіть список і підтвердіть поточний запис")
	}
	changed := current.NeedsReview
	if !changed && !raw.Valid {
		return current, false, nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE movies SET needs_review = 0,
			review_reason = CASE WHEN needs_review = 1 THEN '' ELSE review_reason END,
			recognition_source = CASE
				WHEN needs_review = 1 AND COALESCE(recognition_source, '') NOT IN ('manual_id', 'manual_title', 'manual_confirmed', 'imdb')
				THEN 'manual_confirmed'
				ELSE recognition_source
			END,
			review_candidate = NULL
		WHERE filename = ? AND tmdb_id = ? AND COALESCE(media_type, '') = ?`,
		filename, expectedTmdbID, expectedMediaType); err != nil {
		return nil, false, fmt.Errorf("confirm review %q: %w", filename, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("commit review confirmation: %w", err)
	}
	if raw.Valid {
		parseReviewCandidate(raw).Log(ctx, filename, "cleared")
	}
	if changed {
		current.NeedsReview, current.ReviewReason = false, ""
		switch current.RecognitionSource {
		case "manual_id", "manual_title", "manual_confirmed", "imdb":
		default:
			current.RecognitionSource = "manual_confirmed"
		}
	}
	return current, changed, nil
}

func (db *DB) saveMoviesBatch(ctx context.Context, movies []Movie, confirmation *CandidateConfirmation, unconfirmedOnly map[string]bool, candidates map[string]ReviewCandidate, expected *manualMovieSnapshot) ([]Movie, error) {
	if len(movies) == 0 {
		return nil, nil
	}

	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx failed: %w", err)
	}
	defer tx.Rollback() // safe no-op if Commit succeeds
	if expected != nil {
		current, hint, err := getMovieAndReviewCandidate(ctx, tx, movies[0].Filename, true)
		if err != nil {
			return nil, err
		}
		if current == nil || *current != expected.movie ||
			current.TmdbID == 0 && parseReviewCandidate(hint) != expected.candidate {
			return nil, ErrMovieChanged
		}
	}
	var previous *Movie
	if confirmation != nil {
		previous, err = getMovieByFilename(ctx, tx, confirmation.filename)
		if err != nil {
			return nil, err
		}
	}

	// Prepare statement for performance
	stmt, err := tx.PrepareContext(ctx, movieUpsertQuery)
	if err != nil {
		return nil, fmt.Errorf("prepare stmt failed: %w", err)
	}
	defer stmt.Close()

	written := movies
	if len(unconfirmedOnly) > 0 {
		written = make([]Movie, 0, len(movies))
	}
	var candidateEvents []reviewCandidateEvent
	for _, m := range movies {
		if err := ctx.Err(); err != nil {
			utils.LoggerWithTrace(ctx).Debug("batch_insert_cancelled", slog.Any("error", err))
			return nil, err
		}
		if m.Filename == "" {
			return nil, fmt.Errorf("saveMoviesBatch: filename required")
		}

		if unconfirmedOnly[m.Filename] {
			var confirmed bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM movies WHERE filename = ? AND COALESCE(tmdb_id, 0) > 0)", m.Filename).Scan(&confirmed)
			if err != nil {
				return nil, fmt.Errorf("recognition guard failed: %w", err)
			}
			if confirmed {
				continue
			}
		}
		candidate, updateCandidate := candidates[m.Filename]
		var prior sql.NullString
		if updateCandidate || m.TmdbID > 0 {
			err := tx.QueryRowContext(ctx, `SELECT review_candidate FROM movies WHERE filename = ? AND review_candidate IS NOT NULL`, m.Filename).Scan(&prior)
			if err != nil && err != sql.ErrNoRows {
				return nil, fmt.Errorf("read review candidate: %w", err)
			}
		}
		_, err := stmt.ExecContext(ctx,
			m.Filename, m.TmdbID, m.TitleUA, m.TitleEN, m.Year,
			m.Genres, m.Cast, m.Plot, m.PosterURL, m.LocalPosterPath, m.MediaType,
			m.RecognitionSource, m.RecognitionConfidence, m.VerificationScore, normalizedNeedsReview(m), m.ReviewReason,
			m.VoteAverage, m.VoteCount,
		)
		if err != nil {
			return nil, fmt.Errorf("batch insert %q: %w", m.Filename, err)
		}
		if updateCandidate && m.TmdbID == 0 {
			event, err := updateReviewCandidate(ctx, tx, m.Filename, prior, candidate)
			if err != nil {
				return nil, err
			}
			if event.action != "" {
				candidateEvents = append(candidateEvents, event)
			}
		} else if prior.Valid {
			candidateEvents = append(candidateEvents, reviewCandidateEvent{m.Filename, "cleared", parseReviewCandidate(prior)})
		}
		if len(unconfirmedOnly) > 0 {
			written = append(written, m)
		}
	}

	var retired []string
	if confirmation != nil {
		filename := confirmation.filename
		current, err := getMovieByFilename(ctx, tx, filename)
		if err != nil {
			return nil, err
		}
		// The general merge preserves a local path for the same identity.
		// A new remote origin invalidates that path in this confirmation.
		if previous != nil && previous.PosterURL != current.PosterURL && current.LocalPosterPath != "" {
			if _, err := tx.ExecContext(ctx, "UPDATE movies SET local_poster_path = '' WHERE filename = ?", filename); err != nil {
				return nil, err
			}
			current.LocalPosterPath = ""
		}
		*confirmation = candidatePosterOrigin(*current)
	} else if len(db.confirmations) != 0 {
		for _, movie := range written {
			if active := db.confirmations[movie.Filename]; active != nil {
				current, err := getMovieByFilename(ctx, tx, movie.Filename)
				if err != nil {
					return nil, err
				}
				if *active != candidatePosterOrigin(*current) {
					retired = append(retired, movie.Filename)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("batch commit failed: %w", err)
	}
	for _, filename := range retired {
		delete(db.confirmations, filename)
	}
	if confirmation != nil {
		if db.confirmations == nil {
			db.confirmations = make(map[string]*CandidateConfirmation)
		}
		db.confirmations[confirmation.filename] = confirmation
		db.confirmSeq++
		if db.confirmedAt == nil {
			db.confirmedAt = make(map[string]uint64)
		}
		db.confirmedAt[confirmation.filename] = db.confirmSeq
		db.activeConfirmations++
	}
	for _, event := range candidateEvents {
		event.candidate.Log(ctx, event.filename, event.action)
	}
	return written, nil
}

func (db *DB) GetMovieByFilename(ctx context.Context, filename string) (*Movie, error) {
	return getMovieByFilename(ctx, db.db, filename)
}

type movieQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func getMovieByFilename(ctx context.Context, queryer movieQueryer, filename string) (*Movie, error) {
	movie, _, err := getMovieAndReviewCandidate(ctx, queryer, filename, false)
	return movie, err
}

func (db *DB) GetMovieAndReviewCandidate(ctx context.Context, filename string) (*Movie, ReviewCandidate, error) {
	movie, raw, err := getMovieAndReviewCandidate(ctx, db.db, filename, true)
	if err != nil || movie == nil || movie.TmdbID != 0 {
		return movie, ReviewCandidate{}, err
	}
	return movie, parseReviewCandidate(raw), nil
}

func getMovieAndReviewCandidate(ctx context.Context, queryer movieQueryer, filename string, includeCandidate bool) (*Movie, sql.NullString, error) {
	query := `SELECT ` + movieSelectColumns
	if includeCandidate {
		query += `, review_candidate`
	}
	query += ` FROM movies WHERE filename = ?`
	row := queryer.QueryRowContext(ctx, query, filename)
	var m Movie
	var raw sql.NullString
	dest := []any{
		&m.ID, &m.Filename, &m.TmdbID, &m.TitleUA, &m.TitleEN, &m.Year,
		&m.Genres, &m.Cast, &m.Plot, &m.PosterURL, &m.LocalPosterPath, &m.MediaType,
		&m.RecognitionSource, &m.RecognitionConfidence, &m.VerificationScore, &m.NeedsReview, &m.ReviewReason,
		&m.VoteAverage, &m.VoteCount,
	}
	if includeCandidate {
		dest = append(dest, &raw)
	}
	err := row.Scan(dest...)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.NullString{}, nil
		}
		return nil, sql.NullString{}, err
	}
	return &m, raw, nil
}

// CleanMissingMovies removes rows whose normalized filename is absent from actualFiles.
func (db *DB) CleanMissingMovies(ctx context.Context, actualFiles []string) (int, error) {
	actualMap := make(map[string]bool)
	for _, f := range actualFiles {
		actualMap[filepath.ToSlash(f)] = true
	}
	rows, err := db.db.QueryContext(ctx, "SELECT filename FROM movies")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var toDelete []string
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var fname string
		if err := rows.Scan(&fname); err != nil {
			return 0, fmt.Errorf("CleanMissingMovies scan failed: %w", err)
		}
		if !actualMap[filepath.ToSlash(fname)] {
			toDelete = append(toDelete, fname)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	deleted, err := db.DeleteMissingMovieKeys(ctx, toDelete)
	return len(deleted), err
}

// ConfirmationEpoch returns the current candidate confirmation sequence number.
func (db *DB) ConfirmationEpoch() uint64 {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	return db.confirmSeq
}

// DeleteMissingMovieKeys removes only the keys selected from a verified scan,
// excluding any key with an active candidate confirmation session.
func (db *DB) DeleteMissingMovieKeys(ctx context.Context, keys []string) ([]string, error) {
	return db.deleteMissingMovieKeys(ctx, keys, 0, false)
}

// DeleteMissingMovieKeysSince removes missing keys while skipping any key with
// an active candidate confirmation or one committed after sinceEpoch.
func (db *DB) DeleteMissingMovieKeysSince(ctx context.Context, keys []string, sinceEpoch uint64) ([]string, error) {
	return db.deleteMissingMovieKeys(ctx, keys, sinceEpoch, true)
}

func (db *DB) deleteMissingMovieKeys(ctx context.Context, keys []string, sinceEpoch uint64, checkEpoch bool) ([]string, error) {
	if len(keys) == 0 {
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.posterMu.Lock()
	defer db.posterMu.Unlock()

	filtered := make([]string, 0, len(keys))
	for _, fname := range keys {
		if db.confirmations[fname] != nil {
			continue
		}
		if checkEpoch && db.confirmedAt[fname] > sinceEpoch {
			continue
		}
		filtered = append(filtered, fname)
	}
	if len(filtered) == 0 {
		return nil, ctx.Err()
	}

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, "DELETE FROM movies WHERE filename = ?")
	if err != nil {
		return nil, err
	}
	defer stmt.Close()

	var deleted []string
	for _, fname := range filtered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result, err := stmt.ExecContext(ctx, fname)
		if err != nil {
			slog.Warn("clean_missing_delete_failed",
				slog.String("file", fname), slog.Any("error", err))
			return nil, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if count > 0 {
			deleted = append(deleted, fname)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, filename := range deleted {
		delete(db.confirmations, filename)
	}
	return deleted, nil
}

// GetRatingCheckedAt returns the last rating-check unix timestamps for
// recognized records that still have zero votes.
func (db *DB) GetRatingCheckedAt(ctx context.Context) (map[string]int64, error) {
	rows, err := db.db.QueryContext(ctx, `SELECT filename, COALESCE(rating_checked_at, 0) FROM movies WHERE COALESCE(tmdb_id, 0) > 0 AND COALESCE(vote_count, 0) = 0 AND COALESCE(rating_checked_at, 0) > 0`)
	if err != nil {
		return nil, fmt.Errorf("GetRatingCheckedAt query failed: %w", err)
	}
	defer rows.Close()
	result := make(map[string]int64)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var filename string
		var checkedAt int64
		if err := rows.Scan(&filename, &checkedAt); err != nil {
			return nil, fmt.Errorf("GetRatingCheckedAt scan failed: %w", err)
		}
		result[filename] = checkedAt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("GetRatingCheckedAt rows iteration failed: %w", err)
	}
	return result, nil
}

// MarkRatingsChecked records checkedAt for recognized records while their
// typed TMDB identity remains unchanged.
func (db *DB) MarkRatingsChecked(ctx context.Context, movies []Movie, checkedAt int64) error {
	if len(movies) == 0 {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `UPDATE movies SET rating_checked_at = ? WHERE filename = ? AND COALESCE(tmdb_id, 0) = ? AND COALESCE(media_type, '') = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, m := range movies {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.Filename == "" || m.TmdbID <= 0 {
			continue
		}
		if _, err := stmt.ExecContext(ctx, checkedAt, m.Filename, m.TmdbID, m.MediaType); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func cleanPosterKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func legacyFlatPosterNames(filename string) (string, string) {
	if filename == "" {
		return "", ""
	}
	flat := strings.NewReplacer("\\", "_", "/", "_").Replace(filename)
	ext := filepath.Ext(flat)
	flatStem := flat[:len(flat)-len(ext)]
	safeName := reLegacyPosterInvalidChars.ReplaceAllString(filepath.Base(flat), "_")
	var stemName, safeFile string
	if flatStem != "" {
		stemName = flatStem + ".jpg"
	}
	if safeName != "" {
		safeFile = safeName + ".jpg"
	}
	return stemName, safeFile
}

func (db *DB) CleanOrphanPosters(ctx context.Context, cfg *config.Config) (int, int, error) {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	allValid, err := db.protectedPosterPaths(ctx, cfg)
	if err != nil {
		return 0, 0, err
	}
	entries, err := os.ReadDir(cfg.PostersDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Stat(cfg.PostersDir); errors.Is(statErr, os.ErrNotExist) {
				return 0, 0, nil
			}
		}
		return 0, 0, err
	}
	checkedCount := 0
	deletedCount := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return checkedCount, deletedCount, err
		}
		if entry.IsDir() || (db.activeConfirmations != 0 && strings.HasPrefix(entry.Name(), ".poster-") && strings.HasSuffix(entry.Name(), ".tmp")) {
			continue
		}
		checkedCount++
		fullPath := filepath.Join(cfg.PostersDir, entry.Name())
		if !allValid[cleanPosterKey(fullPath)] {
			if err := os.Remove(fullPath); err == nil {
				deletedCount++
			} else if !errors.Is(err, os.ErrNotExist) {
				slog.Warn("orphan_poster_remove_failed", slog.Any("error", err))
			}
		}
	}
	return checkedCount, deletedCount, nil
}

func (db *DB) protectedPosterPaths(ctx context.Context, cfg *config.Config) (map[string]bool, error) {
	rows, err := db.db.QueryContext(ctx, "SELECT local_poster_path, filename FROM movies")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	valid := make(map[string]bool)
	for rows.Next() {
		var dbPath sql.NullString
		var filename string
		if err := rows.Scan(&dbPath, &filename); err != nil {
			return nil, err
		}
		if path := cfg.ResolvePosterPath(dbPath.String); path != "" {
			valid[cleanPosterKey(path)] = true
		}
		ext := filepath.Ext(filename)
		stem := filename[:len(filename)-len(ext)]
		valid[cleanPosterKey(filepath.Join(cfg.PostersDir, stem+".jpg"))] = true
		flatStem, safeFlat := legacyFlatPosterNames(filename)
		if flatStem != "" {
			valid[cleanPosterKey(filepath.Join(cfg.PostersDir, flatStem))] = true
		}
		if safeFlat != "" {
			valid[cleanPosterKey(filepath.Join(cfg.PostersDir, safeFlat))] = true
		}
	}
	return valid, rows.Err()
}

func (db *DB) DeleteMovieByFilename(ctx context.Context, filename string) error {
	db.posterMu.Lock()
	defer db.posterMu.Unlock()
	return db.deleteMovieByFilename(ctx, filename)
}

func (db *DB) deleteMovieByFilename(ctx context.Context, filename string) error {
	query := `DELETE FROM movies WHERE filename = ?`
	_, err := db.db.ExecContext(ctx, query, filename)
	if err == nil {
		delete(db.confirmations, filename)
	}
	return err
}

// GetStatsCounts returns the total number of movies and the number of unrecognized movies.
func (db *DB) GetStatsCounts(ctx context.Context) (total, unrec, suspicious int, err error) {
	// Total count
	err = db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM movies").Scan(&total)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("failed to get total count: %w", err)
	}

	// Unrecognized count (tmdb_id = 0 or NULL)
	err = db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM movies WHERE COALESCE(tmdb_id, 0) = 0").Scan(&unrec)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("failed to get unrecognized count: %w", err)
	}
	err = db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM movies WHERE COALESCE(tmdb_id, 0) > 0 AND COALESCE(needs_review, 0) != 0").Scan(&suspicious)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("failed to get suspicious count: %w", err)
	}
	return total, unrec, suspicious, nil
}

// GetMoviesByFilenames returns a map of movies keyed by filename.
func (db *DB) GetMoviesByFilenames(ctx context.Context, filenames []string) (map[string]Movie, error) {
	if len(filenames) == 0 {
		return make(map[string]Movie), nil
	}

	unique := make([]string, 0, len(filenames))
	seen := make(map[string]struct{}, len(filenames))
	for _, fname := range filenames {
		if _, exists := seen[fname]; exists {
			continue
		}
		seen[fname] = struct{}{}
		unique = append(unique, fname)
	}

	if len(unique) > filenameChunkSize {
		slog.Warn("large_filenames_batch", slog.Int("count", len(unique)))
	}

	result := make(map[string]Movie, len(unique))
	for start := 0; start < len(unique); start += filenameChunkSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := start + filenameChunkSize
		if end > len(unique) {
			end = len(unique)
		}

		chunk := unique[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]interface{}, len(chunk))
		for i, fname := range chunk {
			placeholders[i] = "?"
			args[i] = fname
		}

		query := fmt.Sprintf(
			`SELECT `+movieSelectColumns+`
			 FROM movies WHERE filename IN (%s)`,
			strings.Join(placeholders, ","))

		if err := func() error {
			rows, err := db.db.QueryContext(ctx, query, args...)
			if err != nil {
				return fmt.Errorf("GetMoviesByFilenames query failed: %w", err)
			}
			defer rows.Close()

			for rows.Next() {
				var m Movie
				err := rows.Scan(
					&m.ID, &m.Filename, &m.TmdbID, &m.TitleUA, &m.TitleEN, &m.Year,
					&m.Genres, &m.Cast, &m.Plot, &m.PosterURL, &m.LocalPosterPath, &m.MediaType,
					&m.RecognitionSource, &m.RecognitionConfidence, &m.VerificationScore, &m.NeedsReview, &m.ReviewReason,
					&m.VoteAverage, &m.VoteCount,
				)
				if err != nil {
					return fmt.Errorf("GetMoviesByFilenames scan failed: %w", err)
				}
				result[m.Filename] = m
			}

			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}

	return result, nil
}

// SetState зберігає довільне значення у app_state за ключем (upsert).
func (db *DB) SetState(ctx context.Context, key, value string) error {
	_, err := db.db.ExecContext(ctx,
		`INSERT INTO app_state (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value)
	return err
}

// GetState повертає значення з app_state або порожній рядок якщо ключ відсутній.
func (db *DB) GetState(ctx context.Context, key string) string {
	var val string
	_ = db.db.QueryRowContext(ctx,
		`SELECT value FROM app_state WHERE key = ?`, key).Scan(&val)
	return val
}
