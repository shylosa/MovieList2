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
	if cfg := mustLoad(t); cfg.GroqAPIKey != "gsk_legacy" || cfg.GroqModel != "openai/gpt-oss-120b" {
		t.Fatal("Groq legacy key compatibility failed")
	}
	t.Setenv("GROQ_API_KEY", "gsk_current")
	t.Setenv("GROQ_MODEL", "openai/gpt-oss-20b")
	if cfg := mustLoad(t); cfg.GroqAPIKey != "gsk_current" || cfg.GroqModel != "openai/gpt-oss-20b" {
		t.Fatal("Groq settings not applied")
	}
	t.Setenv("GROQ_API_KEY", "")
	t.Setenv("GROK_API_KEY", "xai-real")
	if cfg := mustLoad(t); cfg.GroqAPIKey != "" {
		t.Fatal("xAI credential must not be used for Groq")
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
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(exe), ".env")
	if got := mustLoad(t).EnvPath; got != want {
		t.Fatalf("editor path = %q; want %q", got, want)
	}
}

func mustLoad(t *testing.T) *Config {
	t.Helper()
	baseDir, err := ExecutableDir()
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
	if cfg.SheetWorksheetName != "base" || cfg.GrokModel != "grok-3-mini" || cfg.GitHubPagesBranch != "main" {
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

func TestBaseDirDevBuildUsesProjectCWD(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	exe := filepath.Join(project, "build", "bin", "movielist-app-dev.exe")
	if got := baseDirForExe(exe); got != project {
		t.Fatalf("dev base dir = %q; want project CWD %q", got, project)
	}
}

func TestBaseDirInstalledExecutableIgnoresCWD(t *testing.T) {
	install := t.TempDir()
	foreign := t.TempDir()
	t.Chdir(foreign)
	for _, exe := range []string{
		filepath.Join(install, "movielist-app.exe"),
		filepath.Join(install, "build", "movielist-app.exe"),
		filepath.Join(install, "bin", "movielist-app.exe"),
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
