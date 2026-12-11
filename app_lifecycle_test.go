package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
)

func TestLifecycleRPCWaitsForStartupCompletion(t *testing.T) {
	dir := t.TempDir()
	a := NewApp()
	a.cfg = &config.Config{
		BaseDir:    dir,
		DBPath:     filepath.Join(dir, "movies.db"),
		EnvPath:    filepath.Join(dir, ".env"),
		PostersDir: filepath.Join(dir, "posters"),
		HTMLPath:   filepath.Join(dir, "local.html"),
	}
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.prepareStartup()

	moviesDone := make(chan error, 1)
	statsDone := make(chan map[string]interface{}, 1)
	envDone := make(chan error, 1)

	go func() {
		_, err := a.GetMovies()
		moviesDone <- err
	}()
	go func() {
		statsDone <- a.GetStats()
	}()
	go func() {
		_, err := a.GetEnvConfig()
		envDone <- err
	}()

	select {
	case err := <-moviesDone:
		t.Fatalf("GetMovies returned before startup finished: %v", err)
	case stats := <-statsDone:
		t.Fatalf("GetStats returned before startup finished: %+v", stats)
	case err := <-envDone:
		t.Fatalf("GetEnvConfig returned before startup finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	a.startup(context.Background())
	t.Cleanup(func() { a.shutdown(context.Background()) })

	select {
	case err := <-moviesDone:
		if err != nil {
			t.Fatalf("GetMovies failed after startup: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("GetMovies stayed blocked after startup")
	}
	select {
	case stats := <-statsDone:
		if stats["last"] != "Ніколи" {
			t.Fatalf("unexpected GetStats after startup: %+v", stats)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("GetStats stayed blocked after startup")
	}
	select {
	case err := <-envDone:
		if err != nil {
			t.Fatalf("GetEnvConfig failed after startup: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("GetEnvConfig stayed blocked after startup")
	}
}

func TestLifecycleEarlyShutdownUnblocksPendingRPC(t *testing.T) {
	a := NewApp()
	a.cfg = &config.Config{DBPath: filepath.Join(t.TempDir(), "movies.db")}
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.prepareStartup()

	done := make(chan error, 1)
	go func() {
		_, err := a.GetMovies()
		done <- err
	}()

	time.Sleep(25 * time.Millisecond)
	a.shutdown(context.Background())

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on early shutdown, got: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending RPC deadlocked on early shutdown")
	}

	// A late startup callback after shutdown must be a safe no-op and not open the DB.
	a.startup(context.Background())
	if a.db != nil {
		t.Fatal("late startup opened database after shutdown")
	}
}

func TestShutdownCancelsWarmupImmediatelyAndHonorsFetchContext(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	if a.aiModelsHTTPClient.Timeout != 15*time.Second {
		t.Fatalf("aiModelsHTTPClient.Timeout = %v; want 15s", a.aiModelsHTTPClient.Timeout)
	}
	a.cfg.MediaFolderPath = dir
	a.cfg.GeminiAPIKey = "fake-key"

	warmupStarted := make(chan struct{})
	warmupCancelled := make(chan struct{})
	var startOnce, cancelOnce sync.Once
	a.aiModelsHTTPClient = &http.Client{
		Timeout: 15 * time.Second,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			startOnce.Do(func() { close(warmupStarted) })
			<-req.Context().Done()
			cancelOnce.Do(func() { close(warmupCancelled) })
			return nil, req.Context().Err()
		}),
	}

	scanEntered := make(chan struct{})
	a.diskFileScanner = func(ctx context.Context) ([]string, error) {
		close(scanEntered)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	a.RunScan()
	select {
	case <-warmupStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("warmup HTTP request did not start")
	}
	<-scanEntered

	// STOP cancels only the scan, NOT lifecycle warmup.
	a.StopScan()
	select {
	case <-warmupCancelled:
		t.Fatal("StopScan cancelled lifecycle warmup")
	case <-time.After(60 * time.Millisecond):
	}

	// shutdown() must cancel lifecycleCtx and abort warmup immediately.
	shutdownDone := make(chan struct{})
	startedShutdown := time.Now()
	go func() {
		a.shutdown(context.Background())
		close(shutdownDone)
	}()

	select {
	case <-warmupCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not cancel warmup promptly")
	}
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown blocked waiting for warmup")
	}
	if elapsed := time.Since(startedShutdown); elapsed > 2*time.Second {
		t.Fatalf("shutdown took too long: %v", elapsed)
	}
}

func TestFetchAIModelsHonorsCallerContextCancellation(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	a.cfg.GeminiAPIKey = "fake-key"
	started := make(chan struct{})
	a.aiModelsHTTPClient = &http.Client{
		Timeout: 15 * time.Second,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			close(started)
			<-req.Context().Done()
			return nil, req.Context().Err()
		}),
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := a.fetchAIModels(ctx)
		errCh <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("fetchAIModels did not issue catalog request")
	}
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("fetchAIModels err = %v; want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetchAIModels did not abort on caller context cancellation")
	}
}

func TestShutdownCancelsSyncToCloudAndAppliesTimeout(t *testing.T) {
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TmdbID: 181886, TitleEN: "Enemy"}})

	entered := make(chan time.Duration, 1)
	cancelled := make(chan struct{})
	release := make(chan struct{})
	var calls int
	a.cloudSyncRunner = func(ctx context.Context, _ *config.Config, _ []storage.Movie) error {
		calls++
		deadline, ok := ctx.Deadline()
		if !ok {
			entered <- 0
		} else {
			entered <- time.Until(deadline)
		}
		<-ctx.Done()
		close(cancelled)
		<-release
		return ctx.Err()
	}

	syncDone := make(chan struct{})
	go func() {
		a.SyncToCloud()
		close(syncDone)
	}()

	var remaining time.Duration
	select {
	case remaining = <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("SyncToCloud did not invoke runner")
	}
	if remaining < 110*time.Second || remaining > 125*time.Second {
		t.Fatalf("SyncToCloud timeout = %v; want ~2m", remaining)
	}

	shutdownDone := make(chan struct{})
	go func() {
		a.shutdown(context.Background())
		close(shutdownDone)
	}()

	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not cancel SyncToCloud")
	}

	// Database must stay open while SyncToCloud is still unwinding under App.wg.
	if _, err := a.db.GetAllMovies(context.Background()); err != nil {
		t.Fatalf("database closed before SyncToCloud finished: %v", err)
	}

	close(release)
	select {
	case <-syncDone:
	case <-time.After(2 * time.Second):
		t.Fatal("SyncToCloud did not return after release")
	}
	select {
	case <-shutdownDone:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not complete after SyncToCloud returned")
	}

	// Database must be closed now and subsequent SyncToCloud calls rejected.
	if _, err := a.db.GetAllMovies(context.Background()); err == nil {
		t.Fatal("database remained open after shutdown")
	}
	a.SyncToCloud()
	if calls != 1 {
		t.Fatalf("SyncToCloud ran after shutdown: calls=%d", calls)
	}
}

func TestLifecycleConcurrentConfigMutationAndReaders(t *testing.T) {
	a, _ := newTestAppDB(t, []storage.Movie{
		{Filename: "FilmA.mkv", TmdbID: 101, TitleEN: "Film A"},
		{Filename: "FilmB.mkv", TmdbID: 102, TitleEN: "Film B"},
	})
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	a.cfg.MediaFolderPath = dir1

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if i%2 == 0 {
				_ = a.SetScanFolders([]string{dir1})
			} else {
				_ = a.SetScanFolders([]string{dir1, dir2})
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = a.SetExcludedFolders([]string{"Extras", "Sample"})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			if _, err := a.GetMovies(); err != nil {
				t.Errorf("GetMovies failed: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			_ = a.GetScanFolders()
			_ = a.resolveMediaPath("FilmA.mkv")
		}
	}()
	wg.Wait()
}
