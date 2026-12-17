package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/sheets"
	"movielist-app/internal/storage"
	"movielist-app/internal/utils"
	"movielist-app/internal/web"
)

type portableFoldersOracle struct {
	Root    string   `json:"root"`
	Folders []string `json:"folders"`
	Sources []string `json:"sources"`
}

func TestPortableInstallation(t *testing.T) {
	if mode := os.Getenv("MOVIELIST_PORTABLE_TEST_CHILD"); mode != "" {
		checkPortableInstallation(t, mode)
		return
	}

	sandbox := t.TempDir()
	install := filepath.Join(sandbox, "MovieList # 100% Україна")
	foreign := filepath.Join(sandbox, "foreign")
	media := []string{filepath.Join(sandbox, "Media"), filepath.Join(sandbox, "Other media")}
	for _, dir := range append([]string{install, foreign}, media...) {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Base(self)
	input, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := os.OpenFile(filepath.Join(install, exe), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0755)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatalf("copy test executable: %v / %v", copyErr, closeErr)
	}

	dotenv := "TMDB_API_KEY=portable-secret\nGOOGLE_SHEET_URL=https://docs.google.com/spreadsheets/d/fixture/edit\nGOOGLE_SHEET_WORKSHEET_NAME=base\n"
	portableWrite(t, install, ".env", dotenv)
	installSettings := config.DefaultSettings()
	installSettings.DBPath = "movies.db"
	installSettings.PostersDir = "cache/posters"
	installSettings.HTMLPath = "showcase/local_index.html"
	installSettings.MediaFolderPath = media[0]
	installSettings.ScanFolders = media
	installSettings.MediaSources = media
	installSettings.ExcludedFolders = []string{"skip", filepath.Join(media[1], "private")}
	if err := config.WriteSettingsFile(config.SettingsFilePath(install), installSettings); err != nil {
		t.Fatal(err)
	}
	portableWrite(t, install, "credentials.json", `{"type":"authorized_user","client_id":"fixture","client_secret":"fixture","refresh_token":"fixture"}`)
	portableWrite(t, install, "showcase/local_index.html", "old showcase")
	portableWrite(t, install, "cache/posters/relative #%.jpg", "relative")
	portableWrite(t, install, "cache/posters/legacy.jpg", "legacy")
	portableWrite(t, install, "cache/posters/manual.jpg", "manual")
	portableWrite(t, install, "cache/posters/orphan.jpg", "orphan")
	portableWrite(t, foreign, ".env", "TMDB_API_KEY=decoy\n")
	portableWrite(t, foreign, "settings.json", `{"db_path":"decoy.db","posters_dir":"decoy","html_path":"decoy.html"}`+"\n")
	portableWrite(t, foreign, "credentials.json", "invalid decoy")
	portableWrite(t, foreign, "movies.db", "database decoy")

	ctx := t.Context()
	dbPath := filepath.Join(install, "movies.db")
	db, err := storage.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	mediaConfig := &config.Config{MediaFolderPath: media[0], MediaFolders: media}
	fixture := []storage.Movie{
		{Filename: mediaConfig.MediaIdentifier(filepath.Join(media[1], "relative.mkv")), TmdbID: 17, TitleUA: "Перша назва", TitleEN: "First", Plot: "First plot", Year: "2021", MediaType: "movie", LocalPosterPath: filepath.Join("cache", "posters", "relative #%.jpg")},
		{Filename: "manual.mkv", TmdbID: 29, TitleUA: "Друга назва", TitleEN: "Second", Plot: "Second plot", Year: "2022", MediaType: "tv", LocalPosterPath: filepath.Join(install, "cache", "posters", "legacy.jpg")},
	}
	if err := db.SaveMoviesBatch(ctx, fixture); err != nil {
		t.Fatal(err)
	}
	state := portableFoldersOracle{Root: media[0], Folders: media, Sources: media}
	expected, err := db.GetAllMovies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatal(err)
	}
	oracle, err := json.Marshal(struct {
		Movies  []storage.Movie
		Folders portableFoldersOracle
	}{expected, state})
	if err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, mode, base, cwd string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), filepath.Join(base, exe), "-test.run=^TestPortableInstallation$", "-test.v")
		cmd.Dir = cwd
		for _, entry := range cmd.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			switch strings.ToUpper(key) {
			case "TMDB_API_KEY", "DB_PATH", "POSTERS_DIR", "HTML_PATH", "GOOGLE_SHEET_URL", "GOOGLE_SHEET_WORKSHEET_NAME", "MEDIA_FOLDER_PATH",
				"MOVIELIST_PORTABLE_TEST_CHILD", "MOVIELIST_PORTABLE_TEST_ORACLE":
				continue
			}
			cmd.Env = append(cmd.Env, entry)
		}
		cmd.Env = append(cmd.Env, "MOVIELIST_PORTABLE_TEST_CHILD="+mode, "MOVIELIST_PORTABLE_TEST_ORACLE="+string(oracle))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("portable subprocess: %v\n%s", err, output)
		}
	}
	for _, tc := range []struct{ name, cwd string }{
		{"exe_cwd", install}, {"parent_cwd", sandbox}, {"foreign_cwd", foreign},
	} {
		t.Run(tc.name, func(t *testing.T) { run(t, "existing", install, tc.cwd) })
	}

	// Звичайна production-збірка в build/bin зі стороннім CWD має взяти
	// базовою директорією каталог цього EXE (build/bin), а не CWD і не
	// батьківський каталог встановлення.
	binInstall := filepath.Join(sandbox, "BinInstall")
	binBase := filepath.Join(binInstall, "build", "bin")
	if err := os.CopyFS(binBase, os.DirFS(install)); err != nil { // CopyFS копіює й тестовий EXE
		t.Fatal(err)
	}
	t.Run("exe_in_build_bin_foreign_cwd", func(t *testing.T) { run(t, "existing", binBase, foreign) })

	copyParent := sandbox
	// An optional writable directory on a second drive exercises actual cross-volume copying.
	if dir := os.Getenv("MOVIELIST_PORTABLE_COPY_PARENT"); dir != "" {
		copyParent, err = os.MkdirTemp(dir, "movielist-portable-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(copyParent); err != nil {
				t.Error(err)
			}
		})
	}
	moved := filepath.Join(copyParent, "Copied MovieList")
	if err := os.CopyFS(moved, os.DirFS(install)); err != nil {
		t.Fatal(err)
	}
	t.Logf("copy volumes %q -> %q", filepath.VolumeName(install), filepath.VolumeName(moved))
	t.Run("relocated", func(t *testing.T) { run(t, "existing", moved, foreign) })
	t.Run("cleanup_and_delete", func(t *testing.T) { run(t, "cleanup", moved, foreign) })
	t.Run("copy_to_parent", func(t *testing.T) {
		if err := os.CopyFS(sandbox, os.DirFS(install)); err != nil {
			t.Fatal(err)
		}
		run(t, "existing", sandbox, foreign)
	})
	t.Run("fresh_install", func(t *testing.T) {
		fresh := filepath.Join(sandbox, "Fresh MovieList")
		if err := os.CopyFS(fresh, os.DirFS(install)); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".env", "settings.json", "movies.db"} {
			if err := os.Remove(filepath.Join(fresh, name)); err != nil {
				t.Fatal(err)
			}
		}
		run(t, "fresh", fresh, foreign)
	})
	if data, err := os.ReadFile(filepath.Join(foreign, "movies.db")); err != nil || string(data) != "database decoy" {
		t.Fatalf("foreign database was touched: %v", err)
	}
	if entries, err := os.ReadDir(foreign); err != nil || len(entries) != 4 {
		t.Fatalf("unexpected files in foreign CWD: %v / %v", entries, err)
	}
	for _, dir := range []string{install, moved, sandbox, binBase} {
		if data, err := os.ReadFile(filepath.Join(dir, ".env")); err != nil || string(data) != dotenv {
			t.Fatalf("portable .env was changed: %v", err)
		}
	}
}

func checkPortableInstallation(t *testing.T, mode string) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(self)
	// той самий механізм визначення базового каталогу, що й у main.go
	baseDir, err := config.BaseDir()
	if err != nil {
		t.Fatal(err)
	}
	logsDir := config.LogsDir(baseDir)
	utils.InitLogger(logsDir, utils.BuildMetadata{})
	defer utils.CloseLogger()
	cfg, err := config.Load(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		cfg.BaseDir:      dir,
		cfg.EnvPath:      filepath.Join(dir, ".env"),
		cfg.SettingsPath: filepath.Join(dir, "settings.json"),
		cfg.DBPath:       filepath.Join(dir, "movies.db"),
		logsDir:          filepath.Join(dir, "logs"),
	} {
		if path != want {
			t.Fatalf("path = %q, want %q", path, want)
		}
	}
	slog.Info("portable_test_startup")
	a := NewApp()
	a.cfg = cfg
	ctx := t.Context()
	a.startup(ctx)
	defer a.shutdown(ctx)

	movies, err := a.db.GetAllMovies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfg.DBPath); err != nil {
		t.Fatal(err)
	}
	if mode == "fresh" {
		if len(movies) != 0 || cfg.HTMLPath != filepath.Join(dir, "local_index.html") ||
			cfg.PostersDir != filepath.Join(dir, "posters") {
			t.Fatal("fresh installation did not use the executable directory and defaults")
		}
		if _, err := os.Stat(filepath.Join(dir, "settings.json")); err != nil {
			t.Fatalf("fresh installation did not initialize settings.json beside executable: %v", err)
		}
		return
	}
	var expected struct {
		Movies  []storage.Movie
		Folders portableFoldersOracle
	}
	if err := json.Unmarshal([]byte(os.Getenv("MOVIELIST_PORTABLE_TEST_ORACLE")), &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(movies, expected.Movies) {
		t.Fatalf("stored movies changed: %+v", movies)
	}
	folders := a.GetScanFolders()
	if folders.Root != expected.Folders.Root || !reflect.DeepEqual(folders.Folders, expected.Folders.Folders) ||
		!reflect.DeepEqual(cfg.MediaSources, expected.Folders.Sources) ||
		!reflect.DeepEqual(folders.Excluded, []string{"skip", filepath.Join(folders.Folders[1], "private")}) {
		t.Fatalf("external source settings changed: %+v", folders)
	}
	display, err := a.GetMovies()
	if err != nil || len(display) != 2 || display[0].FilePath != filepath.Join(folders.Folders[1], "relative.mkv") {
		t.Fatalf("media key did not resolve to its original source: %v / %v", display, err)
	}
	posters := map[string]string{"relative #%.jpg": "relative", "legacy.jpg": "legacy"}
	for _, m := range movies {
		name := filepath.Base(m.LocalPosterPath)
		path := cfg.ResolvePosterPath(m.LocalPosterPath)
		if expected := filepath.Join(dir, "cache", "posters", name); path != expected {
			t.Fatalf("poster path = %q, want %q", path, expected)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != posters[name] {
			t.Fatalf("poster %q unavailable: %v", name, err)
		}
	}
	if path := cfg.ResolvePosterPath(filepath.Join(t.TempDir(), "unrelated", "legacy.jpg")); path != "" {
		t.Fatalf("unrelated legacy path resolved to a local file: %q", path)
	}
	if ref, err := a.tmdbClient.DownloadPoster(ctx, "", "legacy"); err != nil || ref != filepath.Join("cache", "posters", "legacy.jpg") {
		t.Fatalf("poster reuse should return portable reference without a request: %q / %v", ref, err)
	}
	if _, err := sheets.NewClient(ctx, cfg); err != nil {
		t.Fatal("test credentials could not initialize offline Sheets client:", err)
	}
	if err := web.Generate(cfg, movies, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "showcase", "local_index.html")
	html, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{`src="../cache/posters/relative%20%23%25.jpg"`, `src="../cache/posters/legacy.jpg"`, "data:image/png;base64,iVBOR"} {
		if !strings.Contains(string(html), mark) {
			t.Errorf("showcase missing %q", mark)
		}
	}
	if logs, err := os.ReadFile(filepath.Join(dir, "logs", "app.jsonl")); err != nil || !strings.Contains(string(logs), "portable_test_startup") {
		t.Fatalf("logs are unavailable beside the executable: %v", err)
	}
	if mode != "cleanup" {
		return
	}
	checked, deleted, err := a.db.CleanOrphanPosters(ctx, cfg)
	if err != nil || checked != 4 || deleted != 1 {
		t.Fatalf("poster cleanup: checked=%d deleted=%d error=%v", checked, deleted, err)
	}
	for _, name := range []string{"relative #%.jpg", "legacy.jpg", "manual.jpg"} {
		if _, err := os.Stat(filepath.Join(cfg.PostersDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	a.eventEmitter = nil
	if err := a.DeleteMovie("manual.mkv"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.PostersDir, "legacy.jpg")); !os.IsNotExist(err) {
		t.Fatalf("deletion did not remove the relocated poster: %v", err)
	}
}

// TestDevBuildUsesProjectRootAsBaseDir перевіряє справжній dev-режим `wails dev`:
// wails dev компілює застосунок із build tag "dev" у <проєкт>/build/bin і запускає
// його з CWD = корінь проєкту. Тест збирає тестовий бінарник internal/config із
// тим самим тегом dev, кладе його в <проєкт>/build/bin і запускає з CWD = корінь
// проєкту: той має взяти .env, БД і постери з папки розробки, а не з каталогу
// бінарника чи стороннього CWD.
func TestDevBuildUsesProjectRootAsBaseDir(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain unavailable for the dev-tag test build")
	}
	sandbox := t.TempDir()
	project := filepath.Join(sandbox, "project")
	bin := filepath.Join(project, "build", "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(sandbox, "foreign")
	if err := os.Mkdir(foreign, 0755); err != nil {
		t.Fatal(err)
	}

	moduleRoot, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	devTest := filepath.Join(bin, "config-dev.test")
	build := exec.CommandContext(t.Context(), goBin, "test", "-tags", "dev", "-c", "-o", devTest, "movielist-app/internal/config")
	build.Dir = moduleRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("dev-tag test build: %v\n%s", err, out)
	}

	portableWrite(t, project, ".env", "TMDB_API_KEY=dev-secret-key\nLOG_LEVEL=warn\n")
	portableWrite(t, project, "settings.json", `{"log_level":"debug","db_path":"movies.db","posters_dir":"posters","html_path":"local_index.html"}`+"\n")
	portableWrite(t, foreign, ".env", "TMDB_API_KEY=decoy-secret\n")
	portableWrite(t, foreign, "settings.json", `{"log_level":"warn","db_path":"decoy.db","posters_dir":"decoy","html_path":"decoy.html"}`+"\n")

	cmd := exec.CommandContext(t.Context(), devTest, "-test.run=^TestBaseDirDevBuildUsesProjectCWD$", "-test.v")
	cmd.Dir = project // wails dev запускає бінарник із CWD = корінь проєкту
	for _, entry := range cmd.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "TMDB_API_KEY", "DB_PATH", "POSTERS_DIR", "HTML_PATH", "LOG_LEVEL", "MOVIELIST_DEV_BASE_DIR_CHILD":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "MOVIELIST_DEV_BASE_DIR_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dev subprocess: %v\n%s", err, out)
	}
	if entries, err := os.ReadDir(foreign); err != nil || len(entries) != 2 {
		t.Fatalf("foreign CWD was touched: %v / %v", entries, err)
	}
	if _, err := os.Stat(filepath.Join(bin, "movies.db")); !os.IsNotExist(err) {
		t.Fatalf("dev run touched the binary directory: movies.db exists (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(bin, ".env")); !os.IsNotExist(err) {
		t.Fatalf("dev run touched the binary directory: .env exists (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("dev run touched the binary directory: settings.json exists (%v)", err)
	}
}

func portableWrite(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}
