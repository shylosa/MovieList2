package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

// Mounted through Go overlay. The only app.go instrumentation is three
// blocking observations at existing boundaries in ConfirmTMDBCandidate.
var stage101BeforeAdd func()
var stage101AfterDownload func(string, error)
var stage101AfterRead func(storage.Movie)

const stage101File = "Synthetic.2024.mkv"

func stage101Wait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(8 * time.Second):
		t.Fatal("barrier not reached")
		var zero T
		return zero
	}
}

func stage101PosterApp(t *testing.T) *App {
	t.Helper()
	a, dir := newTestAppDB(t, nil)
	a.ctx = t.Context()
	a.cfg.BaseDir, a.cfg.MediaFolderPath = dir, dir
	a.cfg.PostersDir = filepath.Join(dir, "posters")
	if err := os.Mkdir(a.cfg.PostersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a.cfg.TMDBAPIKey = "synthetic"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	var movieCalls int
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/t/p/w500/a.jpg":
			body = "synthetic poster"
		case "/3/movie/42", "/3/movie/43":
			id := strings.TrimPrefix(req.URL.Path, "/3/movie/")
			poster, label := "", "New title"
			if id == "42" {
				movieCalls++
				if movieCalls == 1 {
					poster, label = "/a.jpg", "Old title"
				}
			}
			body = fmt.Sprintf(`{"id":%s,"title":%q,"original_title":%q,"release_date":"2024-01-01","overview":"Це український опис зі словами і літерами ї та є.","runtime":110,"vote_count":10,"poster_path":%q,"credits":{"cast":[]}}`, id, label, label, poster)
		case "/3/tv/42":
			body = `{"id":42,"name":"Синтетичний серіал","original_name":"New series","first_air_date":"2024-01-01","overview":"Це український опис зі словами і літерами ї та є.","vote_count":10,"credits":{"cast":[]}}`
		default:
			return nil, fmt.Errorf("unexpected mock endpoint %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	return a
}

func stage101Confirm(a *App, kind string, id int) error {
	return a.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: stage101File, TMDBID: id, MediaType: kind})
}

func stage101Row(t *testing.T, a *App) *storage.Movie {
	t.Helper()
	m, err := a.db.GetMovieByFilename(a.ctx, stage101File)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestStage101PosterCleanup(t *testing.T) {
	for _, cleanup := range []bool{true, false} {
		t.Run(fmt.Sprintf("cleanup_%t", cleanup), func(t *testing.T) {
			a := stage101PosterApp(t)
			if err := os.WriteFile(filepath.Join(a.cfg.MediaFolderPath, stage101File), []byte("video"), 0o644); err != nil {
				t.Fatal(err)
			}
			arrived, release := make(chan string, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			stage101AfterDownload = func(path string, err error) { arrived <- path; <-release }
			defer func() { unblock(); a.wg.Wait(); stage101AfterDownload = nil }()
			if err := stage101Confirm(a, "movie", 42); err != nil {
				t.Fatal(err)
			}
			path := stage101Wait(t, arrived)
			if path == "" || stage101Row(t, a).LocalPosterPath != "" {
				t.Fatal("expected a downloaded poster without a DB reference")
			}
			physical := a.cfg.ResolvePosterPath(path)
			if _, err := os.Stat(physical); err != nil {
				t.Fatal(err)
			}
			if cleanup {
				finished := make(chan struct{}, 1)
				a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
					if name == "scan-finished" {
						finished <- struct{}{}
					}
				}
				a.RunScan()
				stage101Wait(t, finished)
				if _, err := os.Stat(physical); !os.IsNotExist(err) {
					t.Fatalf("scan cleanup did not remove the unreferenced poster: %v", err)
				}
			}
			unblock()
			a.wg.Wait()
			if got := stage101Row(t, a).LocalPosterPath; got != path {
				t.Fatalf("persisted path = %q, want %q", got, path)
			}
			_, err := os.Stat(physical)
			if (cleanup && !os.IsNotExist(err)) || (!cleanup && err != nil) {
				t.Fatal(err)
			}
			t.Logf("poster existed before cleanup; DB path persisted; missing on disk=%t", os.IsNotExist(err))
		})
	}
}

func TestStage101StaleSnapshot(t *testing.T) {
	for _, test := range []string{"type_same_id", "new_id", "review", "metadata", "delete", "repeat_same_id"} {
		t.Run(test, func(t *testing.T) {
			a := stage101PosterApp(t)
			if test == "review" {
				stage101AfterDownload = func(string, error) {
					old, err := a.db.GetMovieByFilename(a.ctx, stage101File)
					if err != nil || old == nil {
						t.Error("missing review seed")
						return
					}
					old.NeedsReview, old.ReviewReason = true, "audit_review"
					if err := a.db.SaveMovie(a.ctx, *old); err != nil {
						t.Error(err)
					}
				}
			}
			arrived, release := make(chan storage.Movie, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			stage101AfterRead = func(m storage.Movie) { arrived <- m; <-release }
			defer func() { unblock(); a.wg.Wait(); stage101AfterRead, stage101AfterDownload = nil, nil }()
			if err := stage101Confirm(a, "movie", 42); err != nil {
				t.Fatal(err)
			}
			old := stage101Wait(t, arrived)
			var err error
			switch test {
			case "type_same_id":
				err = stage101Confirm(a, "tv", 42)
			case "new_id":
				err = stage101Confirm(a, "movie", 43)
			case "repeat_same_id":
				err = stage101Confirm(a, "movie", 42)
			case "review":
				_, err = a.ConfirmMovieReview(stage101File, 42, "movie")
			case "metadata":
				patch := old
				patch.TitleUA, patch.Plot = "Новіша назва", "Новіший опис"
				var saved []bool
				saved, err = a.db.SaveLocalizationBatch(a.ctx, []storage.LocalizationWrite{{Before: old, After: patch, Completed: true}})
				if err == nil && (len(saved) != 1 || !saved[0]) {
					t.Fatal("localization CAS did not write the newer text")
				}
			case "delete":
				err = a.DeleteMovie(stage101File)
			}
			if err != nil {
				t.Fatal(err)
			}
			newer := stage101Row(t, a)
			if test == "delete" {
				if newer != nil {
					t.Fatal("delete not visible")
				}
			} else if newer == nil || *newer == old {
				t.Fatal("no intervening change")
			}
			unblock()
			a.wg.Wait()
			got := stage101Row(t, a)
			if got == nil || got.LocalPosterPath == "" || got.TmdbID != old.TmdbID || got.MediaType != old.MediaType || got.NeedsReview != old.NeedsReview || got.TitleUA != old.TitleUA || got.Plot != old.Plot {
				t.Fatalf("stale snapshot witness changed: %+v", got)
			}
			t.Logf("intervening change %s was reverted; final %s:%d review=%t", test, got.MediaType, got.TmdbID, got.NeedsReview)
		})
	}
}

func TestStage101ShutdownBeforeAdd(t *testing.T) {
	a := stage101PosterApp(t)
	arrived, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	stage101BeforeAdd = func() { close(arrived); <-release }
	returned, joined := make(chan error, 1), make(chan struct{})
	events := make(chan string, 1)
	a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
		if name == "movie-updated" {
			events <- name
		}
	}
	go func() { returned <- stage101Confirm(a, "movie", 42); close(joined) }()
	defer func() { unblock(); <-joined; a.wg.Wait(); stage101BeforeAdd = nil }()
	stage101Wait(t, arrived)
	if m := stage101Row(t, a); m == nil || m.TmdbID != 42 {
		t.Fatal("foreground commit missing")
	}
	a.shutdown(a.ctx)
	if _, err := a.db.GetAllMovies(a.ctx); err == nil || a.ctx.Err() != nil {
		t.Fatal("expected closed DB and uncanceled app context")
	}
	unblock()
	if err := stage101Wait(t, returned); err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()
	stage101Wait(t, events)
	t.Log("shutdown returned and closed SQLite before Add; late worker emitted movie-updated")
}

func TestStage101IdentityChangesBeforeRead(t *testing.T) {
	a := stage101PosterApp(t)
	arrived, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	stage101AfterDownload = func(string, error) { close(arrived); <-release }
	defer func() { unblock(); a.wg.Wait(); stage101AfterDownload = nil }()
	if err := stage101Confirm(a, "movie", 42); err != nil {
		t.Fatal(err)
	}
	stage101Wait(t, arrived)
	if err := stage101Confirm(a, "movie", 43); err != nil {
		t.Fatal(err)
	}
	unblock()
	a.wg.Wait()
	if m := stage101Row(t, a); m == nil || m.TmdbID != 43 || m.LocalPosterPath != "" {
		t.Fatalf("read guard failed: %+v", m)
	}
	t.Log("guard preserved movie:43 when identity changed before the read")
}

func TestStage101ShutdownRegisteredJob(t *testing.T) {
	a := stage101PosterApp(t)
	appCtx, cancelApp := context.WithCancel(a.ctx)
	defer cancelApp()
	a.ctx = appCtx
	scanCtx, cancelScan := context.WithCancel(t.Context())
	defer cancelScan()
	a.scanCancel = cancelScan
	arrived, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	stage101AfterDownload = func(string, error) { close(arrived); <-release }
	defer func() { unblock(); a.wg.Wait(); stage101AfterDownload = nil }()
	events := make(chan string, 1)
	a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
		if name == "movie-updated" {
			events <- name
		}
	}
	if err := stage101Confirm(a, "movie", 42); err != nil {
		t.Fatal(err)
	}
	stage101Wait(t, arrived)
	shutdown := make(chan struct{})
	go func() { a.shutdown(appCtx); close(shutdown) }()
	stage101Wait(t, scanCtx.Done())
	if appCtx.Err() != nil || stage101Row(t, a) == nil {
		t.Fatal("shutdown should leave the App context and DB usable while the job is registered")
	}
	cancelApp()
	unblock()
	stage101Wait(t, shutdown)
	if _, err := a.db.GetAllMovies(t.Context()); err == nil {
		t.Fatal("database remained open")
	}
	select {
	case <-events:
		t.Fatal("canceled application context emitted movie-updated")
	default:
	}
	t.Log("shutdown canceled scan, waited for registered confirm, and closed DB; app-context cancel suppressed the late event")
}

func TestStage101MalformedKeySurfaces(t *testing.T) {
	const marker = "STAGE101_SYNTHETIC_KEY"
	a, dir := newTestAppDB(t, nil)
	a.ctx = t.Context()
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, dir
	a.cfg.TMDBAPIKey = marker + "\nrest"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	a.tmdbClient.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("invalid request reached transport")
		return nil, fmt.Errorf("unexpected transport")
	}))
	previousLogger, previousWriter := slog.Default(), log.Writer()
	utils.InitLogger(dir, utils.BuildMetadata{})
	utils.SetLogSecrets(a.cfg.TMDBAPIKey)
	t.Cleanup(func() {
		utils.CloseLogger()
		utils.SetLogSecrets()
		slog.SetDefault(previousLogger)
		log.SetOutput(previousWriter)
	})
	var frontend []string
	a.eventEmitter = func(_ context.Context, name string, args ...interface{}) {
		if name == "log-message" {
			frontend = append(frontend, fmt.Sprint(args...))
		}
	}
	a.recognizeAutomaticScan(a.ctx, []string{filepath.Join(dir, stage101File)})
	data, err := os.ReadFile(filepath.Join(dir, "app.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "tmdb_request_attempt_failed") || strings.Contains(string(data), marker) {
		t.Fatal("expected JSONL attempt diagnostic with no key marker")
	}
	if !strings.Contains(strings.Join(frontend, "\n"), marker) {
		t.Fatal("expected raw construction error on log-message event")
	}
	t.Log("invalid URL before transport; synthetic key present in frontend log-message, absent from JSONL")
}
