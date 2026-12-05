package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"movielist-app/internal/storage"
	"movielist-app/internal/web"
)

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
