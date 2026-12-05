package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

const confirmFixtureFile = "Synthetic.2024.mkv"

func waitConfirmFixture[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(10 * time.Second):
		t.Fatal("confirm barrier not reached")
		var zero T
		return zero
	}
}

func newConfirmFixture(t *testing.T, transport roundTripFunc) *App {
	t.Helper()
	a, dir := newTestAppDB(t, nil)
	a.cfg.BaseDir, a.cfg.MediaFolderPath = dir, dir
	a.cfg.PostersDir = filepath.Join(dir, "posters")
	a.cfg.TMDBAPIKey = "fixture"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	a.tmdbClient.SetTransport(transport)
	t.Cleanup(a.tmdbClient.Close)
	return a
}

func confirmFixtureDetails(req *http.Request, title, plot, poster string) (*http.Response, error) {
	parts := strings.Split(req.URL.Path, "/")
	if len(parts) != 4 || parts[1] != "3" || (parts[2] != "movie" && parts[2] != "tv") {
		return nil, fmt.Errorf("unexpected fake endpoint %s", req.URL.Path)
	}
	var payload string
	if parts[2] == "movie" {
		payload = fmt.Sprintf(`{"id":%s,"title":%q,"original_title":"Original","release_date":"2024-01-01","overview":%q,"poster_path":%q,"vote_count":8}`,
			parts[3], title, plot, poster)
	} else {
		payload = fmt.Sprintf(`{"id":%s,"name":%q,"original_name":"Original","first_air_date":"2024-01-01","overview":%q,"poster_path":%q,"vote_count":8}`,
			parts[3], title, plot, poster)
	}
	return fixtureResponse(payload)
}

func confirmFixture(t *testing.T, a *App, kind string, id int) {
	t.Helper()
	if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: confirmFixtureFile, TMDBID: id, MediaType: kind}); err != nil {
		t.Fatal(err)
	}
}

func readConfirmFixture(t *testing.T, a *App) *storage.Movie {
	t.Helper()
	row, err := a.db.GetMovieByFilename(a.ctx, confirmFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

type pausedPoster struct {
	io.Reader
	arrived chan struct{}
	release chan struct{}
}

func (p *pausedPoster) Read(buf []byte) (int, error) {
	if p.Reader == nil {
		p.Reader = strings.NewReader("old poster")
		return p.Reader.Read(buf)
	}
	close(p.arrived)
	<-p.release
	return 0, io.EOF
}

func TestStage102ConfirmStaleSnapshot(t *testing.T) {
	for _, scenario := range []string{
		"type_same_id", "new_id", "review", "metadata", "delete", "repeat_same_id",
		"new_poster_url", "delete_recreate", "poster_origin_aba", "cleanup",
	} {
		t.Run(scenario, func(t *testing.T) {
			body := &pausedPoster{arrived: make(chan struct{}), release: make(chan struct{})}
			unblock := sync.OnceFunc(func() { close(body.release) })
			var phase atomic.Int32
			var posters atomic.Int32
			a := newConfirmFixture(t, func(req *http.Request) (*http.Response, error) {
				if strings.HasPrefix(req.URL.Path, "/t/p/") {
					if posters.Add(1) == 1 {
						return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
					}
					return fixtureResponse("new poster")
				}
				if phase.Load() == 0 {
					return confirmFixtureDetails(req, "Початкова назва фільму", "Початковий опис зі словами ї та є.", "/a.jpg")
				}
				poster := "/a.jpg"
				if scenario == "new_poster_url" {
					poster = "/b.jpg"
				}
				return confirmFixtureDetails(req, "Новіша назва фільму", "Новіший опис зі словами ї та є.", poster)
			})
			updates := make(chan struct{}, 2)
			scanned := make(chan struct{}, 1)
			a.eventEmitter = func(_ context.Context, event string, _ ...interface{}) {
				switch event {
				case "movie-updated":
					updates <- struct{}{}
				case "scan-finished":
					scanned <- struct{}{}
				}
			}
			defer func() { unblock(); a.wg.Wait() }()
			confirmFixture(t, a, "movie", 42)
			waitConfirmFixture(t, body.arrived)
			old := *readConfirmFixture(t, a)
			phase.Store(1)

			switch scenario {
			case "type_same_id", "new_id", "repeat_same_id", "new_poster_url":
				kind, id := "movie", 42
				if scenario == "type_same_id" {
					kind = "tv"
				}
				if scenario == "new_id" {
					id = 43
				}
				confirmFixture(t, a, kind, id)
				waitConfirmFixture(t, updates)
			case "review":
				old.NeedsReview, old.ReviewReason = true, "fixture_review"
				if err := a.db.SaveMovie(a.ctx, old); err != nil {
					t.Fatal(err)
				}
				if _, err := a.ConfirmMovieReview(old.Filename, 42, "movie"); err != nil {
					t.Fatal(err)
				}
			case "metadata":
				newer := old
				newer.TitleUA, newer.Plot = "Виправлено редактором", "Відредагований опис"
				saved, err := a.db.SaveLocalizationBatch(a.ctx, []storage.LocalizationWrite{
					{Before: old, After: newer, Completed: true},
				})
				if err != nil || len(saved) != 1 || !saved[0] {
					t.Fatalf("newer metadata: saved=%v err=%v", saved, err)
				}
			case "delete", "delete_recreate":
				if err := a.DeleteMovie(old.Filename); err != nil {
					t.Fatal(err)
				}
				if scenario == "delete_recreate" {
					if err := a.db.SaveMovie(a.ctx, old); err != nil {
						t.Fatal(err)
					}
				}
			case "poster_origin_aba":
				different := old
				different.PosterURL = "https://image.tmdb.org/other.jpg"
				for _, movie := range []storage.Movie{different, old} {
					if err := a.db.SaveMovie(a.ctx, movie); err != nil {
						t.Fatal(err)
					}
				}
			case "cleanup":
				orphan := filepath.Join(a.cfg.PostersDir, "orphan.jpg")
				if err := os.WriteFile(orphan, []byte("orphan"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(a.cfg.MediaFolderPath, confirmFixtureFile), []byte("video"), 0o600); err != nil {
					t.Fatal(err)
				}
				a.RunScan()
				waitConfirmFixture(t, scanned)
				if _, err := os.Stat(orphan); !os.IsNotExist(err) {
					t.Fatalf("scan left the unreferenced poster: %v", err)
				}
				if files, err := os.ReadDir(a.cfg.PostersDir); err != nil || len(files) != 1 ||
					!strings.HasSuffix(files[0].Name(), ".tmp") {
					t.Fatalf("scan removed or published the staged poster: %v, %v", files, err)
				}
			}

			want := readConfirmFixture(t, a)
			unblock()
			a.wg.Wait()
			got := readConfirmFixture(t, a)
			switch scenario {
			case "review", "metadata", "cleanup":
				if got == nil || got.LocalPosterPath == "" {
					t.Fatal("current confirmation lost its poster")
				}
				want.LocalPosterPath = got.LocalPosterPath
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("late poster wrote fields outside its current operation: got %+v, want %+v", got, want)
			}
			files, err := os.ReadDir(a.cfg.PostersDir)
			if err != nil {
				t.Fatal(err)
			}
			if got != nil && got.LocalPosterPath != "" {
				data, err := os.ReadFile(a.cfg.ResolvePosterPath(got.LocalPosterPath))
				want := "old poster"
				if posters.Load() == 2 {
					want = "new poster"
				}
				if len(files) != 1 || err != nil || string(data) != want || filepath.IsAbs(got.LocalPosterPath) {
					t.Fatalf("local poster: entries=%v data=%q err=%v", files, data, err)
				}
			} else if len(files) != 0 {
				t.Fatalf("stale work left poster files: %v", files)
			}
		})
	}
}

func TestStage102ConfirmPosterNamesForTypedIdentity(t *testing.T) {
	a := newConfirmFixture(t, func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Path, "/t/p/") {
			return fixtureResponse(filepath.Base(req.URL.Path))
		}
		kind := strings.Split(req.URL.Path, "/")[2]
		return confirmFixtureDetails(req, "Історія з українською назвою", "Український опис зі словами ї та є.", "/"+kind+".jpg")
	})
	inputs := []CandidateConfirmRequest{
		{Filename: "Series/Film.mkv", TMDBID: 42, MediaType: "movie"},
		{Filename: "Series_Film.mkv", TMDBID: 42, MediaType: "tv"},
	}
	defer a.wg.Wait()
	for _, input := range inputs {
		if err := a.ConfirmTMDBCandidate(input); err != nil {
			t.Fatal(err)
		}
	}
	a.wg.Wait()
	refs := make(map[string]bool)
	for _, input := range inputs {
		movie, err := a.db.GetMovieByFilename(a.ctx, input.Filename)
		if err != nil || movie == nil || movie.TmdbID != 42 || movie.MediaType != input.MediaType ||
			movie.LocalPosterPath == "" || refs[movie.LocalPosterPath] {
			t.Fatalf("typed poster identity was lost: %+v, %v", movie, err)
		}
		refs[movie.LocalPosterPath] = true
		data, err := os.ReadFile(a.cfg.ResolvePosterPath(movie.LocalPosterPath))
		if err != nil || string(data) != input.MediaType+".jpg" {
			t.Fatalf("poster data for %s: %q, %v", input.MediaType, data, err)
		}
	}
}

type confirmBarrierLog func([]byte) (int, error)

func (f confirmBarrierLog) Write(p []byte) (int, error) { return f(p) }

func TestStage102ConfirmShutdown(t *testing.T) {
	for _, phase := range []string{"foreground", "handoff", "poster", "localization"} {
		t.Run(phase, func(t *testing.T) {
			arrived, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			block := func(ctx context.Context) {
				close(arrived)
				<-ctx.Done()
				close(cancelled)
				<-release
			}
			a := newConfirmFixture(t, func(req *http.Request) (*http.Response, error) {
				if phase == "handoff" && strings.HasPrefix(req.URL.Path, "/t/p/") {
					t.Error("poster HTTP started after shutdown cancelled the committed confirm")
					return nil, errors.New("unexpected transport")
				}
				if phase == "foreground" || strings.HasPrefix(req.URL.Path, "/t/p/") {
					block(req.Context())
					return nil, req.Context().Err()
				}
				poster := ""
				if phase == "poster" || phase == "handoff" {
					poster = "/a.jpg"
				}
				return confirmFixtureDetails(req, "Foreign title", "", poster)
			})
			if phase == "handoff" {
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(confirmBarrierLog(func(p []byte) (int, error) {
					if bytes.Contains(p, []byte(`"msg":"candidate_confirmed"`)) {
						block(a.confirmCtx)
					}
					return len(p), nil
				}), nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })
			}
			if phase == "localization" {
				a.aiClient = ai.NewClient(&config.Config{})
				a.candidateTranslationRunner = func(ctx context.Context, _ []string, _ map[string]int) {
					block(ctx)
				}
			}
			var lateEvents atomic.Int32
			a.eventEmitter = func(context.Context, string, ...interface{}) { lateEvents.Add(1) }
			foreground := make(chan error, 1)
			go func() {
				foreground <- a.ConfirmTMDBCandidate(CandidateConfirmRequest{confirmFixtureFile, 42, "movie"})
			}()
			defer func() { unblock(); a.wg.Wait() }()
			waitConfirmFixture(t, arrived)
			if phase != "foreground" && phase != "handoff" && waitConfirmFixture(t, foreground) != nil {
				t.Fatal("foreground should return while background is blocked")
			}
			done := make(chan struct{})
			go func() { a.shutdown(a.ctx); close(done) }()
			waitConfirmFixture(t, cancelled)
			if _, err := a.db.GetAllMovies(a.ctx); err != nil {
				t.Fatalf("SQLite closed while confirm work was still running: %v", err)
			}
			if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{confirmFixtureFile, 43, "movie"}); !errors.Is(err, context.Canceled) {
				t.Fatalf("new confirm admitted during shutdown: %v", err)
			}
			unblock()
			waitConfirmFixture(t, done)
			if phase == "foreground" && !errors.Is(waitConfirmFixture(t, foreground), context.Canceled) {
				t.Fatal("foreground did not return cancellation")
			}
			if phase == "handoff" && waitConfirmFixture(t, foreground) != nil {
				t.Fatal("already committed foreground did not return success")
			}
			if _, err := a.db.GetAllMovies(a.ctx); err == nil || lateEvents.Load() != 0 {
				t.Fatalf("shutdown did not close SQLite or emitted events: err=%v events=%d", err, lateEvents.Load())
			}
			db, err := storage.New(filepath.Join(a.cfg.BaseDir, "movies.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			movie, err := db.GetMovieByFilename(a.ctx, confirmFixtureFile)
			if err != nil || phase == "foreground" && movie != nil ||
				phase != "foreground" && (movie == nil || movie.TmdbID != 42 || movie.LocalPosterPath != "" || movie.TitleUA != "Foreign title") {
				t.Fatalf("unexpected persisted state after shutdown: %+v, %v", movie, err)
			}
		})
	}
}

func TestStage102ConfirmationLocalizationCAS(t *testing.T) {
	for _, scenario := range []string{"repeat", "recreate"} {
		t.Run(scenario, func(t *testing.T) {
			a := newConfirmFixture(t, func(req *http.Request) (*http.Response, error) {
				return confirmFixtureDetails(req, "Foreign Title", "Untranslated plot", "")
			})
			arrived, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			previous := http.DefaultTransport
			var called atomic.Int32
			newerDone := make(chan struct{}, 1)
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if called.Add(1) == 1 {
					close(arrived)
					<-release
					return localizationGeminiResponse(`[{"filename":"Synthetic.2024.mkv","title":"Старий переклад","plot":"Старий переклад опису"}]`), nil
				}
				return localizationGeminiResponse(`[]`), nil
			})
			a.eventEmitter = func(_ context.Context, event string, _ ...interface{}) {
				if event == "movie-updated" {
					newerDone <- struct{}{}
				}
			}
			defer func() { unblock(); a.wg.Wait(); http.DefaultTransport = previous }()
			a.aiClient = ai.NewClient(&config.Config{GeminiAPIKey: "fixture", GeminiModels: []string{"gemini-2.5-flash"}})
			confirmFixture(t, a, "movie", 42)
			waitConfirmFixture(t, arrived)
			if scenario == "repeat" {
				confirmFixture(t, a, "movie", 42)
				waitConfirmFixture(t, newerDone)
			} else {
				copy := *readConfirmFixture(t, a)
				if err := a.DeleteMovie(copy.Filename); err != nil {
					t.Fatal(err)
				}
				if err := a.db.SaveMovie(a.ctx, copy); err != nil {
					t.Fatal(err)
				}
			}
			want := readConfirmFixture(t, a)
			unblock()
			a.wg.Wait()
			if got := readConfirmFixture(t, a); !reflect.DeepEqual(got, want) {
				t.Fatalf("stale localization committed: got %+v, want %+v", got, want)
			}
		})
	}
}

func TestStage102TMDBOpenURLValidation(t *testing.T) {
	for _, raw := range []string{"https://www.themoviedb.org/movie/42", "https://themoviedb.org/tv/42"} {
		if !validTMDBOpenURL(raw) {
			t.Fatalf("rejected supported TMDB link %q", raw)
		}
	}
	for _, raw := range []string{
		"", "http://www.themoviedb.org/movie/42", "file:///movie/42", "custom:movie/42",
		"https://www.themoviedb.org.example.invalid/movie/42", "https://example.invalid/movie/42",
		"https://user@www.themoviedb.org/movie/42", "https://www.themoviedb.org:443/movie/42",
		"https://www.themoviedb.org/movie/%34%32", "https://www.themoviedb.org/movie/0",
		"https://www.themoviedb.org/person/42", "https://www.themoviedb.org/tv/42?",
		"https://www.themoviedb.org/tv/42#fragment",
	} {
		if validTMDBOpenURL(raw) {
			t.Fatalf("accepted unsupported link %q", raw)
		}
	}
}

func TestStage102MalformedKeyRedacted(t *testing.T) {
	const marker = "SYNTHETIC_KEY"
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, dir
	a.cfg.TMDBAPIKey = marker + "&suffix\nsynthetic"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	var requests atomic.Int32
	a.tmdbClient.SetTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, errors.New("unexpected transport")
	}))
	previousLogger, previousWriter := slog.Default(), log.Writer()
	utils.InitLogger(dir, utils.BuildMetadata{})
	t.Cleanup(func() {
		utils.CloseLogger()
		slog.SetDefault(previousLogger)
		log.SetOutput(previousWriter)
	})
	var frontend []string
	a.eventEmitter = func(_ context.Context, name string, args ...interface{}) {
		if name == "log-message" {
			frontend = append(frontend, fmt.Sprint(args...))
		}
	}
	err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{confirmFixtureFile, 42, "movie"})
	var urlErr *url.Error
	if !errors.As(err, &urlErr) || urlErr.Op != "parse" || urlErr.URL != "" {
		t.Fatal("request error lost its sanitized parse classification")
	}
	a.recognizeAutomaticScan(a.ctx, []string{filepath.Join(dir, confirmFixtureFile)})
	data, errRead := os.ReadFile(filepath.Join(dir, "app.jsonl"))
	if errRead != nil || requests.Load() != 0 {
		t.Fatalf("JSONL read=%v transport calls=%d", errRead, requests.Load())
	}
	for _, output := range []string{err.Error(), strings.Join(frontend, "\n")} {
		if strings.Contains(output, marker) || strings.Contains(output, "&suffix") ||
			!strings.Contains(output, "invalid control character") {
			t.Fatal("expected a diagnostic without the malformed key in the caller and frontend")
		}
	}
	if strings.Contains(string(data), marker) || strings.Contains(string(data), "&suffix") ||
		!strings.Contains(string(data), `"msg":"tmdb_search_error"`) || !strings.Contains(string(data), `"error":"omitted"`) {
		t.Fatal("expected a structured diagnostic without the malformed key in JSONL")
	}
}
