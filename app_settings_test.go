package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
)

func TestStartupIgnoresLegacySQLiteSettingsKeys(t *testing.T) {
	dir := t.TempDir()
	mediaA := filepath.Join(dir, "MediaA")
	if err := os.MkdirAll(mediaA, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed legacy settings rows plus scan state in SQLite without settings.json.
	dbPath := filepath.Join(dir, "movies.db")
	db, err := storage.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	seedJSON := func(key string, val any) {
		t.Helper()
		b, err := json.Marshal(val)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetState(ctx, key, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetState(ctx, "media_folder_path", mediaA); err != nil {
		t.Fatal(err)
	}
	seedJSON("excluded_folders", []string{"SQLiteLegacy"})
	seedJSON("selected_gemini_models", []string{"gemini-2.0-flash"})
	seedJSON("selected_groq_models", []string{"legacy-groq"})
	seedJSON("selected_mistral_models", []string{"legacy-mistral"})
	if err := db.SetState(ctx, "last_scan_at", "2026-12-17 12:00"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.cfg = cfg
	app.startup(ctx)
	defer app.shutdown(ctx)

	if _, err := os.Stat(config.SettingsFilePath(dir)); err != nil {
		t.Fatalf("settings.json not created on cold start: %v", err)
	}
	if notice := app.GetStartupNotice(); notice.Message != "" {
		t.Fatalf("unexpected startup notice on clean start: %+v", notice)
	}

	// Legacy SQLite settings must NOT be migrated or read.
	folders := app.GetScanFolders()
	if folders.Root != "" || len(folders.Folders) != 0 || len(folders.Excluded) != 0 {
		t.Fatalf("legacy SQLite folder settings leaked on startup: %+v", folders)
	}
	models := app.GetModelSelections()
	if !reflect.DeepEqual(models["gemini"].Current, config.DefaultGeminiModels()) ||
		!reflect.DeepEqual(models["groq"].Current, config.DefaultGroqModels()) ||
		!reflect.DeepEqual(models["mistral"].Current, config.DefaultMistralModels()) {
		t.Fatalf("legacy SQLite AI model settings leaked on startup: %+v", models)
	}

	// Scan state in SQLite remains intact.
	if stats := app.GetStats(); stats["last"] != "2026-12-17 12:00" {
		t.Fatalf("scan state last_scan_at lost: %+v", stats)
	}
}

func TestStartupCorruptedSettingsJSONRecoversAndExposesNotice(t *testing.T) {
	dir := t.TempDir()
	corrupted := `{"log_level": "debug", invalid`
	if err := os.WriteFile(config.SettingsFilePath(dir), []byte(corrupted), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatalf("config.Load failed on corrupted settings.json: %v", err)
	}
	app := NewApp()
	app.cfg = cfg
	ctx := context.Background()
	app.startup(ctx)
	defer app.shutdown(ctx)

	// Backup file must contain the original corrupted content.
	bakPath := config.SettingsBackupPath(dir)
	bakData, err := os.ReadFile(bakPath)
	if err != nil {
		t.Fatalf("expected backup file %q: %v", bakPath, err)
	}
	if string(bakData) != corrupted {
		t.Fatalf("backup content = %q; want %q", string(bakData), corrupted)
	}

	// Fresh settings.json must have valid clean defaults.
	fresh, existed, err := config.ReadSettingsFile(config.SettingsFilePath(dir))
	if err != nil || !existed {
		t.Fatalf("fresh settings.json unreadable: existed=%v err=%v", existed, err)
	}
	if slices.Contains(fresh.AIModels.Gemini, "gemini-2.0-flash") ||
		len(fresh.AIModels.Groq) < 2 ||
		len(fresh.AIModels.Mistral) < 2 {
		t.Fatalf("fresh defaults invalid after recovery: %+v", fresh.AIModels)
	}

	// Calm recovery notice must be exposed to the frontend.
	notice := app.GetStartupNotice()
	if notice.Code != startupNoticeCodeSettingsRecovered {
		t.Fatalf("startup notice code = %q; want %q", notice.Code, startupNoticeCodeSettingsRecovered)
	}
	if !strings.Contains(notice.Message, "settings.json.bak") {
		t.Fatalf("startup notice message = %q; want mention of settings.json.bak", notice.Message)
	}
	if notice.BackupPath != bakPath {
		t.Fatalf("startup notice backup_path = %q; want %q", notice.BackupPath, bakPath)
	}
}

func TestStartupColdStartWritesCleanDefaultsWithoutObsoleteModels(t *testing.T) {
	dir := t.TempDir()
	// Place secrets, Google Sheets config, and legacy non-sensitive keys in .env.
	envContent := strings.Join([]string{
		"TMDB_API_KEY=cold-secret",
		"GOOGLE_SHEET_URL=https://docs.google.com/spreadsheets/d/cold-sheet/edit",
		"GOOGLE_SHEET_WORKSHEET_NAME=movies-tab",
		"GEMINI_MODELS=gemini-2.0-flash,gemini-1.5-flash",
		"GROQ_MODEL=only-one",
		"MISTRAL_MODEL=only-one",
		"LOG_LEVEL=debug",
	}, "\n") + "\n"
	if err := os.WriteFile(config.EnvFilePath(dir), []byte(envContent), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TMDB_API_KEY", "GOOGLE_SHEET_URL", "GOOGLE_SHEET_WORKSHEET_NAME"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GEMINI_MODELS", "gemini-2.0-flash")
	t.Setenv("GROQ_MODEL", "only-one")
	t.Setenv("MISTRAL_MODEL", "only-one")
	t.Setenv("LOG_LEVEL", "debug")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.cfg = cfg
	ctx := context.Background()
	app.startup(ctx)
	defer app.shutdown(ctx)

	if cfg.GoogleSheetURL != "https://docs.google.com/spreadsheets/d/cold-sheet/edit" ||
		cfg.SheetWorksheetName != "movies-tab" {
		t.Fatalf("Google Sheets config not loaded from .env: url=%q sheet=%q", cfg.GoogleSheetURL, cfg.SheetWorksheetName)
	}
	settings, existed, err := config.ReadSettingsFile(config.SettingsFilePath(dir))
	if err != nil || !existed {
		t.Fatalf("cold start did not write settings.json: existed=%v err=%v", existed, err)
	}
	if settings.LogLevel != "info" {
		t.Fatalf("cold-start log_level = %q; want info", settings.LogLevel)
	}
	if slices.Contains(settings.AIModels.Gemini, "gemini-2.0-flash") {
		t.Fatalf("gemini-2.0-flash leaked into cold-start settings.json: %v", settings.AIModels.Gemini)
	}
	if len(settings.AIModels.Groq) < 2 {
		t.Fatalf("cold-start groq models = %v; want >= 2", settings.AIModels.Groq)
	}
	if len(settings.AIModels.Mistral) < 2 {
		t.Fatalf("cold-start mistral models = %v; want >= 2", settings.AIModels.Mistral)
	}
}

func TestDeletingAndRecreatingSQLitePreservesSettingsJSON(t *testing.T) {
	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "Library")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Keep Google Sheets in .env and non-sensitive settings in settings.json.
	if err := os.WriteFile(config.EnvFilePath(dir), []byte("GOOGLE_SHEET_URL=https://docs.google.com/spreadsheets/d/keep-me/edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_SHEET_URL", "")
	if err := os.Unsetenv("GOOGLE_SHEET_URL"); err != nil {
		t.Fatal(err)
	}

	initial := config.DefaultSettings()
	initial.LogLevel = "debug"
	if err := config.WriteSettingsFile(config.SettingsFilePath(dir), initial); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.cfg = cfg
	app.startup(ctx)

	if err := app.SetScanFolders([]string{mediaDir}); err != nil {
		t.Fatal(err)
	}
	if err := app.SetExcludedFolders([]string{"Samples"}); err != nil {
		t.Fatal(err)
	}
	app.modelsMutex.Lock()
	app.discoveredAIModels = []string{"gemini-2.5-pro", "gemini-2.5-flash"}
	app.discoveredGroqModels = []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"}
	app.discoveredMistralModels = []string{"mistral-large-latest", "mistral-small-latest"}
	app.modelsMutex.Unlock()
	if err := app.SetProviderModels("gemini", []string{"gemini-2.5-pro", "gemini-2.5-flash"}); err != nil {
		t.Fatal(err)
	}
	if err := app.SetProviderModels("groq", []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b"}); err != nil {
		t.Fatal(err)
	}
	if err := app.SetProviderModels("mistral", []string{"mistral-small-latest", "mistral-large-latest"}); err != nil {
		t.Fatal(err)
	}
	if err := app.db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: "film.mkv", TmdbID: 123, TitleEN: "Film"}}); err != nil {
		t.Fatal(err)
	}
	if err := app.db.SetState(ctx, "last_scan_at", "2026-12-17 15:00"); err != nil {
		t.Fatal(err)
	}
	app.shutdown(ctx)

	// Delete SQLite database and sidecar files completely.
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(filepath.Join(dir, "movies.db"+suffix))
	}

	// Start fresh against recreated empty SQLite database.
	cfg2, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app2 := NewApp()
	app2.cfg = cfg2
	app2.startup(ctx)
	defer app2.shutdown(ctx)

	// Catalog & scan state were reset with SQLite.
	movies, err := app2.GetMovies()
	if err != nil || len(movies) != 0 {
		t.Fatalf("expected empty catalog after DB reset, got len=%d err=%v", len(movies), err)
	}
	if stats := app2.GetStats(); stats["last"] != "Ніколи" {
		t.Fatalf("expected reset last_scan_at, got %+v", stats)
	}

	// All settings survived intact from settings.json (and Sheets from .env).
	if cfg2.LogLevel != "debug" || cfg2.GoogleSheetURL != "https://docs.google.com/spreadsheets/d/keep-me/edit" {
		t.Fatalf("app settings lost after DB reset: log=%q sheet=%q", cfg2.LogLevel, cfg2.GoogleSheetURL)
	}
	folders := app2.GetScanFolders()
	if !reflect.DeepEqual(folders.Folders, []string{mediaDir}) || !reflect.DeepEqual(folders.Excluded, []string{"Samples"}) {
		t.Fatalf("folder settings lost after DB reset: %+v", folders)
	}
	models := app2.GetModelSelections()
	if !reflect.DeepEqual(models["gemini"].Current, []string{"gemini-2.5-pro", "gemini-2.5-flash"}) ||
		!reflect.DeepEqual(models["groq"].Current, []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b"}) ||
		!reflect.DeepEqual(models["mistral"].Current, []string{"mistral-small-latest", "mistral-large-latest"}) {
		t.Fatalf("AI model selections lost after DB reset: %+v", models)
	}
}
