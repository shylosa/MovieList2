package config

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"movielist-app/internal/version"
)

var dotenvOwnedKeys = []string{
	"TMDB_API_KEY",
	"GEMINI_API_KEY",
	"GROQ_API_KEY",
	"MISTRAL_API_KEY",
	"GOOGLE_SHEET_URL",
	"GOOGLE_SHEET_WORKSHEET_NAME",
}

var legacyNonSensitiveEnvKeys = []string{
	"APP_VERSION", "GITHUB_NAME", "GITHUB_URL", "GITHUB_PAGE_URL", "MEDIA_FOLDER_PATH",
	"EXCLUDE_FOLDERS", "GEMINI_MODELS", "GEMINI_MODEL", "DB_PATH", "HTML_PATH",
	"POSTERS_DIR", "MISTRAL_MODEL", "GITHUB_PAGES_BRANCH", "GROQ_MODEL", "LOG_LEVEL",
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range append(append([]string{}, dotenvOwnedKeys...), legacyNonSensitiveEnvKeys...) {
		t.Setenv(key, "")
	}
}

func TestLoadSecretsAndSheetsFromEnvAndIgnoresOtherNonSensitiveVars(t *testing.T) {
	clearConfigEnv(t)
	dir := t.TempDir()

	// Populate .env with secrets, Google Sheets settings, and legacy non-sensitive keys.
	envBody := strings.Join([]string{
		"TMDB_API_KEY=tmdb-from-dotenv",
		"GEMINI_API_KEY=gemini-from-dotenv",
		"GROQ_API_KEY=groq-from-dotenv",
		"MISTRAL_API_KEY=mistral-from-dotenv",
		"GOOGLE_SHEET_URL=https://docs.google.com/spreadsheets/d/from-env/edit",
		"GOOGLE_SHEET_WORKSHEET_NAME=catalog-tab",
		"LOG_LEVEL=debug",
		"GEMINI_MODELS=gemini-2.0-flash,gemini-1.5-flash",
		"GEMINI_MODEL=gemini-2.0-flash",
		"GROQ_MODEL=legacy-groq",
		"MISTRAL_MODEL=legacy-mistral",
		"MEDIA_FOLDER_PATH=Z:/FromEnv",
		"EXCLUDE_FOLDERS=env_skip",
		"DB_PATH=other.db",
		"HTML_PATH=other.html",
		"POSTERS_DIR=other_posters",
		"GITHUB_NAME=from-env",
		"GITHUB_URL=https://github.com/example/from-env",
		"GITHUB_PAGE_URL=https://example.github.io/from-env",
		"GITHUB_PAGES_BRANCH=from-env-branch",
	}, "\n") + "\n"
	if err := os.WriteFile(EnvFilePath(dir), []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Unset .env-owned process vars so godotenv.Read values from .env are exercised,
	// while keeping legacy non-sensitive vars set in process env too.
	for _, key := range dotenvOwnedKeys {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LOG_LEVEL", "error")
	t.Setenv("GEMINI_MODELS", "gemini-2.0-flash")
	t.Setenv("GROQ_MODEL", "env-groq")
	t.Setenv("MISTRAL_MODEL", "env-mistral")
	t.Setenv("GITHUB_PAGES_BRANCH", "env-branch")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}

	// API secrets AND Google Sheets settings MUST be loaded from .env.
	if cfg.TMDBAPIKey != "tmdb-from-dotenv" ||
		cfg.GeminiAPIKey != "gemini-from-dotenv" ||
		cfg.GroqAPIKey != "groq-from-dotenv" ||
		cfg.MistralAPIKey != "mistral-from-dotenv" {
		t.Fatalf("secrets not loaded from .env: %+v", cfg)
	}
	if cfg.GoogleSheetURL != "https://docs.google.com/spreadsheets/d/from-env/edit" ||
		cfg.SheetWorksheetName != "catalog-tab" {
		t.Fatalf("Google Sheets settings not loaded from .env: url=%q sheet=%q", cfg.GoogleSheetURL, cfg.SheetWorksheetName)
	}

	// All other non-sensitive variables in both .env and process env MUST be ignored.
	if cfg.LogLevel != DefaultLogLevel() {
		t.Fatalf("LogLevel = %q; want default %q", cfg.LogLevel, DefaultLogLevel())
	}
	if cfg.DBPath != filepath.Join(dir, DefaultDBPath) ||
		cfg.HTMLPath != filepath.Join(dir, DefaultHTMLPath) ||
		cfg.PostersDir != filepath.Join(dir, DefaultPostersDir) {
		t.Fatalf("internal paths leaked from env: db=%q html=%q posters=%q", cfg.DBPath, cfg.HTMLPath, cfg.PostersDir)
	}
	if cfg.MediaFolderPath != "" || len(cfg.ExcludeFolders) != 0 {
		t.Fatalf("non-sensitive settings leaked from env: media=%q excl=%v", cfg.MediaFolderPath, cfg.ExcludeFolders)
	}
	if cfg.GithubName != DefaultGithubName ||
		cfg.GithubURL != DefaultGithubURL ||
		cfg.GithubPageURL != DefaultGithubPageURL ||
		cfg.GitHubPagesBranch != DefaultGitHubPagesBranch {
		t.Fatalf("GitHub defaults overridden by env: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.GeminiModels, DefaultGeminiModels()) ||
		!reflect.DeepEqual(cfg.GroqModels, DefaultGroqModels()) ||
		!reflect.DeepEqual(cfg.MistralModels, DefaultMistralModels()) {
		t.Fatalf("AI models leaked from env: gemini=%v groq=%v mistral=%v", cfg.GeminiModels, cfg.GroqModels, cfg.MistralModels)
	}
}

func TestLoadSecretEnvPrecedenceOverDotEnv(t *testing.T) {
	clearConfigEnv(t)
	dir := t.TempDir()
	if err := os.WriteFile(EnvFilePath(dir), []byte("GROQ_API_KEY=from-file\nMISTRAL_API_KEY=from-file\nGOOGLE_SHEET_URL=https://docs.google.com/spreadsheets/d/file/edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GROQ_API_KEY", "gsk_current")
	t.Setenv("MISTRAL_API_KEY", "mistral-secret")
	t.Setenv("GOOGLE_SHEET_URL", "https://docs.google.com/spreadsheets/d/env/edit")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GroqAPIKey != "gsk_current" || cfg.MistralAPIKey != "mistral-secret" ||
		cfg.GoogleSheetURL != "https://docs.google.com/spreadsheets/d/env/edit" {
		t.Fatalf("env precedence mismatch: groq=%q mistral=%q sheet=%q", cfg.GroqAPIKey, cfg.MistralAPIKey, cfg.GoogleSheetURL)
	}
}

func TestLoadUsesSharedBaseDirForEnvAndSettingsPath(t *testing.T) {
	clearConfigEnv(t)
	foreign := t.TempDir()
	t.Chdir(foreign)
	if err := os.WriteFile(filepath.Join(foreign, ".env"), []byte("TMDB_API_KEY=decoy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseDir, err := BaseDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EnvPath != EnvFilePath(baseDir) || cfg.SettingsPath != SettingsFilePath(baseDir) {
		t.Fatalf("paths diverged: env=%q settings=%q baseDir=%q", cfg.EnvPath, cfg.SettingsPath, baseDir)
	}
	if filepath.Dir(cfg.EnvPath) != filepath.Dir(cfg.SettingsPath) || filepath.Dir(cfg.SettingsPath) != baseDir {
		t.Fatalf("settings.json directory (%q) != .env directory (%q) != baseDir (%q)", filepath.Dir(cfg.SettingsPath), filepath.Dir(cfg.EnvPath), baseDir)
	}
}

func TestLoadColdStartDefaults(t *testing.T) {
	clearConfigEnv(t)
	dir := t.TempDir()
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SettingsRecovered {
		t.Fatal("cold start without settings.json must not set SettingsRecovered")
	}
	if cfg.LogLevel != DefaultLogLevel() {
		t.Fatalf("default LogLevel = %q; want %q", cfg.LogLevel, DefaultLogLevel())
	}
	if cfg.GithubName != "" || cfg.GithubURL != "" || cfg.GithubPageURL != "" {
		t.Fatalf("expected empty github_* defaults, got name=%q url=%q page=%q", cfg.GithubName, cfg.GithubURL, cfg.GithubPageURL)
	}
	wantGemini := []string{
		"gemini-2.5-flash",
		"gemini-3.5-flash",
		"gemini-flash-latest",
		"gemini-2.5-flash-lite",
		"gemini-3.5-flash-lite",
		"gemini-flash-lite-latest",
	}
	if !reflect.DeepEqual(cfg.GeminiModels, wantGemini) {
		t.Fatalf("GeminiModels = %v; want %v", cfg.GeminiModels, wantGemini)
	}
	if cfg.DBPath != filepath.Join(dir, "movies.db") ||
		cfg.HTMLPath != filepath.Join(dir, "local_index.html") ||
		cfg.PostersDir != filepath.Join(dir, "posters") {
		t.Fatalf("unexpected path defaults: %+v", cfg)
	}
	if cfg.SheetWorksheetName != "base" || cfg.GitHubPagesBranch != "gh-pages" {
		t.Fatalf("unexpected service defaults: %+v", cfg)
	}
	if slices.Contains(cfg.GeminiModels, "gemini-2.0-flash") {
		t.Fatalf("obsolete gemini-2.0-flash found in cold-start defaults: %v", cfg.GeminiModels)
	}
	if len(cfg.GeminiModels) < 2 {
		t.Fatalf("GeminiModels = %v; want at least 2 defaults", cfg.GeminiModels)
	}
	if len(cfg.GroqModels) < 2 {
		t.Fatalf("GroqModels = %v; want at least 2 fallback models", cfg.GroqModels)
	}
	if len(cfg.MistralModels) < 2 {
		t.Fatalf("MistralModels = %v; want at least 2 fallback models", cfg.MistralModels)
	}
}

func TestLoadReadsSettingsJSONAndIgnoresUnknownFields(t *testing.T) {
	clearConfigEnv(t)
	dir := t.TempDir()
	raw := `{
  "legacy_grok_model": "grok-3-mini",
  "google_sheet_url": "https://docs.google.com/spreadsheets/d/ignored-in-json/edit",
  "unknown_nested": {"flag": true},
  "log_level": "debug",
  "db_path": "data/catalog.db",
  "html_path": "out/index.html",
  "posters_dir": "cache/posters",
  "media_folder_path": "D:/Films",
  "scan_folders": ["D:/Films", "E:/Series"],
  "media_sources": ["D:/Films", "E:/Series"],
  "excluded_folders": ["Trailers", "Samples"],
  "ai_models": {
    "gemini": ["gemini-2.5-pro", "gemini-2.5-flash"],
    "groq": ["openai/gpt-oss-120b", "openai/gpt-oss-20b"],
    "mistral": ["mistral-large-latest", "mistral-small-latest"]
  },
  "github_name": "tester",
  "github_url": "https://github.com/tester/movies",
  "github_page_url": "https://tester.github.io/movies",
  "github_pages_branch": "pages"
}`
	if err := os.WriteFile(SettingsFilePath(dir), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SettingsRecovered {
		t.Fatal("valid settings.json with unknown fields must not trigger recovery")
	}
	if cfg.GoogleSheetURL != "" {
		t.Fatalf("GoogleSheetURL must come from .env, not settings.json: got %q", cfg.GoogleSheetURL)
	}
	if cfg.LogLevel != "debug" {
		t.Fatalf("LogLevel = %q; want debug", cfg.LogLevel)
	}
	if cfg.DBPath != filepath.Join(dir, "data", "catalog.db") ||
		cfg.HTMLPath != filepath.Join(dir, "out", "index.html") ||
		cfg.PostersDir != filepath.Join(dir, "cache", "posters") {
		t.Fatalf("internal paths mismatch: db=%q html=%q posters=%q", cfg.DBPath, cfg.HTMLPath, cfg.PostersDir)
	}
	if cfg.MediaFolderPath != "D:/Films" ||
		!reflect.DeepEqual(cfg.MediaFolders, []string{"D:/Films", "E:/Series"}) ||
		!reflect.DeepEqual(cfg.MediaSources, []string{"D:/Films", "E:/Series"}) ||
		!reflect.DeepEqual(cfg.ExcludeFolders, []string{"Trailers", "Samples"}) {
		t.Fatalf("folder settings mismatch: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.GeminiModels, []string{"gemini-2.5-pro", "gemini-2.5-flash"}) ||
		!reflect.DeepEqual(cfg.GroqModels, []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"}) ||
		!reflect.DeepEqual(cfg.MistralModels, []string{"mistral-large-latest", "mistral-small-latest"}) {
		t.Fatalf("AI models mismatch: gemini=%v groq=%v mistral=%v", cfg.GeminiModels, cfg.GroqModels, cfg.MistralModels)
	}
	if cfg.GithubName != "tester" ||
		cfg.GithubURL != "https://github.com/tester/movies" ||
		cfg.GithubPageURL != "https://tester.github.io/movies" ||
		cfg.GitHubPagesBranch != "pages" {
		t.Fatalf("GitHub settings mismatch: %+v", cfg)
	}
}

func TestLoadRecoversCorruptedSettingsJSONToBackupAndWritesDefaults(t *testing.T) {
	clearConfigEnv(t)
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"invalid_syntax", `{"log_level": "debug", broken`},
		{"empty_file", ""},
		{"json_null", "null"},
		{"json_array", `["not", "an", "object"]`},
		{"wrong_type", `{"ai_models": 42}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			settingsPath := SettingsFilePath(dir)
			backupPath := SettingsBackupPath(dir)

			// Seed a pre-existing .bak to verify replacement succeeds cleanly on Windows.
			if err := os.WriteFile(backupPath, []byte("old-backup"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settingsPath, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}

			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(prev) })

			cfg, err := Load(dir)
			if err != nil {
				t.Fatalf("Load failed on corrupted settings.json: %v", err)
			}
			if !cfg.SettingsRecovered {
				t.Fatal("expected cfg.SettingsRecovered = true")
			}
			if cfg.SettingsBackupPath != backupPath {
				t.Fatalf("SettingsBackupPath = %q; want %q", cfg.SettingsBackupPath, backupPath)
			}

			// Original corrupted bytes must be preserved in settings.json.bak.
			bakData, err := os.ReadFile(backupPath)
			if err != nil {
				t.Fatalf("read settings.json.bak: %v", err)
			}
			if string(bakData) != tc.content {
				t.Fatalf("backup content = %q; want %q", string(bakData), tc.content)
			}

			// Fresh valid settings.json must exist with clean cold-start defaults.
			fresh, existed, err := ReadSettingsFile(settingsPath)
			if err != nil || !existed {
				t.Fatalf("fresh settings.json unreadable: existed=%v err=%v", existed, err)
			}
			if fresh.LogLevel != DefaultLogLevel() ||
				slices.Contains(fresh.AIModels.Gemini, "gemini-2.0-flash") ||
				len(fresh.AIModels.Groq) < 2 ||
				len(fresh.AIModels.Mistral) < 2 {
				t.Fatalf("fresh recovered defaults unexpected: %+v", fresh)
			}

			// Recovery must log a WARN entry.
			if !strings.Contains(logs.String(), `"level":"WARN"`) ||
				!strings.Contains(logs.String(), `"msg":"settings_corrupted_recovered"`) {
				t.Fatalf("expected WARN log for settings recovery, got: %s", logs.String())
			}
		})
	}
}

func TestSettingsStoreAtomicSaveReloadFormatAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	path := SettingsFilePath(dir)

	initial := DefaultSettings()
	initial.LogLevel = "debug"
	initial.GithubURL = "https://github.com/tester/repo?a=1&b=2"
	initial.ScanFolders = []string{"D:/Movies"}
	initial.ExcludedFolders = []string{"Temp"}

	store := NewSettingsStore(path, initial)
	if err := store.Save(initial); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatal("settings.json must not contain UTF-8 BOM")
	}
	if bytes.Contains(raw, []byte("\r\n")) || bytes.Contains(raw, []byte("\r")) {
		t.Fatal("settings.json must use LF line endings only")
	}
	if !bytes.HasSuffix(raw, []byte("\n")) {
		t.Fatal("settings.json must end with LF")
	}
	if !bytes.Contains(raw, []byte("a=1&b=2")) {
		t.Fatalf("URL ampersand was HTML-escaped: %s", string(raw))
	}
	if !bytes.Contains(raw, []byte("\n  \"log_level\": \"debug\"")) {
		t.Fatalf("settings.json is not pretty-printed: %s", string(raw))
	}

	// Ensure no leftover temp files remain in the directory.
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "settings.json" {
		t.Fatalf("unexpected files after atomic write: entries=%v err=%v", entries, err)
	}

	// Concurrent updates must not corrupt or race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := store.Update(func(s *Settings) error {
				if idx%2 == 0 {
					s.LogLevel = "debug"
				} else {
					s.ExcludedFolders = []string{"Temp", "Cache"}
				}
				return nil
			})
			if err != nil {
				t.Errorf("concurrent update %d failed: %v", idx, err)
			}
			_ = store.Get()
		}(i)
	}
	wg.Wait()

	reloaded, err := store.Reload()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.LogLevel != "debug" || !reflect.DeepEqual(reloaded.ExcludedFolders, []string{"Temp", "Cache"}) {
		t.Fatalf("reloaded settings mismatch: %+v", reloaded)
	}

	// Verify valid JSON on disk and no leftover temp files after concurrent writes.
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("settings.json corrupted after concurrent writes: %v", err)
	}
	entries, err = os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("leftover temp files after concurrent writes: %v", entries)
	}
}

// TestBaseDirRegularBuildAlwaysUsesExecutableDir verifies the production rule:
// regular builds (without build tag "dev") always use the executable directory
// regardless of process CWD.
func TestBaseDirRegularBuildAlwaysUsesExecutableDir(t *testing.T) {
	if devMode {
		t.Skip("dev build uses CWD; see config_dev_test.go")
	}
	foreign := t.TempDir()
	t.Chdir(foreign)
	exeDir, err := ExecutableDir()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := BaseDir(); err != nil || got != exeDir {
		t.Fatalf("BaseDir() = %q, %v; want executable directory %q", got, err, exeDir)
	}
	for _, exe := range []string{
		filepath.Join(foreign, "movielist-app.exe"),
		filepath.Join(foreign, "build", "movielist-app.exe"),
		filepath.Join(foreign, "bin", "movielist-app.exe"),
		filepath.Join(foreign, "build", "bin", "movielist-app.exe"),
	} {
		got := baseDirForExe(exe)
		wantDir := filepath.Dir(exe)
		if got != wantDir {
			t.Fatalf("base dir for %q = %q; want executable directory %q", exe, got, wantDir)
		}
		if EnvFilePath(got) != filepath.Join(wantDir, ".env") || SettingsFilePath(got) != filepath.Join(wantDir, "settings.json") {
			t.Fatalf("file path parity mismatch for %q", exe)
		}
	}
}

func TestLoadRejectsInternalPathsOutsideInstallation(t *testing.T) {
	clearConfigEnv(t)
	for _, tc := range []struct {
		name string
		body string
	}{
		{"db_path", `{"db_path": "../elsewhere"}`},
		{"html_path", `{"html_path": "../elsewhere"}`},
		{"posters_dir", `{"posters_dir": "../elsewhere"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(SettingsFilePath(dir), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(dir); err == nil {
				t.Fatalf("%s escaped the installation directory", tc.name)
			}
		})
	}
}

func TestFormatSettingsJSONSerializesOnlyScanAndExcludedFolders(t *testing.T) {
	origMode := version.BuildMode
	t.Cleanup(func() { version.BuildMode = origMode })
	version.BuildMode = "release"

	s := DefaultSettings()
	formatted, err := FormatSettingsJSON(s)
	if err != nil {
		t.Fatalf("FormatSettingsJSON failed: %v", err)
	}
	if strings.Contains(formatted, `"media_folder_path"`) || strings.Contains(formatted, `"media_sources"`) {
		t.Fatalf("deprecated folder keys must not be serialized:\n%s", formatted)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(formatted), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if _, ok := parsed["scan_folders"]; !ok {
		t.Fatalf("missing scan_folders in formatted settings:\n%s", formatted)
	}
	if _, ok := parsed["excluded_folders"]; !ok {
		t.Fatalf("missing excluded_folders in formatted settings:\n%s", formatted)
	}
	if parsed["log_level"] != "info" {
		t.Fatalf("release default log_level = %v; want info", parsed["log_level"])
	}
	if parsed["github_name"] != "" || parsed["github_url"] != "" || parsed["github_page_url"] != "" {
		t.Fatalf("expected clean empty github_* defaults, got %+v", parsed)
	}
}

func TestSettingsLegacyFolderMigrationIntoScanFolders(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{
			name: "legacy_media_folder_path_only",
			raw:  `{"media_folder_path": "D:/Films"}`,
			want: []string{"D:/Films"},
		},
		{
			name: "legacy_media_sources_only",
			raw:  `{"media_sources": ["D:/Films", "E:/Series"]}`,
			want: []string{"D:/Films", "E:/Series"},
		},
		{
			name: "legacy_both_with_empty_scan_folders_deduped",
			raw:  `{"media_folder_path": "D:/Films", "scan_folders": [], "media_sources": ["D:/Films", "E:/Series"]}`,
			want: []string{"D:/Films", "E:/Series"},
		},
		{
			name: "explicit_scan_folders_takes_precedence",
			raw:  `{"media_folder_path": "D:/Old", "scan_folders": ["F:/Active"], "media_sources": ["D:/Old", "E:/Other"]}`,
			want: []string{"F:/Active"},
		},
		{
			name: "clean_empty_scan_folders_stays_empty",
			raw:  `{"scan_folders": [], "excluded_folders": []}`,
			want: []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := SettingsFilePath(dir)
			if err := os.WriteFile(path, []byte(tc.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			s, existed, err := ReadSettingsFile(path)
			if err != nil || !existed {
				t.Fatalf("ReadSettingsFile failed: existed=%v err=%v", existed, err)
			}
			if !reflect.DeepEqual(s.ScanFolders, tc.want) {
				t.Fatalf("ScanFolders = %#v; want %#v", s.ScanFolders, tc.want)
			}

			validated, err := ParseAndValidateSettingsJSON(tc.raw, dir)
			if err != nil {
				t.Fatalf("ParseAndValidateSettingsJSON failed: %v", err)
			}
			if !reflect.DeepEqual(validated.ScanFolders, tc.want) {
				t.Fatalf("validated ScanFolders = %#v; want %#v", validated.ScanFolders, tc.want)
			}

			// Re-saving migrated settings must strip deprecated folder keys.
			if err := WriteSettingsFile(path, s); err != nil {
				t.Fatal(err)
			}
			diskRaw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(diskRaw), `"media_folder_path"`) || strings.Contains(string(diskRaw), `"media_sources"`) {
				t.Fatalf("re-saved settings.json still contains deprecated keys:\n%s", string(diskRaw))
			}
		})
	}
}

func TestBuildModeAwareLogLevelDefaultsAutoAndOverrides(t *testing.T) {
	origMode := version.BuildMode
	t.Cleanup(func() { version.BuildMode = origMode })

	for _, tc := range []struct {
		mode        string
		wantDefault string
	}{
		{"dev", "debug"},
		{"release", "info"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			version.BuildMode = tc.mode
			if got := DefaultLogLevel(); got != tc.wantDefault {
				t.Fatalf("DefaultLogLevel() in %s = %q; want %q", tc.mode, got, tc.wantDefault)
			}
			if got := DefaultSettings().LogLevel; got != tc.wantDefault {
				t.Fatalf("DefaultSettings().LogLevel in %s = %q; want %q", tc.mode, got, tc.wantDefault)
			}
			if got := ResolveLogLevel(""); got != tc.wantDefault {
				t.Fatalf("ResolveLogLevel(\"\") in %s = %q; want %q", tc.mode, got, tc.wantDefault)
			}
			if got := ResolveLogLevel("auto"); got != tc.wantDefault {
				t.Fatalf("ResolveLogLevel(\"auto\") in %s = %q; want %q", tc.mode, got, tc.wantDefault)
			}
			if got := ResolveLogLevel(" AUTO "); got != tc.wantDefault {
				t.Fatalf("ResolveLogLevel(\" AUTO \") in %s = %q; want %q", tc.mode, got, tc.wantDefault)
			}

			// Explicit overrides always win regardless of build mode.
			for _, override := range []string{"debug", "info", "warn", "error"} {
				if got := ResolveLogLevel(override); got != override {
					t.Fatalf("ResolveLogLevel(%q) in %s = %q; want %q", override, tc.mode, got, override)
				}
			}

			// Verify Load resolves "auto" and empty values on Config while preserving "auto" in Settings.
			clearConfigEnv(t)
			dir := t.TempDir()
			if err := os.WriteFile(SettingsFilePath(dir), []byte(`{"log_level": "auto"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			s, _, err := ReadSettingsFile(SettingsFilePath(dir))
			if err != nil {
				t.Fatal(err)
			}
			if s.LogLevel != "auto" {
				t.Fatalf("ReadSettingsFile LogLevel = %q; want preserved \"auto\"", s.LogLevel)
			}
			cfg, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LogLevel != tc.wantDefault {
				t.Fatalf("Load with log_level=auto in %s gave cfg.LogLevel = %q; want %q", tc.mode, cfg.LogLevel, tc.wantDefault)
			}

			// Explicit override in settings.json overrides build mode default.
			override := "warn"
			if err := os.WriteFile(SettingsFilePath(dir), []byte(`{"log_level": "`+override+`"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err = Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LogLevel != override {
				t.Fatalf("Load with explicit override %q in %s gave %q", override, tc.mode, cfg.LogLevel)
			}
		})
	}
}
