package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
