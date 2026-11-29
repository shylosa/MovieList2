//go:build dev

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBaseDirDevBuildUsesProjectCWD покриває справжній dev-режим `wails dev`:
// бінарник скомпільовано з build tag "dev" і запущено з CWD = корінь проєкту,
// тому базовою директорією є CWD, а не каталог бінарника в build/bin.
// Запускається як `go test -tags dev ./internal/config`, так і з
// встановленим MOVIELIST_DEV_BASE_DIR_CHILD=1 із батьківського тесту.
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
	if os.Getenv("MOVIELIST_DEV_BASE_DIR_CHILD") != "1" {
		return
	}
	// Батьківський тест розклав .env у корені проєкту: dev-збірка має його
	// прочитати саме звідти, а не з каталогу бінарника чи стороннього CWD.
	// clearConfigEnv тут не викликаємо: godotenv не перевизначає навіть порожні
	// змінні середовища, тому LOG_LEVEL=debug має прийти саме з .env проєкту.
	cfg, err := Load(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		cfg.BaseDir:    cwd,
		cfg.EnvPath:    filepath.Join(cwd, ".env"),
		cfg.DBPath:     filepath.Join(cwd, "movies.db"),
		cfg.PostersDir: filepath.Join(cwd, "posters"),
		cfg.HTMLPath:   filepath.Join(cwd, "local_index.html"),
	} {
		if path != want {
			t.Fatalf("path = %q, want %q", path, want)
		}
	}
	if cfg.LogLevel != "debug" {
		t.Fatalf("dev .env was not loaded from the project root: LogLevel = %q", cfg.LogLevel)
	}
}
