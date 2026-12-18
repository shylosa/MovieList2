package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/config"
	"movielist-app/internal/scanner"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
	"movielist-app/internal/web"
)

// --- app_f1_empty_scan_test.go ---

// captureScanFinishedMessages повертає функцію, що віддає payload усіх подій scan-finished.
func captureScanFinishedMessages(a *App) func() []string {
	var mu sync.Mutex
	var msgs []string
	a.eventEmitter = func(_ context.Context, name string, data ...interface{}) {
		if name != "scan-finished" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if len(data) > 0 {
			if s, ok := data[0].(string); ok {
				msgs = append(msgs, s)
			}
		}
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, msgs...)
	}
}

func f1SeedLibrary(t *testing.T, a *App, dir string) (string, string) {
	t.Helper()
	mediaDir := filepath.Join(dir, "media")
	postersDir := filepath.Join(dir, "posters")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	posterPath := filepath.Join(postersDir, "Dune.2021.jpg")
	if err := os.WriteFile(posterPath, []byte("poster-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.cfg.MediaFolderPath = mediaDir
	a.cfg.PostersDir = postersDir
	movies := []storage.Movie{
		{
			Filename:          "Dune.2021.mkv",
			TmdbID:            438631,
			TitleUA:           "Дюна",
			TitleEN:           "Dune",
			Year:              "2021",
			Plot:              "Український опис подій пустелі Арракіс",
			Genres:            "Sci-Fi",
			Cast:              "Тімоті Шаламе",
			PosterURL:         "https://image.tmdb.org/dune.jpg",
			LocalPosterPath:   posterPath,
			MediaType:         "movie",
			NeedsReview:       false,
			VoteAverage:       8.1,
			VoteCount:         5000,
			RecognitionSource: "tmdb",
		},
		{
			Filename:     "Unknown.mkv",
			TmdbID:       0,
			TitleEN:      "Unknown",
			NeedsReview:  true,
			ReviewReason: "low_verification_score",
		},
	}
	if err := a.db.SaveMoviesBatch(context.Background(), movies); err != nil {
		t.Fatal(err)
	}
	// Попередня HTML-вітрина до сканування.
	stored, err := a.db.GetAllMovies(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := web.Generate(a.cfg, stored, false); err != nil {
		t.Fatal(err)
	}
	return mediaDir, posterPath
}

func assertMovieFieldsPreserved(t *testing.T, a *App, want storage.Movie) {
	t.Helper()
	got, err := a.db.GetMovieByFilename(context.Background(), want.Filename)
	if err != nil {
		t.Fatalf("GetMovieByFilename(%q) error = %v", want.Filename, err)
	}
	if got == nil {
		t.Fatalf("запис %q видалено порожнім скануванням", want.Filename)
	}
	if got.TmdbID != want.TmdbID || got.TitleUA != want.TitleUA || got.TitleEN != want.TitleEN ||
		got.Plot != want.Plot || got.Genres != want.Genres || got.Cast != want.Cast ||
		got.Year != want.Year || got.MediaType != want.MediaType ||
		got.LocalPosterPath != want.LocalPosterPath || got.PosterURL != want.PosterURL ||
		got.NeedsReview != want.NeedsReview || got.ReviewReason != want.ReviewReason ||
		got.VoteAverage != want.VoteAverage || got.VoteCount != want.VoteCount ||
		got.RecognitionSource != want.RecognitionSource {
		t.Fatalf("поля запису %q змінено: got %+v want %+v", want.Filename, got, want)
	}
}

// A–F: непорожня БД + успішне сканування без жодного відеофайла не знищує бібліотеку.
func TestF1EmptyDiskScanPreservesLibrary(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	_, posterPath := f1SeedLibrary(t, a, dir)
	wantConfirmed := storage.Movie{
		Filename: "Dune.2021.mkv", TmdbID: 438631, TitleUA: "Дюна", TitleEN: "Dune", Year: "2021",
		Plot: "Український опис подій пустелі Арракіс", Genres: "Sci-Fi", Cast: "Тімоті Шаламе",
		PosterURL: "https://image.tmdb.org/dune.jpg", LocalPosterPath: posterPath, MediaType: "movie",
		NeedsReview: false, VoteAverage: 8.1, VoteCount: 5000, RecognitionSource: "tmdb",
	}
	wantReview := storage.Movie{Filename: "Unknown.mkv", TitleEN: "Unknown", NeedsReview: true, ReviewReason: "low_verification_score"}

	const sentinel = "2026-01-01 10:00"
	if err := a.db.SetState(context.Background(), "last_scan_at", sentinel); err != nil {
		t.Fatal(err)
	}
	getFinished := captureScanFinishedMessages(a)

	// Реальний сканер порожньої папки: успіх із 0 файлів (без diskFileScanner).
	a.RunScan()
	a.wg.Wait()

	// A: записи не видалені.
	total, _, _, err := a.db.GetStatsCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("записів у БД = %d, want 2 (порожнє сканування все очистило)", total)
	}
	// B: ручні підтвердження та локалізовані поля збережені.
	assertMovieFieldsPreserved(t, a, wantConfirmed)
	assertMovieFieldsPreserved(t, a, wantReview)
	// C: постер не видалений.
	if _, err := os.Stat(posterPath); err != nil {
		t.Fatalf("постер видалено: %v", err)
	}
	// D: HTML-вітрина не очищена (finalizeScan перегенерував її з незмінної БД).
	content, err := os.ReadFile(a.cfg.HTMLPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "Дюна") || !strings.Contains(string(content), "Unknown") {
		t.Fatal("HTML-вітрина очищена порожнім скануванням")
	}
	// E: last_scan_at як успішного не оновлено.
	if got := a.db.GetState(context.Background(), "last_scan_at"); got != sentinel {
		t.Fatalf("last_scan_at = %q, want %q", got, sentinel)
	}
	// F: скан не завершився хибним успіхом — одне попередження замість «Змін не знайдено.».
	msgs := getFinished()
	if len(msgs) != 1 {
		t.Fatalf("scan-finished events = %v, want exactly one", msgs)
	}
	if strings.Contains(msgs[0], "Змін не знайдено") {
		t.Fatalf("повідомлення про помилковий успіх: %q", msgs[0])
	}
	if !strings.Contains(msgs[0], "не знайшло жодного відеофайлу") || !strings.Contains(msgs[0], "зупинено для захисту даних") {
		t.Fatalf("незрозуміле попередження: %q", msgs[0])
	}
}

// Варіант F1 через ін'єктований сканер: guard має спрацьовувати в RunScan незалежно від джерела списку файлів.
func TestF1EmptyDiskScanViaInjectedScannerPreservesLibrary(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	f1SeedLibrary(t, a, dir)
	a.diskFileScanner = func(context.Context) ([]string, error) { return []string{}, nil }
	getFinished := captureScanFinishedMessages(a)

	a.RunScan()
	a.wg.Wait()

	total, _, _, err := a.db.GetStatsCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("записів у БД = %d, want 2", total)
	}
	msgs := getFinished()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "зупинено для захисту даних") {
		t.Fatalf("scan-finished events = %v", msgs)
	}
}

// G: порожня БД + порожня папка — безпечний штатний перший скан.
func TestF1EmptyDiskScanEmptyLibraryIsSafe(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	mediaDir := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "posters"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.cfg.MediaFolderPath = mediaDir
	a.cfg.PostersDir = filepath.Join(dir, "posters")
	getFinished := captureScanFinishedMessages(a)

	a.RunScan()
	a.wg.Wait()

	total, _, _, err := a.db.GetStatsCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("порожнє сканування створило записи: total=%d", total)
	}
	msgs := getFinished()
	if len(msgs) != 1 {
		t.Fatalf("scan-finished events = %v, want exactly one", msgs)
	}
	// Штатна поведінка успішного скану порожньої бібліотеки не змінена.
	if msgs[0] != "Змін не знайдено." {
		t.Fatalf("повідомлення = %q, want «Змін не знайдено.»", msgs[0])
	}
	if got := a.db.GetState(context.Background(), "last_scan_at"); got == "" {
		t.Fatal("успішний перший скан порожньої бібліотеки не записав last_scan_at")
	}
}

// H: звичайне сканування непорожньої папки з наявним файлом — поведінка не змінилася.
func TestF1NormalScanWithExistingFileUnchanged(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	mediaDir := filepath.Join(dir, "media")
	postersDir := filepath.Join(dir, "posters")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(mediaDir, "Dune.2021.mkv")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.cfg.MediaFolderPath = mediaDir
	a.cfg.PostersDir = postersDir
	seed := storage.Movie{Filename: "Dune.2021.mkv", TmdbID: 438631, TitleUA: "Дюна", TitleEN: "Dune", VoteCount: 5000, MediaType: "movie"}
	if err := a.db.SaveMoviesBatch(context.Background(), []storage.Movie{seed}); err != nil {
		t.Fatal(err)
	}
	getFinished := captureScanFinishedMessages(a)

	a.RunScan()
	a.wg.Wait()

	total, _, _, err := a.db.GetStatsCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("total = %d, want 1", total)
	}
	assertMovieFieldsPreserved(t, a, seed)
	msgs := getFinished()
	if len(msgs) != 1 || msgs[0] != "Змін не знайдено." {
		t.Fatalf("scan-finished events = %v", msgs)
	}
	if got := a.db.GetState(context.Background(), "last_scan_at"); got == "" {
		t.Fatal("штатне успішне сканування не записало last_scan_at")
	}
}

// I: один відсутній файл серед наявних — штатне очищення працює.
func TestF1SingleMissingFileStillCleaned(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	mediaDir := filepath.Join(dir, "media")
	postersDir := filepath.Join(dir, "posters")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(mediaDir, "Present.mkv")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.cfg.MediaFolderPath = mediaDir
	a.cfg.PostersDir = postersDir
	movies := []storage.Movie{
		{Filename: "Present.mkv", TmdbID: 100, TitleEN: "Present", VoteCount: 10, MediaType: "movie"},
		{Filename: "Gone.mkv", TmdbID: 0},
	}
	if err := a.db.SaveMoviesBatch(context.Background(), movies); err != nil {
		t.Fatal(err)
	}
	getFinished := captureScanFinishedMessages(a)

	a.RunScan()
	a.wg.Wait()

	total, _, _, err := a.db.GetStatsCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("total = %d, want 1 (відсутній файл мав бути видалений)", total)
	}
	if m, err := a.db.GetMovieByFilename(context.Background(), "Gone.mkv"); err != nil || m != nil {
		t.Fatalf("Gone.mkv не видалено: movie=%+v err=%v", m, err)
	}
	if m, err := a.db.GetMovieByFilename(context.Background(), "Present.mkv"); err != nil || m == nil {
		t.Fatalf("Present.mkv втрачено: movie=%+v err=%v", m, err)
	}
	msgs := getFinished()
	if len(msgs) != 1 || msgs[0] != "Змін не знайдено." {
		t.Fatalf("scan-finished events = %v", msgs)
	}
}

// J: частково порожнє джерело. Задокументована поточна поведінка: якщо хоча б
// одне джерело повернуло відео (загальний результат непорожній), очищення
// працює за штатною семантикою «файл відсутній на диску → запис видаляється»,
// і записи спорожнілого джерела видаляються. Guard F1 свідомо не блокує цей
// випадок: захист окремого порожнього джерела потребує окремої користувацької
// політики (див. docs/reports/F1_EMPTY_SCAN_FIX.md), яку не можна безпечно
// вивести з самого факту порожньої папки.
func TestF1PartiallyEmptySourceProtectsItsRecords(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	for _, root := range []string{first, second} {
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "posters"), 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(first, "MovieA.mkv")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.cfg.MediaFolderPath = first
	a.cfg.MediaFolders = []string{first, second}
	a.cfg.PostersDir = filepath.Join(dir, "posters")

	keyA := a.getFileIdentifier(filepath.Join(first, "MovieA.mkv"))
	keyB := a.getFileIdentifier(filepath.Join(second, "MovieB.mkv"))
	if keyA == keyB {
		t.Fatalf("keys must differ: %q", keyA)
	}
	poster := filepath.Join(a.cfg.PostersDir, "source-b.jpg")
	if err := os.WriteFile(poster, []byte("poster"), 0o644); err != nil {
		t.Fatal(err)
	}
	protected := storage.Movie{Filename: keyB, TmdbID: 200, TitleUA: "Другий фільм", TitleEN: "MovieB",
		Plot: "Український опис", Genres: "Драма", Cast: "Актор", VoteAverage: 7.5, VoteCount: 10,
		MediaType: "movie", NeedsReview: true, ReviewReason: "existing_review", RecognitionSource: "manual",
		LocalPosterPath: poster}
	missing := a.getFileIdentifier(filepath.Join(first, "Missing.mkv"))
	movies := []storage.Movie{
		{Filename: keyA, TmdbID: 100, TitleEN: "MovieA", VoteCount: 10, MediaType: "movie"},
		protected,
		{Filename: missing, TmdbID: 300, TitleEN: "Missing", VoteCount: 10, MediaType: "movie"},
	}
	if err := a.db.SaveMoviesBatch(context.Background(), movies); err != nil {
		t.Fatal(err)
	}
	getFinished := captureScanFinishedMessages(a)

	a.RunScan()
	a.wg.Wait()

	// Загальний результат непорожній (1 файл у first) → guard F1 не спрацьовує.
	if m, err := a.db.GetMovieByFilename(context.Background(), keyA); err != nil || m == nil {
		t.Fatalf("запис наявного файлу втрачено: movie=%+v err=%v", m, err)
	}
	assertMovieFieldsPreserved(t, a, protected)
	if _, err := os.Stat(poster); err != nil {
		t.Fatal(err)
	}
	if m, err := a.db.GetMovieByFilename(context.Background(), missing); err != nil || m != nil {
		t.Fatalf("відсутній файл непорожнього джерела: movie=%+v err=%v", m, err)
	}
	msgs := getFinished()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "Очищення пропущено") {
		t.Fatalf("scan-finished events = %v", msgs)
	}
	if got := a.db.GetState(context.Background(), "last_scan_at"); got != "" {
		t.Fatal("неповне сканування записало last_scan_at")
	}
	if err := os.WriteFile(filepath.Join(second, "MovieB.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.RunScan()
	a.wg.Wait()
	assertMovieFieldsPreserved(t, a, protected)
	if got := a.db.GetState(context.Background(), "last_scan_at"); got == "" {
		t.Fatal("відновлене джерело не дало завершити штатний скан")
	}
}

// --- app_scan_cleanup_test.go ---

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

// --- app_group_test.go ---

func TestDetectGroupedTVAdjacentStandaloneEpisodes(t *testing.T) {
	dir := filepath.Join("shows", "Bjuro legend")
	seven := filepath.Join(dir, "Bjuro legend.07.1080p.WEB.mkv")
	eight := filepath.Join(dir, "Bjuro legend.08.1080p.WEB.mkv")
	movie := filepath.Join("films", "Movie.2024.1080p.x264.mkv")
	got := detectGroupedTV(context.Background(), []string{seven, eight, movie})
	for _, path := range []string{seven, eight} {
		if decision, ok := got[path]; !ok || decision.reason != "adjacent_episode_numbers" {
			t.Fatalf("%s did not get TV preference: %#v", path, got)
		}
	}
	if _, ok := got[movie]; ok {
		t.Fatalf("year/resolution/codec detected as episodes: %#v", got)
	}
}

func TestDetectGroupedTVSingleWeakNumberIsNotTV(t *testing.T) {
	tests := []string{
		filepath.Join("shows", "Bjuro legend.08.HDTVRip.GeneralFilm.avi"),
		filepath.Join("films", "Movie.Part.2.2024.mkv"),
		filepath.Join("films", "Superkopy.80.2026.WEB-DL.1080p.ELEKTRI4KA.mkv"),
	}
	for _, path := range tests {
		if got := detectGroupedTV(context.Background(), []string{path}); len(got) != 0 {
			t.Fatalf("single weak number in %q provided TV preference: %#v", path, got)
		}
	}
	parsed := tmdb.ParseFilename(tests[2])
	if parsed.MediaType != tmdb.MediaTypeMovie || parsed.CleanTitle != "Superkopy 80" || parsed.Year != 2026 {
		t.Fatalf("Superkopy parse = %#v", parsed)
	}
}

func TestDetectGroupedTVNonAdjacentAndTechnicalNumbers(t *testing.T) {
	dir := filepath.Join("media", "mixed")
	paths := []string{
		filepath.Join(dir, "Show.08.WEB.mkv"),
		filepath.Join(dir, "Show.80.WEB.mkv"),
		filepath.Join(dir, "Movie.2024.1080p.x264.5.1.mkv"),
		filepath.Join(dir, "Movie.2025.2160p.x265.7.1.mkv"),
	}
	if got := detectGroupedTV(context.Background(), paths); len(got) != 0 {
		t.Fatalf("non-adjacent or technical numbers provided TV preference: %#v", got)
	}
}

func TestDetectGroupedTVFiveNonAdjacentEpisodes(t *testing.T) {
	dir := filepath.Join("shows", "Beacon")
	var paths []string
	for _, number := range []string{"01", "03", "05", "07", "09"} {
		paths = append(paths, filepath.Join(dir, "Beacon."+number+".mkv"))
	}
	paths = append(paths, filepath.Join(dir, "Feature.CD.1.mkv"), filepath.Join(dir, "Feature.CD.2.mkv"))
	got := detectGroupedTV(t.Context(), paths)
	if len(got) != 5 || got[paths[4]].reason != "five_matching_episode_numbers" || got[paths[4]].episodeCount != 5 {
		t.Fatalf("group decisions = %+v", got)
	}
}

func TestDetectGroupedTVStrongMarkers(t *testing.T) {
	for _, name := range []string{"Show.S01E01.mkv", "Show.1x03.mkv", "Show Season 1.mkv", "Show Episode 3.mkv", "Шоу Сезон 1.mkv", "Шоу Серія 3.mkv"} {
		path := filepath.Join("shows", "Show", name)
		got := detectGroupedTV(context.Background(), []string{path})
		if decision, ok := got[path]; !ok || decision.reason != "strong_episode_marker" {
			t.Errorf("strong marker %q not detected: %#v", name, got)
		}
	}
}

func TestScanInventoryGroupsEpisodesBehindOneRepresentative(t *testing.T) {
	a, root := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath = root
	a.cfg.TMDBAPIKey = "fixture"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	dir := filepath.Join(root, "Beacon")
	if err := os.MkdirAll(filepath.Join(dir, "extras"), 0755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"Beacon.01.mkv": "first", "Beacon.02.mkv": "second",
		"Beacon.srt": "subs", filepath.Join("extras", "Unrelated.S01E01.mkv"): "extra",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths, folders, _, err := a.getDiskFiles(t.Context())
	if err != nil || len(paths) != 1 || filepath.Base(paths[0]) != "Beacon.02.mkv" {
		t.Fatalf("disk paths = %v, error = %v", paths, err)
	}
	evidence := folders[paths[0]]
	if len(evidence.MainVideos) != 2 || evidence.AuxiliaryCount != 1 {
		t.Fatalf("unexpected folder evidence: %+v", evidence)
	}
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/tv":
			if req.URL.Query().Get("query") != "Beacon" || req.URL.Query().Has("first_air_date_year") {
				t.Errorf("unexpected TV query: %s", req.URL.RawQuery)
			}
			return fixtureResponse(`{"results":[{"id":91,"name":"Beacon","first_air_date":"1989-01-01"}]}`)
		case "/3/tv/91":
			return fixtureResponse(`{"id":91,"name":"Beacon","original_name":"Beacon","first_air_date":"1989-01-01","overview":"Український опис серіалу.","credits":{"cast":[]}}`)
		case "/3/tv/91/credits":
			return fixtureResponse(`{"id":91,"cast":[]}`)
		}
		t.Errorf("unexpected endpoint: %s", req.URL.Path)
		return fixtureResponse(`{"results":[]}`)
	}))
	ctx := context.WithValue(t.Context(), scanFolderEvidenceKey{}, folders)
	result := a.recognizeAutomaticScan(ctx, paths)
	key := a.getFileIdentifier(paths[0])
	got, err := a.db.GetMovieByFilename(t.Context(), key)
	if result.tmdbAccepted != 1 || err != nil || got == nil || got.TmdbID != 91 || got.MediaType != "tv" || !strings.Contains(got.ReviewReason, groupedTVReviewReason) {
		t.Fatalf("scan=%+v movie=%+v err=%v", result, got, err)
	}
}

func TestDetectGroupedTVDoesNotMarkUnrelatedFilesInMixedFolder(t *testing.T) {
	dir := filepath.Join("media", "mixed")
	eight := filepath.Join(dir, "Series.08.WEB.mkv")
	nine := filepath.Join(dir, "Series.09.WEB.mkv")
	movie := filepath.Join(dir, "Feature.80.2026.mkv")
	got := detectGroupedTV(context.Background(), []string{eight, nine, movie})
	if _, ok := got[eight]; !ok {
		t.Fatalf("episode 08 missing: %#v", got)
	}
	if _, ok := got[nine]; !ok {
		t.Fatalf("episode 09 missing: %#v", got)
	}
	if _, ok := got[movie]; ok {
		t.Fatalf("unrelated movie inherited TV preference: %#v", got)
	}
}

func TestMeaningfulSeriesParent(t *testing.T) {
	for _, parent := range []string{"", ".", "Фильмы", "Фільми", "Movies", "Video", "Media"} {
		if isMeaningfulSeriesParent(parent) {
			t.Errorf("service parent %q accepted", parent)
		}
	}
	if !isMeaningfulSeriesParent("Bjuro legend") {
		t.Error("real release parent rejected")
	}
}

func TestDetectGroupedTVCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := detectGroupedTV(ctx, []string{"show/Show.01.mkv", "show/Show.02.mkv"}); len(got) != 0 {
		t.Fatalf("cancelled detection returned %#v", got)
	}
}

func TestGroupedTVConflictSurvivesTMDBConversion(t *testing.T) {
	a := NewApp()
	results := make(chan scanResult, 1)
	results <- scanResult{
		fname:        "Superkopy.80.2026.mkv",
		info:         &tmdb.MovieInfo{TMDBID: 1002109, TitleEN: "Super Troopers 80", MediaType: tmdb.MediaTypeMovie},
		needsReview:  true,
		reviewReason: groupedTVReviewReason,
	}
	close(results)
	movies, _, _ := a.processScanResults(context.Background(), results)
	if len(movies) != 1 || !movies[0].NeedsReview || movies[0].ReviewReason != groupedTVReviewReason {
		t.Fatalf("group conflict review lost: %+v", movies)
	}
}

// --- app_stage102_test.go ---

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
			a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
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

// --- app_tmdb_identity_test.go ---

func TestR3AppTMDBIdentity(t *testing.T) {
	for _, operation := range []string{"confirm", "repair", "manual_id"} {
		for _, responseID := range []int{12345, 12346} {
			t.Run(fmt.Sprintf("%s/id=%d", operation, responseID), func(t *testing.T) {
				const expectedID = 12345
				kind := "movie"
				fields := `"title":"Український фільм","original_title":"Film"`
				if operation == "repair" {
					kind = "tv"
					fields = `"name":"Український серіал","original_name":"Series"`
				}
				before := storage.Movie{
					Filename: "folder/fixture.mkv", TmdbID: expectedID, MediaType: kind,
					TitleUA: "Попередня назва", Plot: "Український опис.",
					RecognitionSource: "manual_title", NeedsReview: true, ReviewReason: "fixture",
				}
				a := repairTestApp(t, before)
				a.ctx = t.Context()
				wantBefore, err := a.db.GetMovieByFilename(a.ctx, before.Filename)
				if err != nil {
					t.Fatal(err)
				}
				var details, posters atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == fmt.Sprintf("/3/%s/%d", kind, expectedID):
						details.Add(1)
						poster := ""
						if responseID != expectedID {
							poster = `,"poster_path":"/foreign.jpg"`
						}
						fmt.Fprintf(w, `{"id":%d,%s,"overview":"Новий український опис."%s}`, responseID, fields, poster)
					case strings.HasPrefix(r.URL.Path, "/t/p/"):
						posters.Add(1)
						fmt.Fprint(w, "fixture poster")
					default:
						t.Errorf("unexpected endpoint %s", r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				u, err := url.Parse(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				a.tmdbClient = tmdb.NewClient(&config.Config{TMDBAPIKey: "fixture", PostersDir: t.TempDir()})
				a.tmdbClient.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
				switch operation {
				case "confirm":
					err = a.ConfirmTMDBCandidate(CandidateConfirmRequest{before.Filename, expectedID, kind})
				case "repair":
					_, err = a.RepairMetadata(before.Filename)
				case "manual_id":
					err = a.updateMovie(a.ctx, before.Filename, "12345")
				}
				a.wg.Wait()
				stored, readErr := a.db.GetMovieByFilename(a.ctx, before.Filename)
				if readErr != nil || stored == nil {
					t.Fatalf("stored movie: %+v, %v", stored, readErr)
				}
				t.Logf("R3_APP stored=%s:%d changed=%t err=%v details=%d posters=%d",
					stored.MediaType, stored.TmdbID, !reflect.DeepEqual(stored, wantBefore), err, details.Load(), posters.Load())
				if responseID == expectedID {
					if err != nil || stored.TmdbID != expectedID || stored.MediaType != kind || reflect.DeepEqual(stored, wantBefore) {
						t.Errorf("valid details did not update the movie: %+v, %v", stored, err)
					}
				} else if err == nil || !reflect.DeepEqual(stored, wantBefore) {
					t.Errorf("foreign details affected SQLite: %+v, %v", stored, err)
				}
				if details.Load() != 1 || posters.Load() != 0 {
					t.Errorf("details HTTP=%d, poster HTTP=%d; want 1 and 0", details.Load(), posters.Load())
				}
			})
		}
	}
}

// --- app_tmdb_outcome_test.go ---

func TestR4AppScanOutcomes(t *testing.T) {
	for _, mode := range []string{"mixed", "outage", "stop_before_ai", "stop_before_next_batch", "rollback", "ai_rollback", "l2_replay"} {
		t.Run(mode, func(t *testing.T) {
			const aFile, bFile, cFile, dFile, eFile = "Alpha.2024.mkv", "Beta.2024.mkv", "Charlie.2024.mkv", "Delta.2024.mkv", "Echo.2024.mkv"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			existing := storage.Movie{
				Filename: cFile, TmdbID: 900, MediaType: "movie",
				TitleUA: "Українська назва", Plot: "Український опис із перевіреними деталями.",
				VoteCount: 1, RecognitionSource: "tmdb", NeedsReview: true, ReviewReason: "fixture",
			}
			a, dir := newTestAppDB(t, []storage.Movie{existing})
			a.cfg.MediaFolderPath = dir
			a.cfg.PostersDir = t.TempDir()
			a.cfg.TMDBAPIKey = "fixture"
			a.cfg.GeminiAPIKey = "fixture"
			a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
			a.tmdbClient = tmdb.NewClient(a.cfg)
			defer a.tmdbClient.Close()
			a.aiClient = ai.NewClient(a.cfg)

			files := []string{aFile, bFile, cFile, dFile, eFile}
			switch mode {
			case "outage":
				files = []string{aFile, bFile}
			case "stop_before_ai", "ai_rollback", "l2_replay":
				files = []string{bFile}
			case "stop_before_next_batch":
				files = nil
				for i := 1; i <= 11; i++ {
					files = append(files, fmt.Sprintf("Fixture%02d.2024.mkv", i))
				}
			}

			var mu sync.Mutex
			var inputs [][]string
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, ":generateContent") {
					t.Errorf("unexpected AI endpoint %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				var submitted []string
				var response []map[string]any
				for _, file := range files {
					if strings.Contains(string(body), file) {
						i := len(submitted)
						submitted = append(submitted, file)
						response = append(response, map[string]any{"request_id": fmt.Sprintf("recognition-%d", i), "action": "propose", "search_title": "Unverified Hypothesis", "media_type": "movie"})
					}
				}
				mu.Lock()
				inputs = append(inputs, submitted)
				mu.Unlock()
				if mode == "ai_rollback" && len(submitted) == 1 {
					response[0]["search_title"] = "Verified Hypothesis"
				}
				reply, _ := json.Marshal(response)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, reply)
			}))
			defer provider.Close()
			t.Setenv("GOOGLE_GEMINI_BASE_URL", provider.URL)

			fastWorker := make(chan struct{})
			var releaseSlow sync.Once
			a.eventEmitter = func(_ context.Context, event string, data ...interface{}) {
				if event != "log-message" {
					return
				}
				message := fmt.Sprint(data...)
				if strings.Contains(message, "TMDB: '"+dFile+"'") {
					releaseSlow.Do(func() { close(fastWorker) })
				}
				if mode == "stop_before_next_batch" && strings.Contains(message, "AI: 2/2") {
					cancel()
				}
			}
			var endpointMu sync.Mutex
			wire := make(map[string]int)
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				path, query := r.URL.Path, r.URL.Query().Get("query")
				endpointMu.Lock()
				wire[path+" "+query]++
				endpointMu.Unlock()
				status, body := 200, `{"results":[]}`
				switch {
				case mode == "outage" || query == "Charlie" || query == "Cached Hypothesis":
					status, body = 500, "fixture outage"
				case query == "Echo":
					return nil, context.Canceled
				case (query == "Alpha" || query == "Delta" || query == "Verified Hypothesis") && path == "/3/search/movie":
					id := map[string]int{"Alpha": 101, "Delta": 104, "Verified Hypothesis": 102}[query]
					if query == "Alpha" && (mode == "mixed" || mode == "rollback") {
						select {
						case <-fastWorker:
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
					}
					body = fmt.Sprintf(`{"results":[{"id":%d,"title":%q,"release_date":"2024-01-01"}]}`, id, query)
				case path == "/3/movie/101" || path == "/3/movie/104" || path == "/3/movie/102":
					id := path[strings.LastIndex(path, "/")+1:]
					title := map[string]string{"101": "Alpha", "104": "Delta", "102": "Verified Hypothesis"}[id]
					body = fmt.Sprintf(`{"id":%s,"title":"Українська назва","original_title":%q,"release_date":"2024-01-01","overview":"Український опис."}`, id, title)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))

			// Історичний запис ai_resolutions (як у старій БД користувача) сідаємо
			// сирим SQL: робоча логіка R6 не повинна його читати, змінювати чи дописувати.
			if mode == "l2_replay" || mode == "mixed" {
				file := bFile
				if mode == "mixed" {
					file = cFile
				}
				raw, err := sql.Open("sqlite", filepath.Join(dir, "movies.db"))
				if err != nil {
					t.Fatal(err)
				}
				_, err = raw.ExecContext(ctx, `INSERT INTO ai_resolutions (original_filename, resolved_title, year, media_type, confidence, pipeline_version, provider, model, updated_at) VALUES (?, 'Cached Hypothesis', 2024, 'movie', 0.99, 25, 'gemini', 'gemini-2.5-flash', '2026-01-01T00:00:00Z')`, file)
				if err != nil {
					t.Fatal(err)
				}
				if err := raw.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "rollback" || mode == "ai_rollback" {
				db, err := sql.Open("sqlite", filepath.Join(dir, "movies.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				file := aFile
				if mode == "ai_rollback" {
					file = bFile
				}
				_, err = db.ExecContext(ctx, fmt.Sprintf(`
					CREATE TABLE fixture_parent(id INTEGER PRIMARY KEY);
					CREATE TABLE fixture_guard(id INTEGER REFERENCES fixture_parent(id) DEFERRABLE INITIALLY DEFERRED);
					CREATE TRIGGER fixture_abort AFTER INSERT ON movies WHEN NEW.filename = '%s'
						BEGIN INSERT INTO fixture_guard VALUES (1); END;
				`, file))
				if err != nil {
					t.Fatal(err)
				}
			}

			paths := make([]string, len(files))
			for i, file := range files {
				paths[i] = filepath.Join(dir, file)
			}
			var movies []storage.Movie
			var queue, accepted []string
			if mode == "outage" {
				a.diskFileScanner = func(context.Context) ([]string, error) {
					return append(paths, filepath.Join(dir, cFile)), nil
				}
				a.aiModelsCache = a.cfg.GeminiModels
				a.RunScan()
				a.wg.Wait()
			} else {
				movies, queue, _ = a.processScanResults(ctx, a.runTMDBScan(ctx, paths))
				err := a.saveRecognitionBatch(ctx, movies, "tmdb_scan")
				if (err != nil) != (mode == "rollback") {
					t.Errorf("TMDB batch: %v", err)
				}
				if mode == "rollback" && (err == nil || !strings.Contains(err.Error(), "batch commit failed")) {
					t.Errorf("expected failure at SQLite COMMIT: %v", err)
				}
				if mode == "stop_before_ai" {
					cancel()
				}
				accepted = a.processGeminiQueue(ctx, queue, a.aiClient)
			}
			var queued []string
			for _, path := range queue {
				queued = append(queued, filepath.Base(path))
			}
			slices.Sort(queued)
			if mode == "mixed" || mode == "rollback" {
				delta := slices.IndexFunc(movies, func(movie storage.Movie) bool { return movie.Filename == dFile })
				alpha := slices.IndexFunc(movies, func(movie storage.Movie) bool { return movie.Filename == aFile })
				if delta < 0 || alpha <= delta {
					t.Errorf("expected Delta to complete before Alpha, got indices %d, %d", delta, alpha)
				}
			}
			rows, err := a.db.GetAllMovies(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			stored := make(map[string]int)
			for _, row := range rows {
				stored[row.Filename] = row.TmdbID
				if row.Filename == cFile && (row.TitleUA != existing.TitleUA || row.Plot != existing.Plot ||
					row.NeedsReview != existing.NeedsReview || row.ReviewReason != existing.ReviewReason ||
					row.RecognitionSource != existing.RecognitionSource) {
					t.Errorf("confirmed metadata changed: %+v", row)
				}
			}
			wantQueue := []string{bFile}
			wantAI := 1
			wantRows := map[string]int{cFile: 900}
			switch mode {
			case "mixed":
				wantRows[aFile], wantRows[bFile], wantRows[dFile] = 101, 0, 104
			case "outage":
				wantQueue, wantAI = nil, 0
				wantRows[aFile], wantRows[bFile] = 0, 0
			case "rollback":
				wantRows[bFile] = 0
			case "stop_before_ai":
				wantAI = 0
			case "stop_before_next_batch":
				wantQueue = files
				for _, path := range queue[:min(len(queue), 10)] {
					wantRows[filepath.Base(path)] = 0
				}
			case "ai_rollback":
				wantAI = 0
			case "l2_replay":
				// R6: історичний L2 ігнорується, файл іде до AI, гіпотеза не верифікується — unresolved.
				wantRows[bFile] = 0
			}
			mu.Lock()
			defer mu.Unlock()
			metrics := a.tmdbClient.RequestMetrics()
			aiMetrics := a.aiClient.CallMetrics()
			t.Logf("R4 App %s queue=%q wireAI=%v accepted=%v stored=%v search=%d details=%d ai_batches=%d", mode, queued, inputs, accepted, stored, metrics.SearchCalls, metrics.DetailsCalls, aiMetrics.RecognitionBatch)
			wantInput := []string{bFile}
			if mode == "stop_before_next_batch" {
				wantInput = make([]string, 0, 10)
				for _, path := range queue[:min(len(queue), 10)] {
					wantInput = append(wantInput, filepath.Base(path))
				}
				slices.Sort(wantInput)
				if ctx.Err() != context.Canceled {
					t.Error("the second batch barrier did not cancel the operation")
				}
			}
			if !slices.Equal(queued, wantQueue) || len(inputs) != wantAI || wantAI == 1 && !slices.Equal(inputs[0], wantInput) {
				t.Errorf("wrong AI eligibility or requests: queued=%q submitted=%v", queued, inputs)
			}
			if aiMetrics.RecognitionBatch != int64(wantAI) || aiMetrics.Groq != 0 || aiMetrics.Mistral != 0 {
				t.Errorf("wrong AI cascade metrics: %+v", aiMetrics)
			}
			if len(stored) != len(wantRows) {
				t.Errorf("wrong row count: %v, want %v", stored, wantRows)
			}
			for file, id := range wantRows {
				if got, ok := stored[file]; !ok || got != id {
					t.Errorf("stored %s = %d (exists=%t), want %d", file, got, ok, id)
				}
			}
			if len(accepted) != 0 {
				t.Errorf("reported uncommitted or unverified identities: %v", accepted)
			}
			// R6: жодних нових записів L2; засіяні історичні рядки недоторкані.
			wantL2 := 0
			if mode == "mixed" || mode == "l2_replay" {
				wantL2 = 1
			}
			raw, err := sql.Open("sqlite", filepath.Join(dir, "movies.db"))
			if err != nil {
				t.Fatal(err)
			}
			var l2Count int
			if err := raw.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM ai_resolutions").Scan(&l2Count); err != nil {
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			if l2Count != wantL2 {
				t.Errorf("ai_resolutions rows = %d, want %d (no L2 reads/writes in working logic)", l2Count, wantL2)
			}
			if mode == "mixed" || mode == "l2_replay" {
				endpointMu.Lock()
				defer endpointMu.Unlock()
				if mode == "mixed" && wire["/3/search/movie Echo"] != 1 {
					t.Errorf("canceled file retried: %v", wire)
				}
				if wire["/3/search/movie Cached Hypothesis"] != 0 {
					t.Errorf("historical L2 title was searched in TMDB: %v", wire)
				}
			}
		})
	}
}

// --- app_r12a_title_search_test.go ---

type r12aFixture struct {
	name, filename, parent, variant string
	works                           []r10bWork // Search results and details, independent of truth.
	truth                           r10bIdentity
	resultA, resultB                r10bIdentity
	primary, fault                  string
	ai, extraSearch                 int // AI HTTP on a clean miss, extra search HTTP on B.
	repeat, confirmed, poster       bool
}

func r12aFixtures() []r12aFixture {
	movie := r10bMovie(1551025)
	tv := r10bIdentity{"tv", 1551025}
	guarding := r10bWork{id: movie, year: 2026, original: "Guarding Stars", localized: "Охорона зірок"}
	meaning := r10bWork{id: r10bMovie(12001), year: 2026, original: "Все и ничего", localized: "Усе й нічого"}
	other := r10bWork{id: r10bMovie(12002), year: 2026, original: meaning.original, localized: meaning.localized}
	return []r12aFixture{
		{name: "guarding_stars", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", works: []r10bWork{guarding}, truth: movie, resultB: movie, ai: 2, extraSearch: 1, poster: true},
		{name: "guarding_miss", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", truth: movie, ai: 2, extraSearch: 4, repeat: true},
		{name: "without_yo", filename: "Охрана звезд.2026.mkv", ai: 2},
		{name: "primary_success", filename: "Охрана звёзд.2026.mkv", primary: "Охрана звёзд", variant: "Охрана звезд", works: []r10bWork{guarding}, truth: movie, resultA: movie, resultB: movie, repeat: true},
		{name: "multiple_upper_mixed", filename: "Ёлка и ёЖ.2026.mkv", variant: "Елка и еЖ", ai: 2, extraSearch: 4},
		{name: "unknown_year", filename: "Охрана звёзд.1080p.mkv", variant: "Охрана звезд", ai: 2, extraSearch: 2},
		{name: "typed_tv_same_numeric_id", filename: "Охрана звёзд.2026.S01E01.mkv", parent: "Movies", variant: "Охрана звезд", works: []r10bWork{guarding, {id: tv, year: 2026, original: "TV Guarding Stars", localized: "Серіал про зірки"}}, truth: tv, resultB: tv, ai: 2, extraSearch: 1},
		{name: "meaning_collision", filename: "Всё и ничего.2026.mkv", variant: "Все и ничего", works: []r10bWork{meaning}, truth: r10bMovie(12003), resultB: meaning.id, ai: 2, extraSearch: 1},
		{name: "meaning_original", filename: "Все и ничего.2026.mkv", primary: "Все и ничего", works: []r10bWork{meaning}, truth: meaning.id, resultA: meaning.id, resultB: meaning.id},
		{name: "ambiguous_same_year", filename: "Всё и ничего.2026.mkv", variant: "Все и ничего", works: []r10bWork{meaning, other}, truth: other.id, resultB: meaning.id, ai: 2, extraSearch: 1},
		{name: "details_wrong_id", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", works: []r10bWork{guarding}, truth: movie, fault: "id", ai: 2, extraSearch: 4},
		{name: "details_wrong_type", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", works: []r10bWork{guarding}, truth: movie, fault: "type", ai: 2, extraSearch: 4},
		{name: "details_wrong_year_without_query_year", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", works: []r10bWork{guarding}, truth: movie, fault: "year", ai: 2, extraSearch: 3},
		{name: "alias_lookup", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", works: []r10bWork{{id: r10bMovie(12005), year: 2026, original: "Other Planet"}}, ai: 2, extraSearch: 4},
		{name: "partial_http_error", filename: "Охрана звёзд.2026.mkv", primary: "Охрана звёзд", variant: "Охрана звезд", fault: "500", extraSearch: 4},
		{name: "outage", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", fault: "outage", extraSearch: 4},
		{name: "canceled", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", fault: "cancel"},
		{name: "stop_between_attempts", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", fault: "stop"},
		{name: "confirmed", filename: "Охрана звёзд.2026.mkv", variant: "Охрана звезд", truth: movie, resultA: movie, resultB: movie, confirmed: true},
		{name: "named_parent", filename: "Охрана звёзд.2026.mkv", parent: "Далека планета", variant: "Охрана звезд", ai: 2, extraSearch: 4},
		{name: "parent_already_tried_variant", filename: "Охрана звёзд.2026.mkv", parent: "Охрана звезд.2026", variant: "Охрана звезд", ai: 2, extraSearch: 2},
		{name: "generic_parent", filename: "Охрана звёзд.2026.mkv", parent: "Фильмы", variant: "Охрана звезд", ai: 2, extraSearch: 4},
		{name: "grouped_parent_with_yo", filename: "Signal.2026.S01E01.mkv", parent: "Звёздный путь.2026", ai: 2},
		{name: "latin_transliteration", filename: "Ella Makkej.2026.mkv", ai: 2},
		{name: "imdb_first", filename: "Охрана звёзд.2026.tt1234567.mkv", variant: "Охрана звезд", works: []r10bWork{guarding}, truth: movie, resultA: movie, resultB: movie},
	}
}

type r12aObservation struct {
	Name, Group, SearchTitle                            string
	Truth                                               string
	Correct, False, Unresolved, Absent, Review          int
	Search, Details, Aliases, Posters, Find, AI, Commit int
	VariantTitles, VariantAttempts                      int
	Runs                                                int
	Rows                                                []storage.Movie
	Wire                                                []string
}

func TestR12ATitleSearchAB(t *testing.T) {
	variant := os.Getenv("MOVIELIST_R12A_VARIANT")
	if variant == "" {
		t.Skip("Run testdata/r12a/compare.ps1 to compare the baseline and the experimental overlay")
	}
	if variant != "A" && variant != "B" {
		t.Fatal("unexpected R12-A variant", variant)
	}
	for _, f := range r12aFixtures() {
		t.Run(f.name, func(t *testing.T) {
			r12aRunFixture(t, f, variant == "B")
		})
	}
	t.Run("parallel_similar_files", func(t *testing.T) {
		r12aParallelSimilarFiles(t, variant == "B")
	})
}

func r12aParallelSimilarFiles(t *testing.T, useVariant bool) {
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
	a.cfg.TMDBAPIKey = "fixture"
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	var f r12aFixture
	for _, item := range r12aFixtures() {
		if item.name == "meaning_original" {
			f = item
		}
	}
	obs := r12aObservation{}
	var mu sync.Mutex
	handler := r12aTMDB(t, f, &obs, nil, nil)
	rec := &r9bRecorder{}
	a.tmdbClient.SetTransport(rec.roundTrip(func(r *http.Request) r9bResp {
		mu.Lock()
		defer mu.Unlock()
		return handler(r)
	}))
	source := "Всё и ничего.2026.mkv"
	paths := []string{filepath.Join(dir, source), filepath.Join(dir, f.filename)}
	outcomes := make(map[string]int)
	for res := range a.runTMDBScan(t.Context(), paths) {
		outcomes[res.fname] = 0
		if res.tmdbFailed {
			t.Errorf("unexpected TMDB error for %q", res.fname)
		}
		if res.info != nil {
			outcomes[res.fname] = res.info.TMDBID
		}
	}
	wantSource, wantDetails := 0, 1
	if useVariant {
		wantSource, wantDetails = f.truth.id, 2 // The separate filename oracle marks this as a false positive.
	}
	if len(outcomes) != 2 || outcomes[source] != wantSource || outcomes[f.filename] != f.truth.id || obs.Details != wantDetails {
		t.Fatalf("parallel file outcomes=%v, details=%d, want %d/%d, details=%d", outcomes, obs.Details, wantSource, f.truth.id, wantDetails)
	}
}

func r12aRunFixture(t *testing.T, f r12aFixture, useVariant bool) {
	want := f.resultA
	if useVariant {
		want = f.resultB
	}
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
	a.cfg.GeminiModels = []string{"gemini-r12a-flash", "gemini-r12a-pro"}
	a.tmdbClient, a.aiClient = tmdb.NewClient(a.cfg), ai.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	path := filepath.Join(dir, f.parent, f.filename)
	key := a.getFileIdentifier(path)
	if f.confirmed {
		if err := a.db.SaveMoviesBatch(t.Context(), []storage.Movie{{Filename: key, MediaType: f.truth.kind, TmdbID: f.truth.id, TitleEN: "Previously confirmed"}}); err != nil {
			t.Fatal(err)
		}
	}

	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	var primary, semantic atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "gemini-r12a-flash:generateContent":
			primary.Add(1)
		case "gemini-r12a-pro:generateContent":
			semantic.Add(1)
		default:
			t.Errorf("unexpected Gemini path: %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if strings.Contains(r.URL.Path, "-pro:") && !strings.Contains(string(body), "low_confidence") {
			t.Error("semantic retry lost the primary rejection reason")
		}
		row := map[string]any{"request_id": "recognition-0", "action": "abstain"}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, r10bJSON([]map[string]any{row}))
	}))
	t.Cleanup(server.Close)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.scanCancel = cancel
	obs := r12aObservation{Name: f.name, Group: "with_yo", Truth: f.truth.String()}
	if !strings.ContainsAny(f.filename, "ёЁ") {
		obs.Group = "without_yo"
	}
	handler := r12aTMDB(t, f, &obs, cancel, a.StopScan)
	rec := &r9bRecorder{}
	a.tmdbClient.SetTransport(rec.roundTrip(handler))
	run := func() {
		files := a.filterUnprocessed(ctx, []string{path})
		if len(files) == 0 {
			return
		}
		obs.Runs++
		scan := a.recognizeAutomaticScan(ctx, files)
		wantAccepted := 0
		if want.id > 0 {
			wantAccepted = 1
		}
		if scan.tmdbAccepted != wantAccepted || scan.aiAccepted != 0 {
			t.Errorf("unexpected coordinator result %+v", scan)
		}
	}
	run()
	if f.repeat {
		run()
	}

	rows, err := a.db.GetAllMovies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	obs.Rows = rows
	if f.fault == "cancel" || f.fault == "stop" {
		if len(rows) != 0 || ctx.Err() != context.Canceled || a.db.GetState(t.Context(), "last_scan_at") != "" {
			t.Fatal("cancellation failed or changed SQLite")
		}
		obs.Absent = 1
	} else {
		if len(rows) != 1 {
			t.Fatalf("got %d rows, want 1", len(rows))
		}
		row := &rows[0]
		if row.LocalPosterPath != "" {
			row.LocalPosterPath = filepath.Base(row.LocalPosterPath)
		}
		got := r10bIdentity{row.MediaType, row.TmdbID}
		if row.Filename != key || got != want {
			t.Fatalf("row %q/%s, want %q/%s; parsed=%+v; wire=%v", row.Filename, got, key, want, tmdb.ParseFilename(path), rec.snapshot())
		}
		switch {
		case got.id == 0:
			obs.Unresolved = 1
			if !row.NeedsReview || row.ReviewReason != "unresolved" {
				t.Errorf("wrong unresolved review state: %+v", row)
			}
		case got == f.truth:
			obs.Correct = 1
		default:
			obs.False = 1
		}
		if row.NeedsReview {
			obs.Review = 1
		}
		if f.name == "ambiguous_same_year" && useVariant && (!row.NeedsReview || row.ReviewReason != "ambiguous_exact") {
			t.Errorf("ambiguous identity lost its review flag: %+v", row)
		}
		if f.name == "meaning_collision" && useVariant && (row.NeedsReview || row.ReviewReason != "") {
			t.Errorf("expected to reproduce a false positive without a review flag: %+v", row)
		}
	}
	obs.AI = int(primary.Load() + semantic.Load())
	seen := make(map[string]bool)
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var entry struct {
			Message string `json:"msg"`
			Trace   string `json:"trace_id"`
			Label   string `json:"label"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Message == "batch_save_success" {
			obs.Commit++
		}
		if entry.Message == "search_attempt" && strings.HasPrefix(entry.Label, "ё→е") {
			seen[entry.Trace] = true
			obs.VariantAttempts++
		}
	}
	obs.VariantTitles = len(seen)
	obs.Wire = rec.snapshot()
	// Probe the same fixture separately for SearchTitle, which SQLite does not store.
	// The accounting above refers only to the original coordinator runs.
	if want.id > 0 && !f.confirmed {
		probe := tmdb.NewClient(a.cfg)
		defer probe.Close()
		probeRec := &r9bRecorder{}
		probe.SetTransport(probeRec.roundTrip(r12aTMDB(t, f, &r12aObservation{}, cancel, a.StopScan)))
		info, err := probe.FetchFromFilename(t.Context(), path)
		if err != nil || info == nil || info.TMDBID != want.id || string(info.MediaType) != want.kind {
			t.Fatalf("SearchTitle probe failed: %+v, %v", info, err)
		}
		obs.SearchTitle = info.SearchTitle
	}

	wantAI := f.ai * obs.Runs
	if want.id > 0 || (useVariant && (f.fault == "id" || f.fault == "type")) {
		wantAI = 0
	}
	if obs.AI != wantAI || int(primary.Load()) != wantAI/2 || int(semantic.Load()) != wantAI/2 {
		t.Errorf("Gemini primary/semantic = %d/%d, want %d/%d", primary.Load(), semantic.Load(), wantAI/2, wantAI/2)
	}
	if wantCommits := obs.Runs - obs.Absent; obs.Commit != wantCommits {
		t.Errorf("commits = %d, want %d", obs.Commit, wantCommits)
	}
	if obs.Absent != 0 && obs.Search != map[string]int{"cancel": 1, "stop": 2}[f.fault] {
		t.Errorf("TMDB continued after %s: %v", f.fault, obs.Wire)
	}
	r12aCheckVariantRequests(t, f, obs, useVariant)
	t.Logf("R12A %s", r10bJSON(obs))
}

func r12aTMDB(t *testing.T, f r12aFixture, obs *r12aObservation, cancel, stop func()) func(*http.Request) r9bResp {
	empty := r9bOK(`{"results":[]}`)
	return func(r *http.Request) r9bResp {
		p, params := r.URL.Path, r.URL.Query()
		switch {
		case strings.HasPrefix(p, "/3/find/"):
			obs.Find++
			return r9bOK(`{"movie_results":[{"id":1551025}],"tv_results":[]}`)
		case strings.HasPrefix(p, "/3/search/"):
			obs.Search++
			query := params.Get("query")
			kind := filepath.Base(p)
			if f.fault == "cancel" || (f.fault == "stop" && obs.Search == 2) {
				if f.fault == "cancel" {
					cancel()
				} else {
					stop()
				}
			}
			if f.fault == "outage" {
				return r9bResp{status: 404}
			}
			if f.fault == "500" && query == f.primary && params.Get("year") != "" && params.Get("language") == "uk-UA" {
				return r9bOutage()
			}
			if query != f.primary && query != f.variant || query == "" {
				return empty
			}
			if f.fault == "year" && params.Get("year") != "" {
				return empty
			}
			results := make([]map[string]any, 0, len(f.works))
			for _, w := range f.works {
				if w.id.kind != kind {
					continue
				}
				title := query
				if f.name == "alias_lookup" {
					title = w.original
				}
				results = append(results, w.payload(title))
			}
			return r9bOK(string(r10bJSON(map[string]any{"results": results})))
		case strings.HasSuffix(p, "/alternative_titles"):
			obs.Aliases++
			return r9bOK(`{"titles":[],"results":[]}`)
		case strings.HasSuffix(p, "/r12a.jpg"):
			obs.Posters++
			return r9bResp{status: 200, body: "fixture-poster"}
		}
		obs.Details++
		for _, w := range f.works {
			if p != fmt.Sprintf("/3/%s/%d", w.id.kind, w.id.id) {
				continue
			}
			body := w.payload(w.localized)
			body["overview"] = "Український опис цієї історії."
			if params.Get("append_to_response") == "credits" {
				body["credits"] = map[string]any{"cast": []any{}}
			}
			if f.poster {
				body["poster_path"] = "/r12a.jpg"
			}
			switch f.fault {
			case "id":
				body["id"] = w.id.id + 1
			case "type":
				body["media_type"] = "tv"
			case "year":
				body["release_date"] = "2012-01-01"
			}
			return r9bOK(string(r10bJSON(body)))
		}
		t.Errorf("unexpected TMDB endpoint %s", p)
		return r9bResp{status: 404}
	}
}

func r12aCheckVariantRequests(t *testing.T, f r12aFixture, o r12aObservation, useVariant bool) {
	t.Helper()
	if f.variant == "" {
		if o.VariantTitles != 0 || o.VariantAttempts != 0 {
			t.Error("unexpected additional title")
		}
		return
	}
	var requests []string
	for _, call := range o.Wire {
		if !strings.HasPrefix(call, "GET /3/search/") {
			continue
		}
		endpoint, rawQuery, _ := strings.Cut(call, "?")
		params, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatal(err)
		}
		if params.Get("query") == f.variant {
			requests = append(requests, call)
			kind := "movie"
			if f.truth.kind == "tv" {
				kind = "tv"
			}
			if endpoint != "GET /3/search/"+kind || (params.Get("language") != "uk-UA" && params.Get("language") != "ru-RU") {
				t.Errorf("unexpected variant endpoint/language: %s", call)
			}
			if f.name == "unknown_year" && (params.Has("year") || params.Has("first_air_date_year")) {
				t.Errorf("year parameter for file with unknown year: %s", call)
			}
		}
	}
	want := 0
	if f.name == "parent_already_tried_variant" {
		want = 2
	}
	if useVariant {
		want += f.extraSearch * o.Runs
	}
	if len(requests) != want {
		t.Errorf("variant search HTTP: got %v, want %d", requests, want)
	}
	if useVariant && f.extraSearch > 0 {
		limit := 2
		if f.name == "unknown_year" || f.name == "parent_already_tried_variant" {
			limit = 1
		}
		if o.VariantTitles != o.Runs || o.VariantAttempts > limit*o.Runs {
			t.Errorf("variant budget exceeded or no variant claimed: %d titles, %d attempts for %d runs", o.VariantTitles, o.VariantAttempts, o.Runs)
		}
	} else if o.VariantTitles != 0 || o.VariantAttempts != 0 {
		t.Error("unexpected additional title")
	}
	if o.Runs == 1 && len(requests) > 1 {
		for i := range requests {
			if slices.Contains(requests[:i], requests[i]) {
				t.Errorf("duplicate search attempt %s", requests[i])
			}
		}
	}
}

// --- app_r13a_filename_extensions_test.go ---

func TestR13AFilenameExtensionsAutomaticScan(t *testing.T) {
	const title = "Охрана звёзд"
	const tmdbID = 1551025
	for _, fixture := range []struct {
		filename string
		year     int
	}{
		{title + ".mkv", 0},
		{title + ".2026.mkv", 2026},
	} {
		t.Run(fixture.filename, func(t *testing.T) {
			a, dir := newTestAppDB(t, nil)
			a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
			a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
			a.cfg.GeminiModels = []string{"gemini-r13a-flash", "gemini-r13a-pro"}
			a.tmdbClient, a.aiClient = tmdb.NewClient(a.cfg), ai.NewClient(a.cfg)
			t.Cleanup(a.tmdbClient.Close)

			var inference atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch filepath.Base(r.URL.Path) {
				case "gemini-r13a-flash:generateContent", "gemini-r13a-pro:generateContent":
					inference.Add(1)
				default:
					t.Errorf("unexpected Gemini endpoint %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`,
					`[{"request_id":"recognition-0","action":"abstain"}]`)
			}))
			t.Cleanup(server.Close)
			t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)

			work := r10bWork{id: r10bMovie(tmdbID), year: 2026, original: "Guarding Stars", localized: "Охорона зірок"}
			var traffic r12aObservation
			rec := &r9bRecorder{}
			a.tmdbClient.SetTransport(rec.roundTrip(r12aTMDB(t, r12aFixture{
				primary: title, works: []r10bWork{work},
			}, &traffic, nil, nil)))

			path := filepath.Join(dir, fixture.filename)
			parsed := tmdb.ParseFilename(path)
			scan := a.recognizeAutomaticScan(t.Context(), []string{path})
			rows, err := a.db.GetAllMovies(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			wire := rec.snapshot()
			t.Logf("R13A scan %s", r10bJSON(map[string]any{
				"clean_title": parsed.CleanTitle, "year": parsed.Year, "wire": wire,
				"ai": inference.Load(), "rows": rows,
			}))

			searchQuery := url.Values{"query": {title}, "language": {"uk-UA"}}
			if fixture.year != 0 {
				searchQuery.Set("year", strconv.Itoa(fixture.year))
			}
			wantWire := []string{
				"GET /3/search/movie?" + searchQuery.Encode(),
				"GET /3/movie/1551025?append_to_response=credits&language=uk-UA",
			}
			if !slices.Equal(wire, wantWire) || inference.Load() != 0 {
				t.Errorf("TMDB calls = %v, want %v; Gemini calls = %d, want 0", wire, wantWire, inference.Load())
			}
			if parsed.CleanTitle != title || parsed.Year != fixture.year ||
				scan.tmdbAccepted != 1 || scan.aiAccepted != 0 || scan.unresolved != 0 {
				t.Errorf("unexpected parse or scan result: %+v / %+v", parsed, scan)
			}
			if len(rows) != 1 {
				t.Fatalf("got %d SQLite rows, want 1", len(rows))
			}
			row := rows[0]
			if row.Filename != fixture.filename || row.TmdbID != tmdbID || row.MediaType != "movie" ||
				row.TitleEN != work.original || row.TitleUA != work.localized || row.Year != strconv.Itoa(work.year) ||
				row.NeedsReview || row.ReviewReason != "" {
				t.Errorf("unexpected SQLite row: %+v", row)
			}
		})
	}
}

func TestR13ANormalizeCandidatePlaceholder(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"Mr. & Mrs. Smith", "mr & mrs smith"},
		{"Mr. & Mrs. Smith.mkv", "mr & mrs smith"},
		{"WALL.E", "wall e"},
		{"WALL.E.mkv", "wall e"},
		{"Movies/Назва.2026", "movies назва 2026"},
		{"Movies/Назва.2026.m4v", "movies назва 2026"},
		{"The Death of Robin Hood.mkv   ", "the death of robin hood"},
	}
	for _, tt := range tests {
		if got := normalizeCandidatePlaceholder(tt.input); got != tt.want {
			t.Errorf("normalizeCandidatePlaceholder(%q) = %q; want %q", tt.input, got, tt.want)
		}
	}
}

// --- app_r9b_verify_outcome_test.go ---

type r9bRecorder struct {
	mu    sync.Mutex
	calls []string
}

type r9bResp struct {
	status int
	body   string
	err    error
}

func (r *r9bRecorder) roundTrip(handler func(*http.Request) r9bResp) roundTripFunc {
	return func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		q.Del("api_key")
		r.mu.Lock()
		r.calls = append(r.calls, req.Method+" "+req.URL.Path+"?"+q.Encode())
		r.mu.Unlock()
		resp := handler(req)
		if resp.err != nil {
			return nil, resp.err
		}
		return &http.Response{
			StatusCode: resp.status,
			Body:       io.NopCloser(strings.NewReader(resp.body)),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
		}, nil
	}
}

func (r *r9bRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *r9bRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func r9bOK(body string) r9bResp { return r9bResp{status: 200, body: body} }

func r9bOutage() r9bResp { return r9bResp{status: 500, body: "fixture outage"} }

// --- app_r10b_filename_verification_test.go ---

type r10bIdentity struct {
	kind string
	id   int
}

func (id r10bIdentity) String() string {
	if id.id == 0 {
		return "U"
	}
	return fmt.Sprintf("%s:%d", id.kind, id.id)
}

type r10bWork struct {
	id                  r10bIdentity
	year                int
	original, localized string
	alias               string
}

func r10bMovie(id int) r10bIdentity { return r10bIdentity{"movie", id} }

func (w r10bWork) payload(title string) map[string]any {
	date := fmt.Sprintf("%d-01-01", w.year)
	if w.id.kind == "tv" {
		return map[string]any{"id": w.id.id, "name": title, "original_name": w.original, "first_air_date": date}
	}
	return map[string]any{"id": w.id.id, "title": title, "original_title": w.original, "release_date": date}
}

func r10bJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

// --- app_observability_test.go ---

func captureObservability(t *testing.T) (*bytes.Buffer, func(string) []map[string]any) {
	t.Helper()
	var buffer bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug})).
		With("log_schema_version", 2, "session_id", "fixture"))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buffer, func(name string) []map[string]any {
		t.Helper()
		var events []map[string]any
		for line := range strings.SplitSeq(strings.TrimSpace(buffer.String()), "\n") {
			if line == "" {
				continue
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event["msg"] == name {
				events = append(events, event)
			}
		}
		return events
	}
}

func TestObservabilityScanJoinsAIAndPersistence(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "tmdb-fixture", "ai-fixture"
	a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
	a.tmdbClient = tmdb.NewClient(a.cfg)
	defer a.tmdbClient.Close()
	a.aiClient = ai.NewClient(a.cfg)
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.aiModelsCache = a.cfg.GeminiModels

	_, events := captureObservability(t)
	var generated, remoteCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ":generateContent") {
			t.Errorf("unexpected AI request")
		}
		generated.Add(1)
		text := `[{"request_id":"recognition-0","action":"propose","search_title":"Known Identity","year":2024,"media_type":"movie"}]`
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7,"thoughtsTokenCount":3,"totalTokenCount":21}}`, text)
	}))
	defer server.Close()
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		remoteCalls.Add(1)
		body := `{"results":[]}`
		if r.URL.Path == "/3/search/movie" && r.URL.Query().Get("query") == "Known Identity" {
			body = `{"results":[{"id":83,"title":"Known Identity","original_title":"Known Identity","release_date":"2024-01-01"}]}`
		} else if r.URL.Path == "/3/movie/83" {
			body = `{"id":83,"title":"Відома історія","original_title":"Known Identity","alternative_titles":{"titles":[{"title":"Unexpected"}]},"translations":{"translations":[]},"credits":{"cast":[]},"release_date":"2024-01-01","overview":"Український опис."}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	const name = "Unexpected.2024.mkv"
	a.diskFileScanner = func(context.Context) ([]string, error) {
		return []string{filepath.Join(dir, name)}, nil
	}
	a.RunScan()
	a.wg.Wait()
	units, batches, saved := events("recognition_completed"), events("ai_batch_member"), events("recognition_saved")
	if len(units) != 1 || len(batches) != 1 || len(saved) != 2 {
		t.Fatalf("incomplete event chain: units=%d members=%d saves=%d", len(units), len(batches), len(saved))
	}
	unit, member := units[0], batches[0]
	if unit["outcome"] != "ai_accepted" || unit["persistence"] != "committed" || unit["saved_tmdb_id"] != float64(83) ||
		unit["saved_media_type"] != "movie" || unit["ai_reason"] != "tmdb_no_match" ||
		unit["recognition_id"] != member["member_recognition_id"] || unit["recognition_id"] != saved[len(saved)-1]["recognition_id"] ||
		unit["trace_id"] != saved[len(saved)-1]["trace_id"] || unit["file_key"] != utils.FileKey(name) {
		t.Fatalf("unpaired or incorrect recognition: %v %v %v", unit, member, saved[len(saved)-1])
	}
	var tmdbEvents, aiEvents int
	requestIDs := map[any]bool{}
	for _, event := range events("api_request_completed") {
		if requestIDs[event["api_request_id"]] || event["scan_id"] != unit["scan_id"] {
			t.Fatalf("request scope or identity: %v", event)
		}
		requestIDs[event["api_request_id"]] = true
		switch event["provider"] {
		case "tmdb":
			tmdbEvents++
			if event["recognition_id"] != unit["recognition_id"] {
				t.Fatalf("TMDB unit scope missing: %v", event)
			}
		case "gemini":
			aiEvents++
			usage := event["usage"].(map[string]any)
			if event["batch_id"] != member["batch_id"] || event["recognition_id"] != nil ||
				usage["total_tokens"] != float64(21) || usage["thinking_tokens"] != float64(3) ||
				usage["cached_input_tokens"] != nil {
				t.Fatalf("batch attribution or usage: %v", event)
			}
		}
	}
	summary := events("scan_completed")
	if len(summary) != 1 || summary[0]["ai_accepted"] != float64(1) || summary[0]["outcome"] != "completed" ||
		tmdbEvents != int(remoteCalls.Load()) || aiEvents != int(generated.Load()) || aiEvents != 1 {
		t.Fatalf("summary or event counts: %v TMDB=%d/%d AI=%d/%d", summary, tmdbEvents, remoteCalls.Load(), aiEvents, generated.Load())
	}
	metrics, ok := summary[0]["requests_and_outcomes"].(map[string]any)
	if !ok || metrics["gemini.generation"] != float64(aiEvents) ||
		metrics["tmdb.search"] == nil || metrics["tmdb.details"] == nil ||
		metrics["tmdb.search"].(float64)+metrics["tmdb.details"].(float64) != float64(tmdbEvents) {
		t.Fatalf("scan counters did not reconcile with request events: %v", metrics)
	}
}

func TestObservabilityRecognitionStorageAndCancellation(t *testing.T) {
	for _, kind := range []string{"storage_error", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			a, _ := newTestAppDB(t, nil)
			_, events := captureObservability(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, log := startRecognitionLog(ctx)
			unit := startRecognitionUnit(ctx, "failure.mkv")
			unit.selected = storage.Movie{Filename: "failure.mkv", TmdbID: 51, MediaType: "movie"}
			unit.outcome = "tmdb_accepted"
			if kind == "cancelled" {
				cancel()
			} else {
				a.db.Close()
			}
			if err := a.saveRecognitionBatch(ctx, []storage.Movie{unit.selected}, "test"); err == nil {
				t.Fatal("expected a persistence failure")
			}
			log.finish(ctx)
			final := events("recognition_completed")
			if len(final) != 1 || final[0]["outcome"] != kind || final[0]["saved_tmdb_id"] != nil ||
				final[0]["tmdb_id"] != float64(51) || len(events("recognition_saved")) != 0 {
				t.Fatalf("incorrect final event: %v", final)
			}
		})
	}
}

func TestObservabilityManualCorrection(t *testing.T) {
	const name = "example.mkv"
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: name, TmdbID: 19, MediaType: "movie", NeedsReview: true}})
	_, events := captureObservability(t)
	if _, err := a.ConfirmMovieReview(name, 19, "movie"); err != nil {
		t.Fatal(err)
	}
	a.cfg.PostersDir = t.TempDir()
	a.tmdbClient = tmdb.NewClient(a.cfg)
	defer a.tmdbClient.Close()
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/3/tv/19" {
			return nil, errors.New("unexpected request")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			`{"id":19,"name":"Українська назва","original_name":"Series","first_air_date":"2024-01-01","overview":"Український опис."}`))}, nil
	}))
	if err := a.ConfirmTMDBCandidate(CandidateConfirmRequest{Filename: name, TMDBID: 19, MediaType: "tv"}); err != nil {
		t.Fatal(err)
	}
	final := events("manual_correction_completed")
	if len(final) != 2 || final[0]["correction_kind"] != "confirm_identity" || final[0]["old_needs_review"] != true ||
		final[0]["new_needs_review"] != false || final[0]["persistence"] != "committed" ||
		final[1]["correction_kind"] != "replace_identity" || final[1]["old_media_type"] != "movie" ||
		final[1]["new_media_type"] != "tv" || final[0]["file_key"] != final[1]["file_key"] {
		t.Fatalf("manual corrections: %v", final)
	}
}

// --- app_recognition_log_test.go ---

func TestRecognitionSavedLogsPersistedIdentity(t *testing.T) {
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: "verified.mkv", TmdbID: 42, TitleEN: "Verified", MediaType: "movie", RecognitionSource: "tmdb"}})
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ctx := utils.EnsureTrace(context.Background())
	err := a.saveRecognitionBatch(ctx, []storage.Movie{
		{Filename: "verified.mkv", TmdbID: 0, NeedsReview: true, ReviewReason: "unresolved"},
		{Filename: "unknown.mkv", TmdbID: 0, NeedsReview: true, ReviewReason: "unresolved"},
		{Filename: "source:abc/show.mkv", TmdbID: 84, MediaType: "tv", RecognitionSource: "groq", NeedsReview: true, ReviewReason: "low_verification_score", VerificationScore: 0.9},
	}, "gemini_queue")
	if err != nil {
		t.Fatal(err)
	}
	events := make(map[string]map[string]any)
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["msg"] == "recognition_saved" {
			if event["trace_id"] == nil || event["stage"] != "gemini_queue" {
				t.Fatalf("missing operation context: %v", event)
			}
			events[event["file"].(string)] = event
		}
	}
	if len(events) != 3 {
		t.Fatalf("expected three saved identities: %s", output.String())
	}
	verified := events["verified.mkv"]
	if verified["tmdb_id"] != float64(42) || verified["resolved"] != true || verified["recognition_source"] != "tmdb" {
		t.Fatalf("logged submitted placeholder rather than preserved identity: %v", verified)
	}
	unknown := events["unknown.mkv"]
	if unknown["tmdb_id"] != float64(0) || unknown["resolved"] != false || unknown["needs_review"] != true {
		t.Fatalf("incorrect unresolved state: %v", unknown)
	}
	show := events["source:abc/show.mkv"]
	if show["tmdb_id"] != float64(84) || show["media_type"] != "tv" || show["recognition_source"] != "groq" || show["review_reason"] != "low_verification_score" {
		t.Fatalf("incorrect saved identity: %v", show)
	}
}

func TestRecognitionSaveFailureDoesNotLogSuccess(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.saveRecognitionBatch(ctx, []storage.Movie{{Filename: "cancelled.mkv", TmdbID: 42}}, "tmdb_scan"); err == nil {
		t.Fatal("cancelled persistence must fail")
	}
	if strings.Contains(output.String(), "recognition_saved") || strings.Contains(output.String(), "batch_save_success") {
		t.Fatalf("failed persistence reported as successful: %s", output.String())
	}
}

// --- app_rescue_log_test.go ---

func TestIndividualRecognitionKeepsConfirmedIdentity(t *testing.T) {
	const filename = "Signal.2024.mkv"
	a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
		outputs := []ai.RecognizedTitle{{RequestID: "recognition-0", Action: "propose", SearchTitle: "Other Title", MediaType: "movie"}}
		fakeInference(w, outputs)
	})
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/3/search/movie" && r.URL.Query().Get("query") == "Other Title":
			return fixtureResponse(`{"results":[{"id":8,"title":"Other Title","release_date":"2024-01-01"}]}`)
		case r.URL.Path == "/3/movie/8":
			return fixtureResponse(`{"id":8,"title":"Other Title","original_title":"Other Title","overview":"??????????? ????.","release_date":"2024-01-01","runtime":98,"alternative_titles":{"titles":[{"title":"Signal"}]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
		case r.URL.Path == "/3/movie/8/credits":
			return fixtureResponse(`{"id":8,"cast":[]}`)
		}
		return fixtureResponse(`{"results":[]}`)
	}))
	var completion []any
	a.eventEmitter = func(_ context.Context, event string, data ...any) {
		if event == "scan-finished" {
			completion = data
		}
	}
	before := storage.Movie{Filename: filename, TmdbID: 9, MediaType: "movie", TitleEN: "Stored", NeedsReview: true}
	if err := a.db.SaveMoviesBatch(t.Context(), []storage.Movie{before}); err != nil {
		t.Fatal(err)
	}
	result := a.FixIndividual(FixRequest{Filename: filename})
	if result.Outcome != "confirmation_required" || result.Candidate == nil || result.Candidate.TMDBID != 8 ||
		result.Movie == nil || result.Movie.TmdbID != 9 || !result.Movie.NeedsReview {
		t.Fatalf("unexpected result %+v", result)
	}
	if len(completion) != 4 || completion[0] != "Виправлення ШІ" || completion[2] != "confirmation_required" {
		t.Fatalf("unexpected AI completion: %v", completion)
	}
	_, release := a.beginScanOperation("fixture")
	if release == nil {
		t.Fatal("fix failed to release lifecycle")
	}
	defer release()
	if got := a.FixIndividual(FixRequest{Filename: filename}); got.Outcome != "busy" {
		t.Fatalf("busy fix returned %+v", got)
	}
}

func TestIndividualRecognitionStopKeepsPriorHint(t *testing.T) {
	const filename = "Unresolved.2024.mkv"
	var stop func()
	var calls atomic.Int32
	a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		stop()
		fakeInference(w, []ai.RecognizedTitle{{RequestID: "recognition-0", Action: "propose", SearchTitle: "Late", MediaType: "movie"}})
	})
	stop = a.StopScan
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("query") == "Late" {
			t.Error("STOP allowed Search for a late AI response")
		}
		return fixtureResponse(`{"results":[]}`)
	}))
	prior := storage.ReviewCandidate{TMDBID: 15, MediaType: "movie", Title: "Prior hint", Year: 2024}
	if _, err := a.db.SaveUnconfirmedRecognition(t.Context(), []storage.Movie{buildUnresolvedMovie(filename, filename)},
		nil, map[string]storage.ReviewCandidate{filename: prior}); err != nil {
		t.Fatal(err)
	}
	got := a.FixIndividual(FixRequest{Filename: filename})
	movie, hint, err := a.db.GetMovieAndReviewCandidate(t.Context(), filename)
	if got.Outcome != "cancelled" || calls.Load() != 1 || err != nil || movie == nil || movie.TmdbID != 0 || hint != prior {
		t.Fatalf("fix=%+v calls=%d movie=%+v hint=%+v err=%v", got, calls.Load(), movie, hint, err)
	}
}

// --- app_checklist_live_test.go ---

// Opt-in integration checks use actual TMDB data but never save recognition
// results or modify the library. Posters go to a temporary directory.
func TestChecklistLiveTMDB(t *testing.T) {
	if os.Getenv("MOVIELIST_LIVE_TMDB") != "1" {
		t.Skip("opt-in live TMDB check")
	}
	baseDir, err := config.BaseDir() // той самий механізм, що й у main.go
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TMDBAPIKey == "" {
		t.Fatal("TMDB key unavailable")
	}
	cfg.PostersDir = t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := tmdb.NewClient(cfg)
	defer c.Close()
	for _, tt := range []struct {
		filename string
		id       int
	}{
		{"Tretyi_lishnyi_2012_BDRip_AVO_[TC]_by_Dalemake.avi", 72105},
		{"Dorozhnoe.prikljuchenie.1.2000.XviD.HDTVRip.avi", 9285},
	} {
		t.Run(tt.filename, func(t *testing.T) {
			got, err := c.FetchFromFilename(ctx, tt.filename)
			if err != nil {
				t.Fatalf("TMDB check failed: %v", err)
			}
			if got == nil || got.TMDBID != tt.id || got.MediaType != tmdb.MediaTypeMovie {
				t.Fatalf("unexpected result: %+v", got)
			}
			t.Logf("verified movie:%d via TMDB, no AI client", got.TMDBID)
		})
	}
}

// Explicitly opted-in maintenance calls the same validated Models API as UI.
// Only selected_gemini_models is written; movie records are untouched.
func TestChecklistLiveModelsCleanup(t *testing.T) {
	path := os.Getenv("MOVIELIST_CLEANUP_MODELS_DB")
	if path == "" {
		t.Skip("opt-in local Models API cleanup")
	}
	if !filepath.IsAbs(path) {
		t.Fatal("absolute existing database path required")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	db, err := storage.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	a := NewApp()
	baseDir, err := config.BaseDir() // той самий механізм, що й у main.go
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	a.ctx, a.db, a.cfg = ctx, db, cfg
	current := a.configuredGeminiModels()
	selected := []string{}
	for _, model := range current {
		if strings.TrimPrefix(model, "models/") != "gemini-2.0-flash" {
			selected = append(selected, model)
		}
	}
	if len(selected) == len(current) {
		t.Logf("obsolete model absent; selected=%v", current)
		return
	}
	if len(selected) == 0 {
		selected = []string{"gemini-2.5-flash", "gemini-flash-lite-latest"}
	}
	if err := a.SetAIModels(selected); err != nil {
		t.Fatalf("Models API cleanup failed: %v", err)
	}
	persistedSettings, existed, err := config.ReadSettingsFile(cfg.SettingsPath)
	if err != nil || !existed {
		t.Fatalf("read persisted settings.json: existed=%v err=%v", existed, err)
	}
	for _, model := range persistedSettings.AIModels.Gemini {
		if strings.TrimPrefix(model, "models/") == "gemini-2.0-flash" {
			t.Fatal("obsolete model persisted")
		}
	}
	t.Logf("verified persisted Models API selection=%v", persistedSettings.AIModels.Gemini)
}

func TestAutomaticScanAndManualFixSingleFileSkipTVFallback(t *testing.T) {
	const tvSearchOfficeGirls = `{"results":[{"id":40480,"name":"Office Girls","original_name":"小資女孩向前衝","first_air_date":"2011-08-21","vote_count":10}]}`
	const tvDetailsOfficeGirls = `{"id":40480,"name":"Office Girls","original_name":"小資女孩向前衝","first_air_date":"2011-08-21","overview":"Тайванський серіал.","credits":{"cast":[]}}`

	t.Run("automatic_scan_skips_tv_for_single_root_and_single_subfolder_files", func(t *testing.T) {
		a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unexpected AI call", http.StatusBadRequest)
		})
		a.aiClient = nil
		root := t.TempDir()
		a.cfg.MediaFolderPath = root
		a.cfg.MediaSources = []string{root}
		a.tmdbClient.SetMediaRoots(root, []string{root})
		rootFile := filepath.Join(root, "Office Girls (1989).avi")
		subDir := filepath.Join(root, "Office Girls")
		subFile := filepath.Join(subDir, "Office Girls.avi")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{rootFile, subFile} {
			if err := os.WriteFile(p, []byte("video"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		paths, folders, _, err := a.getDiskFiles(t.Context())
		if err != nil || len(paths) != 2 {
			t.Fatalf("getDiskFiles = (%v, %v), want 2 files", paths, err)
		}
		tvCalls := 0
		a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/3/search/tv" {
				tvCalls++
				return fixtureResponse(tvSearchOfficeGirls)
			}
			return fixtureResponse(`{"results":[]}`)
		}))
		ctx := context.WithValue(t.Context(), scanFolderEvidenceKey{}, folders)
		result := a.recognizeAutomaticScan(ctx, paths)
		if result.tmdbAccepted != 0 || result.unresolved != 2 || tvCalls != 0 {
			t.Fatalf("scan=%+v tvCalls=%d, want 0 accepted, 2 unresolved, 0 /search/tv calls", result, tvCalls)
		}
		for _, p := range paths {
			row, err := a.db.GetMovieByFilename(t.Context(), a.getFileIdentifier(p))
			if err != nil || row == nil || row.TmdbID != 0 || !row.NeedsReview {
				t.Fatalf("file %s saved as %+v (err=%v), want unresolved placeholder", p, row, err)
			}
		}
	})

	t.Run("FixIndividual_skips_tv_for_single_file_auto_but_allows_explicit_tv", func(t *testing.T) {
		a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unexpected AI call", http.StatusBadRequest)
		})
		a.aiClient = nil
		root := t.TempDir()
		a.cfg.MediaFolderPath = root
		a.cfg.MediaSources = []string{root}
		a.tmdbClient.SetMediaRoots(root, []string{root})
		a.eventEmitter = func(context.Context, string, ...any) {}
		file := filepath.Join(root, "Office Girls.avi")
		if err := os.WriteFile(file, []byte("video"), 0o600); err != nil {
			t.Fatal(err)
		}
		id := a.getFileIdentifier(file)
		if err := a.db.SaveMovie(t.Context(), buildUnresolvedMovie(id, file)); err != nil {
			t.Fatal(err)
		}
		tvCalls := 0
		a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/tv":
				tvCalls++
				return fixtureResponse(tvSearchOfficeGirls)
			case "/3/tv/40480":
				return fixtureResponse(tvDetailsOfficeGirls)
			default:
				return fixtureResponse(`{"results":[]}`)
			}
		}))

		res := a.FixIndividual(FixRequest{Filename: id})
		if res.Outcome != "unresolved" || tvCalls != 0 {
			t.Fatalf("FixIndividual auto = %+v tvCalls=%d, want unresolved with 0 /search/tv calls", res, tvCalls)
		}
		resTV := a.FixIndividual(FixRequest{Filename: id, MediaType: "tv"})
		if resTV.Outcome != "confirmed" || resTV.Movie == nil || resTV.Movie.TmdbID != 40480 || resTV.Movie.MediaType != "tv" || tvCalls == 0 {
			t.Fatalf("FixIndividual explicit tv = %+v tvCalls=%d, want confirmed tv:40480", resTV, tvCalls)
		}
	})
}
