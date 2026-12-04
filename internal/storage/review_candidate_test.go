package storage

import (
	"context"
	"path/filepath"
	"testing"
)

func TestReviewCandidateMigrationAndLifecycle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "movies.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	const key = "Archive.mkv"
	movie := Movie{Filename: key, NeedsReview: true, ReviewReason: "unresolved", TitleEN: "Archive", Plot: "legacy metadata"}
	if err := db.SaveMovie(ctx, movie); err != nil {
		t.Fatal(err)
	}
	before, err := db.GetMovieByFilename(ctx, key)
	if err != nil || before == nil {
		t.Fatal(before, err)
	}
	if _, err := db.db.ExecContext(ctx, `ALTER TABLE movies DROP COLUMN review_candidate`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for range 2 {
		if err := db.InitSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after, absent, err := db.GetMovieAndReviewCandidate(ctx, key)
	if err != nil || after == nil || *after != *before || absent.Valid() {
		t.Fatalf("migration changed record: before=%+v after=%+v candidate=%+v error=%v", before, after, absent, err)
	}
	for _, raw := range []string{`malformed`, `{"tmdb_id":42,"media_type":"person","title":"Other","year":2024}`, `{"tmdb_id":42,"media_type":"tv","title":" "}`, `{"tmdb_id":42,"media_type":"movie","title":"Other","year":-42}`} {
		if _, err := db.db.ExecContext(ctx, "UPDATE movies SET review_candidate=? WHERE filename=?", raw, key); err != nil {
			t.Fatal(err)
		}
		all, err := db.GetAllMovies(ctx)
		if err != nil || len(all) != 1 || all[0] != *before {
			t.Fatal(all, err)
		}
		got, candidate, err := db.GetMovieAndReviewCandidate(ctx, key)
		if err != nil || got == nil || *got != *before || candidate.Valid() {
			t.Fatal(got, candidate, err)
		}
	}
	old := ReviewCandidate{TMDBID: 10, MediaType: "movie", Title: "First", Year: 2009}
	updated := ReviewCandidate{TMDBID: 10, MediaType: "tv", Title: "Second", Year: 2009}
	assert := func(expected ReviewCandidate) {
		t.Helper()
		_, candidate, err := db.GetMovieAndReviewCandidate(ctx, key)
		if err != nil || candidate != expected {
			t.Fatalf("candidate=%+v expected=%+v err=%v", candidate, expected, err)
		}
	}
	save := func(ctx context.Context, hint ReviewCandidate) error {
		_, err := db.SaveUnconfirmedRecognition(ctx, []Movie{movie}, nil, map[string]ReviewCandidate{key: hint})
		return err
	}
	if err := save(ctx, old); err != nil {
		t.Fatal(err)
	}
	assert(old)
	if err := save(ctx, updated); err != nil {
		t.Fatal(err)
	}
	assert(updated)
	if err := db.SaveMoviesBatch(ctx, []Movie{movie}); err != nil {
		t.Fatal(err)
	}
	assert(updated)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := save(canceled, ReviewCandidate{}); err == nil {
		t.Fatal("cancelled write succeeded")
	}
	assert(updated)
	if _, err := db.db.ExecContext(ctx, `CREATE TABLE test_parent(id INTEGER PRIMARY KEY);
		CREATE TABLE test_child(id INTEGER REFERENCES test_parent(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER test_failure AFTER UPDATE OF review_candidate ON movies
		WHEN new.review_candidate IS NULL BEGIN INSERT INTO test_child VALUES (1); END;`); err != nil {
		t.Fatal(err)
	}
	if err := save(ctx, ReviewCandidate{}); err == nil {
		t.Fatal("deferred constraint did not cause a commit failure")
	}
	assert(updated)
	if _, err := db.db.ExecContext(ctx, `DROP TRIGGER test_failure`); err != nil {
		t.Fatal(err)
	}
	if err := save(ctx, ReviewCandidate{}); err != nil {
		t.Fatal(err)
	}
	assert(ReviewCandidate{})
	if err := save(ctx, updated); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{{Filename: key, TmdbID: 55, MediaType: "movie", RecognitionSource: "tmdb"}}); err != nil {
		t.Fatal(err)
	}
	if err := save(ctx, old); err != nil {
		t.Fatal(err)
	}
	var isNull bool
	if err := db.db.QueryRowContext(ctx, "SELECT review_candidate IS NULL FROM movies WHERE filename=?", key).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("successful recognition and stale commit left a hint: null=%v err=%v", isNull, err)
	}
	// An older executable can assign identity while leaving the new column intact.
	if _, err := db.db.ExecContext(ctx, `UPDATE movies SET review_candidate='{"tmdb_id":10,"media_type":"tv","title":"Legacy","year":2009}' WHERE filename=?`, key); err != nil {
		t.Fatal(err)
	}
	assert(ReviewCandidate{})
	if _, changed, err := db.ConfirmMovieReviewWithChange(ctx, key, 55, "movie"); err != nil || changed {
		t.Fatalf("idempotent confirmation changed review: changed=%v err=%v", changed, err)
	}
	if err := db.db.QueryRowContext(ctx, "SELECT review_candidate IS NULL FROM movies WHERE filename=?", key).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("confirmation left a legacy hint: null=%v err=%v", isNull, err)
	}
	if err := db.DeleteMovieByFilename(ctx, key); err != nil {
		t.Fatal(err)
	}
	if got, candidate, err := db.GetMovieAndReviewCandidate(ctx, key); err != nil || got != nil || candidate.Valid() {
		t.Fatal(got, candidate, err)
	}
}
