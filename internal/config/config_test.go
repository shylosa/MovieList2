package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

var configEnvKeys = []string{
	"APP_VERSION", "GITHUB_NAME", "GITHUB_URL", "GITHUB_PAGE_URL", "MEDIA_FOLDER_PATH",
	"EXCLUDE_FOLDERS", "GEMINI_API_KEY", "GEMINI_MODELS", "TMDB_API_KEY", "DB_PATH",
	"HTML_PATH", "POSTERS_DIR", "GOOGLE_SHEET_URL", "GOOGLE_SHEET_WORKSHEET_NAME",
	"GROK_API_KEY", "GROK_MODEL", "GITHUB_PAGES_BRANCH",
	"GROQ_API_KEY", "GROQ_MODEL", "LOG_LEVEL",
}

func TestLoadGroqSettingsAndLegacyKeyCompatibility(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("GROK_API_KEY", "gsk_legacy")
	if cfg := mustLoad(t); cfg.GroqAPIKey != "gsk_legacy" || cfg.GrokAPIKey != "" || cfg.GroqModel != "openai/gpt-oss-120b" {
		t.Fatalf("Groq legacy key compatibility failed: groq=%q grok=%q model=%q", cfg.GroqAPIKey, cfg.GrokAPIKey, cfg.GroqModel)
	}
	t.Setenv("GROQ_API_KEY", "gsk_current")
	t.Setenv("GROQ_MODEL", "openai/gpt-oss-20b")
	if cfg := mustLoad(t); cfg.GroqAPIKey != "gsk_current" || cfg.GrokAPIKey != "" || cfg.GroqModel != "openai/gpt-oss-20b" {
		t.Fatalf("Groq settings not applied or gsk_ leaked to GrokAPIKey: groq=%q grok=%q model=%q", cfg.GroqAPIKey, cfg.GrokAPIKey, cfg.GroqModel)
	}
	t.Setenv("GROQ_API_KEY", "")
	t.Setenv("GROK_API_KEY", "xai-real")
	if cfg := mustLoad(t); cfg.GroqAPIKey != "" || cfg.GrokAPIKey != "xai-real" {
		t.Fatalf("xAI credential mismatch: groq=%q grok=%q", cfg.GroqAPIKey, cfg.GrokAPIKey)
	}
}

func TestLoadUsesExecutableEnvAsEditorPath(t *testing.T) {
	clearConfigEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("# config for editor\nGROK_MODEL=test-model\n"), 0600); err != nil {
		t.Fatal(err)
	}
	baseDir, err := BaseDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(baseDir, ".env")
	if got := mustLoad(t).EnvPath; got != want {
		t.Fatalf("editor path = %q; want %q", got, want)
	}
}

func mustLoad(t *testing.T) *Config {
	t.Helper()
	// той самий механізм, що й у main.go
	baseDir, err := BaseDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range configEnvKeys {
		t.Setenv(key, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearConfigEnv(t)
	cfg := mustLoad(t)
	if cfg.LogLevel != "info" {
		t.Fatalf("default LogLevel = %q; want info", cfg.LogLevel)
	}
	if cfg.DBPath != filepath.Join(cfg.BaseDir, "movies.db") ||
		cfg.HTMLPath != filepath.Join(cfg.BaseDir, "local_index.html") ||
		cfg.PostersDir != filepath.Join(cfg.BaseDir, "posters") {
		t.Fatalf("unexpected path defaults: %+v", cfg)
	}
	if cfg.SheetWorksheetName != "base" || cfg.GrokModel != "grok-3-mini" || cfg.GitHubPagesBranch != "gh-pages" {
		t.Fatalf("unexpected service defaults: %+v", cfg)
	}
	wantModels := []string{"gemini-2.5-flash", "gemini-flash-lite-latest"}
	if !reflect.DeepEqual(cfg.GeminiModels, wantModels) {
		t.Fatalf("GeminiModels = %v; want %v", cfg.GeminiModels, wantModels)
	}
}

func TestLoadEnvironmentOverrides(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("APP_VERSION", "9.9")
	t.Setenv("EXCLUDE_FOLDERS", " cache, trailers ,, samples ")
	t.Setenv("GEMINI_MODELS", " model-a, model-b ")
	t.Setenv("GEMINI_API_KEY", "test-gemini")
	t.Setenv("GROK_API_KEY", "test-grok")
	t.Setenv("GITHUB_PAGES_BRANCH", "pages")
	t.Setenv("LOG_LEVEL", "debug")
	cfg := mustLoad(t)
	if cfg.LogLevel != "debug" {
		t.Fatalf("LogLevel override = %q; want debug", cfg.LogLevel)
	}
	if cfg.GeminiAPIKey != "test-gemini" || cfg.GrokAPIKey != "test-grok" || cfg.GitHubPagesBranch != "pages" {
		t.Fatalf("environment overrides not applied: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.ExcludeFolders, []string{"cache", "trailers", "samples"}) {
		t.Fatalf("ExcludeFolders = %v", cfg.ExcludeFolders)
	}
	if !reflect.DeepEqual(cfg.GeminiModels, []string{"model-a", "model-b"}) {
		t.Fatalf("GeminiModels = %v", cfg.GeminiModels)
	}
}

// TestBaseDirRegularBuildAlwaysUsesExecutableDir перевіряє механізм main.go:
// у звичайній збірці (без build tag "dev", як у `go test`) базою є каталог
// EXE незалежно від CWD — зокрема для production-збірки в build/bin.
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
		if got := baseDirForExe(exe); got != filepath.Dir(exe) {
			t.Fatalf("base dir for %q = %q; want executable directory %q", exe, got, filepath.Dir(exe))
		}
	}
}

func TestLoadRejectsInternalPathsOutsideInstallation(t *testing.T) {
	clearConfigEnv(t)
	for _, key := range []string{"DB_PATH", "HTML_PATH", "POSTERS_DIR"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, filepath.Join("..", "elsewhere"))
			if _, err := Load(t.TempDir()); err == nil {
				t.Fatalf("%s escaped the installation directory", key)
			}
		})
	}
}
