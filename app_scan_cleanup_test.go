package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"movielist-app/internal/scanner"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
)

func TestRunScanReportsAuthorizationFailureOnce(t *testing.T) {
	for _, tc := range []struct {
		status int
		reason string
	}{
		{http.StatusUnauthorized, "TMDB відхилив авторизацію"},
		{http.StatusForbidden, "TMDB заборонив доступ"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			a, dir := newTestAppDB(t, nil)
			a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "Movie.2024.mkv"), []byte("video"), 0o644); err != nil {
				t.Fatal(err)
			}
			a.tmdbClient = tmdb.NewClient(a.cfg)
			t.Cleanup(a.tmdbClient.Close)
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: http.NoBody, Request: r}, nil
			}))
			var finished [][]interface{}
			a.eventEmitter = func(_ context.Context, event string, data ...interface{}) {
				if event == "scan-finished" {
					finished = append(finished, data)
				}
				if event == "log-message" {
					if msg, ok := data[0].(string); ok && strings.Contains(msg, tc.reason) {
						t.Errorf("duplicate authorization message in activity log: %q", msg)
					}
				}
			}
			a.RunScan()
			a.wg.Wait()
			if len(finished) != 1 || len(finished[0]) != 2 || finished[0][1] != "scan_incomplete" ||
				!strings.Contains(finished[0][0].(string), tc.reason) {
				t.Fatalf("scan finish payload: %v", finished)
			}
			if got := a.db.GetState(t.Context(), "last_scan_at"); got != "" {
				t.Fatalf("last_scan_at = %q", got)
			}
		})
	}
}

func TestScanCleanupMatchesNestedDuplicateAndUnknownSources(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	primary := filepath.Join(dir, "Movies")
	nested := filepath.Join(primary, "Archive")
	similar := filepath.Join(dir, "MoviesOld")
	previous := filepath.Join(dir, "Moved")
	a.cfg.MediaFolderPath = primary
	a.cfg.MediaFolders = []string{primary, nested, similar, similar, previous}
	a.cfg.MediaSources = []string{previous}
	keys := []string{
		a.getFileIdentifier(filepath.Join(nested, "Held.mkv")),
		a.getFileIdentifier(filepath.Join(similar, "Missing.mkv")),
		a.getFileIdentifier(filepath.Join(previous, "Moved.mkv")),
	}
	a.cfg.MediaFolders = a.cfg.MediaFolders[:4]
	for _, root := range a.cfg.MediaFolders {
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rows := make([]storage.Movie, 0, len(keys))
	for i, key := range keys {
		rows = append(rows, storage.Movie{Filename: key, TmdbID: i + 100, TitleUA: "Збережений запис", MediaType: "movie", VoteCount: 1})
	}
	for _, root := range []string{primary, similar} {
		path := filepath.Join(root, "Present.mkv")
		if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, storage.Movie{Filename: a.getFileIdentifier(path), TmdbID: 200, TitleUA: "Наявний запис", MediaType: "movie", VoteCount: 1})
	}
	if err := a.db.SaveMoviesBatch(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	finished := captureScanFinishedMessages(a)
	a.RunScan()
	a.wg.Wait()
	assertMovieFieldsPreserved(t, a, rows[0])
	assertMovieFieldsPreserved(t, a, rows[2])
	if row, err := a.db.GetMovieByFilename(t.Context(), rows[1].Filename); row != nil || err != nil {
		t.Fatalf("absent file in MoviesOld: row=%+v err=%v", row, err)
	}
	if messages := finished(); len(messages) != 1 || !strings.Contains(messages[0], "Очищення пропущено") {
		t.Fatalf("finish messages: %v", messages)
	}
}

func TestScanCleanupSkipsIncompleteSourceSnapshot(t *testing.T) {
	for _, mode := range []string{"unavailable", "permission", "stop"} {
		t.Run(mode, func(t *testing.T) {
			a, dir := newTestAppDB(t, nil)
			first, poster := f1SeedLibrary(t, a, dir)
			second := filepath.Join(dir, "unavailable")
			a.cfg.MediaFolders = []string{first, second}
			video := filepath.Join(first, "Present.mkv")
			if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
				t.Fatal(err)
			}
			persisted, err := a.db.GetAllMovies(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			entered := make(chan struct{})
			switch mode {
			case "unavailable":
				_, _, sources, err := scanner.NewScanner(a.cfg).GetDiskSnapshot(t.Context())
				if !errors.Is(err, os.ErrNotExist) || len(sources) != 2 ||
					sources[0].State != scanner.SourceNonempty || sources[0].Files != 1 ||
					sources[1].State != scanner.SourceUnavailable {
					t.Fatalf("source observations = %+v, err = %v", sources, err)
				}
			case "permission":
				a.diskFileScanner = func(context.Context) ([]string, error) {
					return []string{video}, &os.PathError{Op: "readdir", Path: second, Err: os.ErrPermission}
				}
			case "stop":
				a.diskFileScanner = func(ctx context.Context) ([]string, error) {
					close(entered)
					<-ctx.Done()
					return []string{video}, ctx.Err()
				}
			}
			finished := captureScanFinishedMessages(a)
			a.RunScan()
			if mode == "stop" {
				<-entered
				a.StopScan()
			}
			a.wg.Wait()
			for _, row := range persisted {
				assertMovieFieldsPreserved(t, a, row)
			}
			if _, err := os.Stat(poster); err != nil {
				t.Fatal(err)
			}
			if messages := finished(); len(messages) != 1 || strings.Contains(messages[0], "Змін не знайдено") {
				t.Fatalf("finish messages: %v", messages)
			}
			if last := a.db.GetState(t.Context(), "last_scan_at"); last != "" {
				t.Fatalf("last_scan_at advanced: %s", last)
			}
		})
	}
}

func TestFilterUnprocessedWindowsCaseAndNamespaceSymmetry(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	mediaDir := filepath.Join(dir, "Media")
	otherDir := filepath.Join(dir, "Extra")
	a.cfg.MediaFolderPath = mediaDir
	a.cfg.MediaFolders = []string{mediaDir, otherDir}

	// Build a namespaced key for a file inside otherDir while also testing a
	// second namespace/case mismatch in mediaDir.
	otherFile := filepath.Join(otherDir, "Show", "Episode.mkv")
	otherKey := a.cfg.MediaIdentifier(otherFile)
	mediaFileLower := filepath.Join(mediaDir, "series", "episode01.mkv")
	unresolvedFile := filepath.Join(mediaDir, "Unresolved.mkv")

	movies := []storage.Movie{
		{Filename: "Series/Episode01.mkv", TmdbID: 101, MediaType: "tv"},
		{Filename: otherKey, TmdbID: 202, MediaType: "tv"},
		{Filename: "Unresolved.mkv", TmdbID: 0},
	}

	// Same physical path via otherDir (exact key match) and unresolved file.
	diskPaths := []string{otherFile, unresolvedFile}
	if runtime.GOOS == "windows" {
		// Case difference on Windows must be treated as already recognized.
		diskPaths = append(diskPaths, mediaFileLower)
	} else {
		diskPaths = append(diskPaths, filepath.Join(mediaDir, "Series", "Episode01.mkv"))
	}

	got := a.filterUnrecognizedPaths(diskPaths, movies)
	if len(got) != 1 || got[0] != unresolvedFile {
		t.Fatalf("filterUnrecognizedPaths() = %v, want [%s]", got, unresolvedFile)
	}

	// Namespace symmetry: a stored source:<sha256>/Movie.mkv key whose root is
	// also the primary media folder must match the legacy path without duplicating.
	primaryVideo := filepath.Join(mediaDir, "LegacyVsSource.mkv")
	a.cfg.MediaFolderPath = ""
	namespacedKey := a.cfg.MediaIdentifier(primaryVideo)
	a.cfg.MediaFolderPath = mediaDir
	if !strings.HasPrefix(namespacedKey, "source:") {
		t.Fatalf("expected namespaced key, got %q", namespacedKey)
	}
	got = a.filterUnrecognizedPaths([]string{primaryVideo}, []storage.Movie{
		{Filename: namespacedKey, TmdbID: 303, MediaType: "movie"},
	})
	if len(got) != 0 {
		t.Fatalf("filterUnrecognizedPaths(namespace symmetry) = %v, want empty", got)
	}
}

func TestScanCleanupPreservesOldMediaFolderAfterSetMediaFolder(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	oldDir := filepath.Join(dir, "OldRoot")
	newDir := filepath.Join(dir, "NewRoot")
	postersDir := filepath.Join(dir, "posters")
	for _, d := range []string{oldDir, newDir, postersDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a.cfg.BaseDir = dir
	a.cfg.MediaFolderPath = oldDir
	a.cfg.PostersDir = postersDir

	legacyMovie := storage.Movie{
		Filename:  "LegacyFilm.mkv",
		TmdbID:    1001,
		MediaType: "movie",
		TitleUA:   "Старий фільм",
		TitleEN:   "Legacy Film",
		VoteCount: 10,
	}
	if err := a.db.SaveMovie(t.Context(), legacyMovie); err != nil {
		t.Fatal(err)
	}

	if _, err := a.setMediaFolder(newDir); err != nil {
		t.Fatalf("setMediaFolder() error = %v", err)
	}
	if a.cfg.MediaFolderPath != oldDir {
		t.Fatalf("legacy anchor lost: MediaFolderPath = %q, want %q", a.cfg.MediaFolderPath, oldDir)
	}
	if len(a.cfg.MediaFolders) != 1 || a.cfg.MediaFolders[0] != newDir {
		t.Fatalf("MediaFolders = %v, want [%s]", a.cfg.MediaFolders, newDir)
	}
	hasOld, hasNew := false, false
	for _, src := range a.cfg.MediaSources {
		if strings.EqualFold(src, oldDir) {
			hasOld = true
		}
		if strings.EqualFold(src, newDir) {
			hasNew = true
		}
	}
	if !hasOld || !hasNew {
		t.Fatalf("MediaSources = %v, want both %q and %q", a.cfg.MediaSources, oldDir, newDir)
	}

	// Put a recognized file in newDir and run a scan; LegacyFilm.mkv from oldDir must survive.
	newVideo := filepath.Join(newDir, "NewFilm.mkv")
	if err := os.WriteFile(newVideo, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	newKey := a.getFileIdentifier(newVideo)
	if err := a.db.SaveMovie(t.Context(), storage.Movie{
		Filename:  newKey,
		TmdbID:    2002,
		MediaType: "movie",
		TitleUA:   "Новий фільм",
		TitleEN:   "New Film",
		VoteCount: 20,
	}); err != nil {
		t.Fatal(err)
	}

	a.RunScan()
	a.wg.Wait()

	assertMovieFieldsPreserved(t, a, legacyMovie)
}

func TestScanCleanupExcludesConfirmTMDBCandidateKeys(t *testing.T) {
	for _, mode := range []string{"active_confirmation", "completed_during_scan"} {
		t.Run(mode, func(t *testing.T) {
			a, dir := newTestAppDB(t, nil)
			mediaDir := filepath.Join(dir, "media")
			postersDir := filepath.Join(dir, "posters")
			for _, d := range []string{mediaDir, postersDir} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			a.cfg.BaseDir = dir
			a.cfg.MediaFolderPath = mediaDir
			a.cfg.PostersDir = postersDir
			a.cfg.TMDBAPIKey = "test-key"

			presentFile := filepath.Join(mediaDir, "Present.mkv")
			if err := os.WriteFile(presentFile, []byte("video"), 0o644); err != nil {
				t.Fatal(err)
			}
			// Seed Present.mkv (with VoteCount: 0 so backfill hits TMDB and gives us a deterministic pause point),
			// Ghost.mkv (absent from disk -> placed into cleanup.missing), and TrulyGone.mkv (also missing -> should be deleted).
			if err := a.db.SaveMoviesBatch(t.Context(), []storage.Movie{
				{Filename: "Present.mkv", TmdbID: 100, MediaType: "movie", TitleUA: "Наявний", VoteCount: 0},
				{Filename: "Ghost.mkv", TmdbID: 0, TitleUA: "Ghost.mkv"},
				{Filename: "TrulyGone.mkv", TmdbID: 0, TitleUA: "TrulyGone.mkv"},
			}); err != nil {
				t.Fatal(err)
			}

			backfillEntered := make(chan struct{})
			backfillRelease := make(chan struct{})
			var once sync.Once
			posterRelease := make(chan struct{})
			unblockPoster := sync.OnceFunc(func() { close(posterRelease) })

			a.tmdbClient = tmdb.NewClient(a.cfg)
			t.Cleanup(func() { unblockPoster(); a.tmdbClient.Close() })
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/3/movie/100") {
					once.Do(func() { close(backfillEntered) })
					<-backfillRelease
					return fixtureResponse(`{"id":100,"title":"Present","original_title":"Present","vote_average":7.0,"vote_count":50}`)
				}
				if strings.HasPrefix(r.URL.Path, "/3/movie/777") {
					poster := ""
					if mode == "active_confirmation" {
						poster = "/ghost.jpg"
					}
					return confirmFixtureDetails(r, "Привид", "Український опис фільму.", poster)
				}
				if strings.HasPrefix(r.URL.Path, "/t/p/") {
					<-posterRelease
					return fixtureResponse("poster-bytes")
				}
				return fixtureResponse(`{"results":[]}`)
			}))

			scanFinished := make(chan struct{}, 1)
			a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
				if name == "scan-finished" {
					select {
					case scanFinished <- struct{}{}:
					default:
					}
				}
			}

			a.RunScan()
			<-backfillEntered

			// Confirm Ghost.mkv AFTER planScanCleanup already added it to cleanup.missing.
			if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{
				Filename:  "Ghost.mkv",
				TMDBID:    777,
				MediaType: "movie",
			}); err != nil {
				close(backfillRelease)
				t.Fatalf("ConfirmTMDBCandidate() error = %v", err)
			}

			close(backfillRelease)
			<-scanFinished
			unblockPoster()
			a.wg.Wait()

			kept, err := a.db.GetMovieByFilename(t.Context(), "Ghost.mkv")
			if err != nil || kept == nil || kept.TmdbID != 777 {
				t.Fatalf("confirmed movie Ghost.mkv was deleted by scan cleanup: movie=%+v err=%v", kept, err)
			}
			gone, err := a.db.GetMovieByFilename(t.Context(), "TrulyGone.mkv")
			if err != nil || gone != nil {
				t.Fatalf("unconfirmed missing movie TrulyGone.mkv was not deleted: movie=%+v err=%v", gone, err)
			}
		})
	}
}
