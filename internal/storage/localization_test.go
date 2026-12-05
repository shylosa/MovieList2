package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

func TestStage8LocalizationReopensLegacySnapshotAndPreservesReviewHint(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "stage8.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	before := Movie{Filename: "a", TmdbID: 42, MediaType: "movie", TitleUA: "Original", TitleEN: "Original",
		ReviewReason: "manual", NeedsReview: true, RecognitionSource: "manual_id", Year: "2022", VoteCount: 7}
	if err := db.SaveMovie(ctx, before); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal([]any{before.TmdbID, before.MediaType, before.TitleUA, before.TitleEN, before.Plot})
	hint := ReviewCandidate{TMDBID: 43, MediaType: "movie", Title: "Legacy hint"}
	hintJSON, _ := json.Marshal(hint)
	if _, err := db.db.ExecContext(ctx, "UPDATE movies SET localization_fingerprint = ?, review_candidate = ? WHERE filename = ?",
		fmt.Sprintf("%x", sha256.Sum256(data)), string(hintJSON), before.Filename); err != nil {
		t.Fatal(err)
	}
	visited := false
	if err := db.ForEachRecognizedLocalization(ctx, func(filename, _, _ string) error {
		visited = filename == before.Filename
		return nil
	}); err != nil || !visited {
		t.Fatalf("legacy completion hid a candidate: visited=%v err=%v", visited, err)
	}
	current, err := db.GetMovieByFilename(ctx, before.Filename)
	if err != nil || current == nil {
		t.Fatalf("fetch: %v", err)
	}
	after := *current
	after.TitleUA = "Перекладена назва"
	saved, err := db.SaveLocalizationBatch(ctx, []LocalizationWrite{{Before: *current, After: after, Completed: true}})
	if err != nil || len(saved) != 1 || !saved[0] {
		t.Fatalf("localize: %v %v", saved, err)
	}
	repaired := after
	repaired.Plot = "Це новий український опис."
	if err := db.SaveRepairedMovie(ctx, after, repaired); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetMovieByFilename(ctx, before.Filename)
	if err != nil || got == nil || *got != repaired {
		t.Fatalf("repair changed protected fields: movie=%+v err=%v", got, err)
	}
	// A recognized row never exposes B1 to the editor. Check its stored value.
	var storedHint string
	if err := db.db.QueryRowContext(ctx, "SELECT review_candidate FROM movies WHERE filename = ?", before.Filename).Scan(&storedHint); err != nil || storedHint != string(hintJSON) {
		t.Fatalf("localization changed the historical B1 payload: err=%v hint=%q", err, storedHint)
	}
}

func TestLocalizationCompletionPersistsAndInvalidatesChangedSnapshot(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "movies.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	base := Movie{Filename: "original.mkv", TmdbID: 1, MediaType: "movie", TitleUA: "Original", TitleEN: "Original"}
	if err := db.SaveMoviesBatch(ctx, []Movie{base}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkLocalizationCompleted(ctx, base); err != nil {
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
	// Reopening and idempotent schema initialization preserve completion.
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		n := 0
		if err := db.ForEachRecognizedLocalization(ctx, func(string, string, string) error { n++; return nil }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count() != 0 {
		t.Fatal("completed original title retried after restart")
	}
	for _, field := range []string{"title", "original", "plot", "identity", "media_type", "rating"} {
		t.Run(field, func(t *testing.T) {
			if err := db.SaveMoviesBatch(ctx, []Movie{base}); err != nil {
				t.Fatal(err)
			}
			if err := db.MarkLocalizationCompleted(ctx, base); err != nil {
				t.Fatal(err)
			}
			changed := base
			switch field {
			case "title":
				changed.TitleUA = "Changed"
			case "original":
				changed.TitleEN = "Changed"
			case "plot":
				changed.Plot = "New plot"
			case "identity":
				changed.TmdbID = 2
			case "media_type":
				changed.MediaType = "tv"
			case "rating":
				changed.VoteAverage = 8
			}
			if err := db.SaveMoviesBatch(ctx, []Movie{changed}); err != nil {
				t.Fatal(err)
			}
			// A late response for the old snapshot cannot suppress changed text.
			if err := db.MarkLocalizationCompleted(ctx, base); err != nil {
				t.Fatal(err)
			}
			want := 1
			if field == "rating" {
				want = 0
			}
			if got := count(); got != want {
				t.Fatalf("candidates = %d; want %d", got, want)
			}
			// Reset without the non-empty merge semantics of SaveMoviesBatch.
			if _, err := db.db.ExecContext(ctx, `DELETE FROM movies`); err != nil {
				t.Fatal(err)
			}
		})
	}
}
