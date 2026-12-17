//go:build dev

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBaseDirDevBuildUsesProjectCWD covers the `wails dev` build mode:
// the binary is compiled with build tag "dev" and launched with CWD = project root,
// so BaseDir() resolves to CWD and both .env and settings.json live there.
func TestBaseDirDevBuildUsesProjectCWD(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cwd) {
		t.Fatalf("CWD is not absolute: %q", cwd)
	}
	exeDir, err := ExecutableDir()
	if err != nil {
		t.Fatal(err)
	}
	baseDir, err := BaseDir()
	if err != nil {
		t.Fatal(err)
	}
	if baseDir != cwd {
		t.Fatalf("dev BaseDir() = %q; want project CWD %q (exe dir %q)", baseDir, cwd, exeDir)
	}
	if got := baseDirForExe(filepath.Join(cwd, "build", "bin", "movielist-app.exe")); got != cwd {
		t.Fatalf("dev base dir for build/bin exe = %q; want project CWD %q", got, cwd)
	}
	if EnvFilePath(baseDir) != filepath.Join(cwd, ".env") || SettingsFilePath(baseDir) != filepath.Join(cwd, "settings.json") {
		t.Fatalf("dev path parity mismatch: env=%q settings=%q", EnvFilePath(baseDir), SettingsFilePath(baseDir))
	}
	if os.Getenv("MOVIELIST_DEV_BASE_DIR_CHILD") != "1" {
		return
	}
	// The parent test placed .env (secrets) and settings.json (non-sensitive) in
	// the project root: dev mode must load both from there, never from build/bin.
	cfg, err := Load(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		cfg.BaseDir:      cwd,
		cfg.EnvPath:      filepath.Join(cwd, ".env"),
		cfg.SettingsPath: filepath.Join(cwd, "settings.json"),
		cfg.DBPath:       filepath.Join(cwd, "movies.db"),
		cfg.PostersDir:   filepath.Join(cwd, "posters"),
		cfg.HTMLPath:     filepath.Join(cwd, "local_index.html"),
	} {
		if path != want {
			t.Fatalf("path = %q, want %q", path, want)
		}
	}
	if cfg.TMDBAPIKey != "dev-secret-key" {
		t.Fatalf("dev .env secret was not loaded from the project root: TMDBAPIKey = %q", cfg.TMDBAPIKey)
	}
	if cfg.LogLevel != "debug" {
		t.Fatalf("dev settings.json was not loaded from the project root: LogLevel = %q", cfg.LogLevel)
	}
}
