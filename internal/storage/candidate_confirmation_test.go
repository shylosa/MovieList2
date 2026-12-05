package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"movielist-app/internal/config"
)

func TestStage102CandidatePosterRejectedPublication(t *testing.T) {
	for _, scenario := range []string{"sqlite_error", "guard_miss", "cancelled", "name_collision"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			db, err := New(filepath.Join(dir, "movies.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := t.Context()
			if err := db.InitSchema(ctx); err != nil {
				t.Fatal(err)
			}
			posters := filepath.Join(dir, "posters")
			if err := os.Mkdir(posters, 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{BaseDir: dir, PostersDir: posters}
			oldPoster := filepath.Join(posters, "previous.jpg")
			if err := os.WriteFile(oldPoster, []byte("previous"), 0o600); err != nil {
				t.Fatal(err)
			}
			ref := cfg.PosterReference(oldPoster)
			confirmation, err := db.SaveCandidateConfirmation(ctx, Movie{Filename: "Example.mkv", TmdbID: 42,
				MediaType: "movie", PosterURL: "https://image.tmdb.org/original.jpg", LocalPosterPath: ref})
			if err != nil {
				t.Fatal(err)
			}
			defer db.FinishCandidateConfirmation(confirmation)
			staged := filepath.Join(posters, ".poster-fixture.tmp")
			final := strings.TrimSuffix(staged, ".tmp") + ".jpg"
			if err := os.WriteFile(staged, []byte("replacement"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "sqlite_error":
				_, err = db.db.ExecContext(ctx, `CREATE TEMP TRIGGER reject_poster BEFORE UPDATE OF local_poster_path ON movies
					BEGIN SELECT RAISE(ABORT, 'fixture rejects update'); END`)
			case "guard_miss":
				_, err = db.db.ExecContext(ctx, "UPDATE movies SET poster_url = 'new origin' WHERE filename = 'Example.mkv'")
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "name_collision":
				err = os.WriteFile(final, []byte("already there"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			saved, err := db.PublishCandidatePoster(ctx, cfg, confirmation, staged)
			if saved || (err == nil) != (scenario == "guard_miss") || scenario == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("expected rejected publication: saved=%t err=%v", saved, err)
			}
			movie, err := db.GetMovieByFilename(t.Context(), "Example.mkv")
			old, readErr := os.ReadFile(oldPoster)
			if err != nil || movie == nil || movie.LocalPosterPath != ref || readErr != nil || string(old) != "previous" {
				t.Fatalf("previous poster changed: movie=%+v data=%q err=%v/%v", movie, old, err, readErr)
			}
			data, readErr := os.ReadFile(final)
			if scenario == "name_collision" {
				if readErr != nil || string(data) != "already there" {
					t.Fatalf("replaced a file with the same name: %q, %v", data, readErr)
				}
			} else if !os.IsNotExist(readErr) {
				t.Fatalf("uncommitted file published: %v", readErr)
			}
		})
	}
}

func TestStage102DeletePreservesSharedLegacyPoster(t *testing.T) {
	dir := t.TempDir()
	db, err := New(filepath.Join(dir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{BaseDir: dir, PostersDir: dir}
	poster := filepath.Join(dir, "shared.jpg")
	if err := os.WriteFile(poster, []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(ctx, []Movie{
		{Filename: "One.mkv", LocalPosterPath: cfg.PosterReference(poster)},
		{Filename: "Two.mkv", LocalPosterPath: poster},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteMovieWithPoster(ctx, cfg, "One.mkv"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(poster); err != nil {
		t.Fatal("deleting one reference removed the shared poster")
	}
	if _, err := db.DeleteMovieWithPoster(ctx, cfg, "Two.mkv"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(poster); !os.IsNotExist(err) {
		t.Fatalf("poster stayed after the last reference was deleted: %v", err)
	}
}
