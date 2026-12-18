package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/scanner"
	"movielist-app/internal/sheets"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
	"movielist-app/internal/version"
	"movielist-app/internal/web"
)

// --- app_settings_test.go ---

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
	if settings.LogLevel != config.DefaultLogLevel() {
		t.Fatalf("cold-start log_level = %q; want %q", settings.LogLevel, config.DefaultLogLevel())
	}
	if settings.GithubName != "" || settings.GithubURL != "" || settings.GithubPageURL != "" {
		t.Fatalf("cold-start github_* must be empty: name=%q url=%q page=%q", settings.GithubName, settings.GithubURL, settings.GithubPageURL)
	}
	diskRaw, err := os.ReadFile(config.SettingsFilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskRaw), `"media_folder_path"`) || strings.Contains(string(diskRaw), `"media_sources"`) {
		t.Fatalf("cold-start settings.json contains deprecated folder fields:\n%s", string(diskRaw))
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

func TestGetSettingsRawReadsDiskOrActiveFallback(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.cfg = cfg
	ctx := context.Background()
	app.startup(ctx)
	defer app.shutdown(ctx)

	doc, err := app.GetSettingsRaw()
	if err != nil {
		t.Fatalf("GetSettingsRaw failed: %v", err)
	}
	if doc.Path != config.SettingsFilePath(dir) {
		t.Fatalf("doc.Path = %q; want %q", doc.Path, config.SettingsFilePath(dir))
	}
	if doc.Revision == "" || !strings.HasPrefix(strings.TrimSpace(doc.Content), "{") {
		t.Fatalf("unexpected SettingsDocument: %+v", doc)
	}

	// Remove file from disk and verify fallback returns formatted active settings.
	if err := os.Remove(doc.Path); err != nil {
		t.Fatal(err)
	}
	fallbackDoc, err := app.GetSettingsRaw()
	if err != nil {
		t.Fatalf("GetSettingsRaw fallback failed: %v", err)
	}
	if !strings.Contains(fallbackDoc.Content, `"log_level"`) || !strings.Contains(fallbackDoc.Content, `"ai_models"`) {
		t.Fatalf("fallback content missing expected keys: %s", fallbackDoc.Content)
	}
}

func TestSaveSettingsRawRejectsInvalidJSONWithoutModifyingDisk(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.cfg = cfg
	ctx := context.Background()
	app.startup(ctx)
	defer app.shutdown(ctx)

	doc, err := app.GetSettingsRaw()
	if err != nil {
		t.Fatal(err)
	}
	beforeBytes, err := os.ReadFile(doc.Path)
	if err != nil {
		t.Fatal(err)
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: "   "},
		{name: "malformed syntax", raw: `{"log_level": "info",`},
		{name: "null root", raw: `null`},
		{name: "array root", raw: `["info"]`},
		{name: "primitive root", raw: `"info"`},
		{name: "trailing data", raw: `{"log_level":"info"} {"extra":1}`},
		{name: "wrong type scan_folders", raw: `{"scan_folders": "C:/Movies"}`},
		{name: "wrong type ai_models null", raw: `{"ai_models": null}`},
		{name: "unsupported log_level", raw: `{"log_level": "verbose"}`},
		{name: "escaping db_path", raw: `{"db_path": "../escape.db"}`},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := app.SaveSettingsRaw(tc.raw, doc.Revision)
			if err == nil {
				t.Fatalf("expected error for %s, got result %+v", tc.name, res)
			}
			if res.Saved {
				t.Fatalf("expected Saved=false for %s", tc.name)
			}
			afterBytes, readErr := os.ReadFile(doc.Path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !bytes.Equal(beforeBytes, afterBytes) {
				t.Fatalf("settings.json on disk was modified on invalid input %s", tc.name)
			}
		})
	}
}

func TestSaveSettingsRawHotAppliesSafeFieldsWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	origLogger := slog.Default()
	utils.InitLogger(filepath.Join(dir, "logs"), utils.BuildMetadata{Mode: "test"})
	defer func() {
		utils.CloseLogger()
		slog.SetDefault(origLogger)
	}()
	mediaDir := filepath.Join(dir, "Films")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.cfg = cfg
	ctx := context.Background()
	app.startup(ctx)
	defer app.shutdown(ctx)
	defer utils.SetLogLevel("info")

	doc, err := app.GetSettingsRaw()
	if err != nil {
		t.Fatal(err)
	}

	raw := `{
		"log_level": "debug",
		"db_path": "movies.db",
		"html_path": "custom_index.html",
		"posters_dir": "posters",
		"scan_folders": [` + jsonString(t, mediaDir) + `],
		"excluded_folders": ["Trailers"],
		"ai_models": {
			"gemini": ["gemini-2.5-pro"],
			"groq": ["openai/gpt-oss-20b", "openai/gpt-oss-120b"],
			"mistral": ["mistral-small-latest", "mistral-large-latest"]
		},
		"github_name": "alice",
		"github_url": "https://github.com/alice/movies",
		"github_page_url": "https://alice.github.io/movies",
		"github_pages_branch": "pages"
	}`

	res, err := app.SaveSettingsRaw(raw, doc.Revision)
	if err != nil {
		t.Fatalf("SaveSettingsRaw failed: %v", err)
	}
	if !res.Saved || res.RestartRequired || len(res.RestartFields) != 0 {
		t.Fatalf("unexpected SaveSettingsResult: %+v", res)
	}

	// Verify file on disk is UTF-8 without BOM and LF-only.
	diskBytes, err := os.ReadFile(doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(diskBytes, []byte{0xef, 0xbb, 0xbf}) || bytes.Contains(diskBytes, []byte("\r")) {
		t.Fatalf("saved settings.json has BOM or CR: %q", string(diskBytes))
	}

	// Verify hot-applied runtime config and logger level.
	snap := app.configSnapshot()
	if snap.LogLevel != "debug" || !slog.Default().Enabled(ctx, slog.LevelDebug) {
		t.Fatalf("log_level not hot-applied: cfg=%q", snap.LogLevel)
	}
	if snap.GithubName != "alice" || snap.GithubURL != "https://github.com/alice/movies" ||
		snap.GithubPageURL != "https://alice.github.io/movies" || snap.GitHubPagesBranch != "pages" {
		t.Fatalf("github_* fields not hot-applied: %+v", snap)
	}
	if filepath.Base(snap.HTMLPath) != "custom_index.html" {
		t.Fatalf("html_path not hot-applied: %q", snap.HTMLPath)
	}
	folders := app.GetScanFolders()
	if !reflect.DeepEqual(folders.Folders, []string{mediaDir}) || !reflect.DeepEqual(folders.Excluded, []string{"Trailers"}) {
		t.Fatalf("folders not hot-applied: %+v", folders)
	}
	models := app.GetModelSelections()
	if !reflect.DeepEqual(models["gemini"].Current, []string{"gemini-2.5-pro"}) ||
		!reflect.DeepEqual(models["groq"].Current, []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b"}) ||
		!reflect.DeepEqual(models["mistral"].Current, []string{"mistral-small-latest", "mistral-large-latest"}) {
		t.Fatalf("ai_models not hot-applied: %+v", models)
	}
}

func TestSaveSettingsRawStoragePathChangeRequiresRestartWithoutBreakingActiveDB(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.cfg = cfg
	ctx := context.Background()
	app.startup(ctx)
	defer app.shutdown(ctx)

	activeDBPath := app.configSnapshot().DBPath
	activePostersDir := app.configSnapshot().PostersDir

	if err := app.db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: "active.mkv", TmdbID: 77, TitleEN: "Active"}}); err != nil {
		t.Fatal(err)
	}

	doc, err := app.GetSettingsRaw()
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(doc.Content, `"movies.db"`, `"movies_v2.db"`, 1)
	updated = strings.Replace(updated, `"posters"`, `"posters_v2"`, 1)

	res, err := app.SaveSettingsRaw(updated, doc.Revision)
	if err != nil {
		t.Fatalf("SaveSettingsRaw failed: %v", err)
	}
	if !res.Saved || !res.RestartRequired {
		t.Fatalf("expected Saved=true and RestartRequired=true, got %+v", res)
	}
	if !slices.Contains(res.RestartFields, "db_path") || !slices.Contains(res.RestartFields, "posters_dir") {
		t.Fatalf("expected restartFields to include db_path and posters_dir, got %v", res.RestartFields)
	}

	// Disk file has the new paths for next startup.
	saved, existed, err := config.ReadSettingsFile(doc.Path)
	if err != nil || !existed {
		t.Fatalf("ReadSettingsFile failed: existed=%v err=%v", existed, err)
	}
	if saved.DBPath != "movies_v2.db" || saved.PostersDir != "posters_v2" {
		t.Fatalf("saved paths = (%q, %q); want (movies_v2.db, posters_v2)", saved.DBPath, saved.PostersDir)
	}

	// Active runtime paths and SQLite connection must remain intact until restart.
	snap := app.configSnapshot()
	if snap.DBPath != activeDBPath || snap.PostersDir != activePostersDir {
		t.Fatalf("active runtime paths mutated: got (%q, %q), want (%q, %q)", snap.DBPath, snap.PostersDir, activeDBPath, activePostersDir)
	}
	movies, err := app.GetMovies()
	if err != nil || len(movies) != 1 || movies[0].Filename != "active.mkv" {
		t.Fatalf("active DB connection broken after storage path edit: movies=%+v err=%v", movies, err)
	}
}

func jsonString(t *testing.T, v string) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSettingsExampleJSONIsValidAndSanitized(t *testing.T) {
	raw, err := os.ReadFile("settings.example.json")
	if err != nil {
		t.Fatalf("read settings.example.json: %v", err)
	}
	if bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) || bytes.Contains(raw, []byte("\r")) {
		t.Fatal("settings.example.json must be UTF-8 without BOM and LF-only")
	}
	text := string(raw)
	if strings.Contains(text, `"media_folder_path"`) || strings.Contains(text, `"media_sources"`) {
		t.Fatalf("settings.example.json must not contain deprecated folder keys:\n%s", text)
	}
	if strings.Contains(text, "TestMovies") || strings.Contains(text, "shylosa") {
		t.Fatalf("settings.example.json must not contain personal paths or GitHub values:\n%s", text)
	}
	parsed, err := config.ParseAndValidateSettingsJSON(text, "")
	if err != nil {
		t.Fatalf("ParseAndValidateSettingsJSON(settings.example.json) failed: %v", err)
	}
	if parsed.LogLevel != "info" {
		t.Fatalf("settings.example.json log_level = %q; want info", parsed.LogLevel)
	}
	if len(parsed.ScanFolders) != 0 || len(parsed.ExcludedFolders) != 0 {
		t.Fatalf("expected empty folders in settings.example.json, got scan=%v excl=%v", parsed.ScanFolders, parsed.ExcludedFolders)
	}
	if parsed.GithubName != "" || parsed.GithubURL != "" || parsed.GithubPageURL != "" {
		t.Fatalf("expected empty github_* in settings.example.json, got %+v", parsed)
	}
	if !reflect.DeepEqual(parsed.AIModels.Gemini, config.DefaultGeminiModels()) {
		t.Fatalf("settings.example.json gemini models = %v; want %v", parsed.AIModels.Gemini, config.DefaultGeminiModels())
	}
}

func TestSaveSettingsRawAutoLogLevelRespectsBuildMode(t *testing.T) {
	origMode := version.BuildMode
	origLogger := slog.Default()
	t.Cleanup(func() {
		version.BuildMode = origMode
		utils.CloseLogger()
		slog.SetDefault(origLogger)
		utils.SetLogLevel("info")
	})

	for _, tc := range []struct {
		mode      string
		wantLevel string
		wantDebug bool
	}{
		{"dev", "debug", true},
		{"release", "info", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			version.BuildMode = tc.mode
			dir := t.TempDir()
			utils.InitLogger(filepath.Join(dir, "logs"), utils.BuildMetadata{Mode: tc.mode})
			defer utils.CloseLogger()
			cfg, err := config.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			app := NewApp()
			app.cfg = cfg
			ctx := context.Background()
			app.startup(ctx)
			defer app.shutdown(ctx)

			doc, err := app.GetSettingsRaw()
			if err != nil {
				t.Fatal(err)
			}
			res, err := app.SaveSettingsRaw(`{"log_level": "auto", "scan_folders": [], "excluded_folders": []}`, doc.Revision)
			if err != nil {
				t.Fatalf("SaveSettingsRaw(auto) failed: %v", err)
			}
			if !res.Saved || !strings.Contains(res.Content, `"log_level": "auto"`) {
				t.Fatalf("expected saved content to preserve auto, got %+v", res)
			}
			if got := app.configSnapshot().LogLevel; got != tc.wantLevel {
				t.Fatalf("runtime LogLevel = %q; want %q", got, tc.wantLevel)
			}
			if got := slog.Default().Enabled(ctx, slog.LevelDebug); got != tc.wantDebug {
				t.Fatalf("slog debug enabled = %v; want %v", got, tc.wantDebug)
			}
		})
	}
}

// --- app_env_test.go ---

func TestEnvEditorAtomicSaveValidationAndConflict(t *testing.T) {
	a := NewApp()
	a.ctx = context.Background()
	a.cfg = &config.Config{EnvPath: filepath.Join(t.TempDir(), ".env"), MistralAPIKey: "active-key"}
	t.Setenv("MISTRAL_API_KEY", "active-key")
	doc, err := a.GetEnvConfig()
	if err != nil || doc.Content != "" {
		t.Fatalf("missing file: %v", err)
	}
	content := "# Keep comment\r\nMISTRAL_MODEL=new-model\r\nAPI_KEY=private-value\r\n"
	revision, err := a.SaveEnvConfig(content, doc.Revision)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(a.cfg.EnvPath)
	if string(data) != strings.ReplaceAll(content, "\r\n", "\n") {
		t.Fatal("text or comments changed")
	}
	if a.cfg.MistralAPIKey != "active-key" || os.Getenv("MISTRAL_API_KEY") != "active-key" {
		t.Fatal("save changed live configuration")
	}
	if _, err := a.SaveEnvConfig("API_KEY=\"private-invalid", revision); err == nil || strings.Contains(err.Error(), "private-invalid") {
		t.Fatal("invalid syntax accepted or secret exposed")
	}
	unchanged, _ := os.ReadFile(a.cfg.EnvPath)
	if string(unchanged) != string(data) {
		t.Fatal("invalid input replaced file")
	}
	// A second save must replace the existing file atomically on Windows too.
	revision, err = a.SaveEnvConfig("# replacement\nMISTRAL_MODEL=third\n", revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.cfg.EnvPath, []byte("EXTERNAL=yes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveEnvConfig("EXTERNAL=no\n", revision); err == nil {
		t.Fatal("external change overwritten")
	}
	data, _ = os.ReadFile(a.cfg.EnvPath)
	if string(data) != "EXTERNAL=yes\n" {
		t.Fatal("external file lost")
	}
	entries, _ := os.ReadDir(filepath.Dir(a.cfg.EnvPath))
	if len(entries) != 1 {
		t.Fatal("temporary file left behind")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.ctx = ctx
	if _, err := a.SaveEnvConfig("EXTERNAL=no\n", revision); err == nil {
		t.Fatal("cancelled save accepted")
	}
}

func TestEnvEditorNormalizesStandaloneCR(t *testing.T) {
	a := NewApp()
	a.ctx = context.Background()
	a.cfg = &config.Config{EnvPath: filepath.Join(t.TempDir(), ".env")}
	doc, err := a.GetEnvConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveEnvConfig("FIRST=one\rSECOND=two\r\nTHIRD=three\r", doc.Revision); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(a.cfg.EnvPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "FIRST=one\nSECOND=two\nTHIRD=three\n"
	if string(data) != want {
		t.Fatalf("saved .env = %q; want %q", string(data), want)
	}
}

// --- app_folders_test.go ---

func TestExcludedFoldersPersistAndAffectScan(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath = dir
	for _, name := range []string{"Keep", "Skip"} {
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "film.mkv"), []byte("video"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.SetExcludedFolders([]string{" Skip ", "skip", ""}); err != nil {
		t.Fatal(err)
	}
	state := a.GetScanFolders()
	state.Excluded[0] = "Keep"
	if a.cfg.ExcludeFolders[0] != "Skip" {
		t.Fatal("getter leaked mutable config")
	}
	a.cfg = &config.Config{BaseDir: dir, SettingsPath: config.SettingsFilePath(dir), MediaFolderPath: dir}
	if err := a.reloadSettings(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.cfg.ExcludeFolders, []string{"Skip"}) {
		t.Fatalf("restored: %v", a.cfg.ExcludeFolders)
	}
	files, err := scanner.NewScanner(a.cfg).GetDiskFiles(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != filepath.Join(dir, "Keep", "film.mkv") {
		t.Fatalf("files: %v", files)
	}
	if err := a.SetExcludedFolders(nil); err != nil {
		t.Fatal(err)
	}
	a.cfg.ExcludeFolders = []string{"stale-in-memory"}
	if err := a.reloadSettings(); err != nil {
		t.Fatal(err)
	}
	if len(a.cfg.ExcludeFolders) != 0 {
		t.Fatal("empty saved selection did not override defaults")
	}
}

func TestExcludedFoldersRejectInvalidAndActiveChanges(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	if err := a.SetExcludedFolders([]string{"Original"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../other", ".", "..", "parent/child", "bad\x00name"} {
		if err := a.SetExcludedFolders([]string{name}); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	a.isScanning = true
	if err := a.SetExcludedFolders([]string{"Changed"}); err == nil {
		t.Fatal("accepted change during scan")
	}
	a.isScanning = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.ctx = ctx
	if err := a.SetExcludedFolders([]string{"Changed"}); err == nil {
		t.Fatal("accepted cancelled change")
	}
	a.ctx = context.Background()
	if err := a.reloadSettings(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.GetScanFolders().Excluded, []string{"Original"}) {
		t.Fatal("failed request changed saved settings")
	}
}

func TestScanFoldersPersistRemoveAndProtectChanges(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	for _, root := range []string{first, second} {
		if err := os.Mkdir(root, 0755); err != nil {
			t.Fatal(err)
		}
	}
	a.cfg.MediaFolderPath = first
	if err := a.SetScanFolders([]string{first, second, second}); err != nil {
		t.Fatal(err)
	}
	if len(a.GetScanFolders().Folders) != 2 {
		t.Fatal("duplicate root")
	}
	key := a.getFileIdentifier(filepath.Join(second, "film.mkv"))
	if err := a.db.SaveMoviesBatch(a.ctx, []storage.Movie{{Filename: key}}); err != nil {
		t.Fatal(err)
	}
	movies, err := a.GetMovies()
	if err != nil || len(movies) != 1 || movies[0].FilePath != filepath.Join(second, "film.mkv") || movies[0].FileLabel != "film.mkv" {
		t.Fatalf("display mapping: %v %v", movies, err)
	}
	a.cfg.MediaFolders = nil
	if err := a.reloadSettings(); err != nil {
		t.Fatal(err)
	}
	if len(a.cfg.ScanRoots()) != 2 {
		t.Fatal("sources not restored")
	}
	a.isScanning = true
	if err := a.SetScanFolders(nil); err == nil {
		t.Fatal("changed sources during scan")
	}
	a.isScanning = false
	if err := a.SetScanFolders([]string{dir, second}); err == nil {
		t.Fatal("accepted overlapping sources")
	}
	if err := a.SetScanFolders([]string{first, filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("accepted missing source")
	}
	if err := a.SetScanFolders([]string{second}); err != nil {
		t.Fatal(err)
	}
	if a.getFileIdentifier(filepath.Join(second, "film.mkv")) != key {
		t.Fatal("removal changed existing key")
	}
	if err := a.SetScanFolders(nil); err != nil {
		t.Fatal(err)
	}
	a.cfg.MediaFolders = nil
	if err := a.reloadSettings(); err != nil {
		t.Fatal(err)
	}
	if len(a.cfg.ScanRoots()) != 0 {
		t.Fatal("empty source list reverted to default")
	}
	if _, err := scanner.NewScanner(a.cfg).GetDiskFiles(a.ctx); err == nil {
		t.Fatal("empty sources must stop before cleanup")
	}
}

// --- app_portable_paths_test.go ---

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
	installSettings.ScanFolders = media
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

// --- app_lifecycle_test.go ---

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

// --- app_lifecycle_github_test.go ---

func newTestAppDB(t *testing.T, movies []storage.Movie) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := storage.New(filepath.Join(dir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.InitSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(movies) > 0 {
		if err := db.SaveMoviesBatch(context.Background(), movies); err != nil {
			t.Fatal(err)
		}
	}
	a := NewApp()
	a.ctx = context.Background()
	a.db = db
	a.cfg = &config.Config{
		BaseDir:           dir,
		SettingsPath:      config.SettingsFilePath(dir),
		HTMLPath:          filepath.Join(dir, "local.html"),
		GithubURL:         "https://github.com/example/catalog",
		GitHubPagesBranch: "pages-test",
	}
	a.eventEmitter = func(context.Context, string, ...interface{}) {}
	return a, dir
}

func TestFinalizeScanAlwaysUsesLifecycleContext(t *testing.T) {
	a, dir := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TmdbID: 181886, TitleEN: "Enemy"}})
	var events []string
	a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) { events = append(events, name) }

	a.finalizeScan("cancelled", false)
	content, err := os.ReadFile(filepath.Join(dir, "local.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "Enemy") {
		t.Fatal("finalize generated an empty showcase instead of reading the lifecycle DB")
	}
	if got := a.db.GetState(context.Background(), "last_scan_at"); got != "" {
		t.Fatalf("failed finalize changed last_scan_at: value=%q", got)
	}
	finished := 0
	for _, event := range events {
		if event == "scan-finished" {
			finished++
		}
	}
	if finished != 1 {
		t.Fatalf("events = %v; want one scan-finished", events)
	}

	a.finalizeScan("success", true)
	if got := a.db.GetState(context.Background(), "last_scan_at"); got == "" {
		t.Fatal("successful finalize did not set last_scan_at")
	}
}

func TestRunScanPersistsNewMovieBeforePosterCleanup(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	mediaDir := filepath.Join(dir, "media")
	postersDir := filepath.Join(dir, "posters")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(mediaDir, "Dune.2021.mkv")
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.cfg.MediaFolderPath = mediaDir
	a.cfg.PostersDir = postersDir
	a.diskFileScanner = func(context.Context) ([]string, error) { return []string{path}, nil }
	client := tmdb.NewClient(a.cfg)
	defer client.Close()
	client.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"page":1,"results":[]}`
		contentType := "application/json"
		switch {
		case r.URL.Host == "image.tmdb.org":
			body, contentType = "poster", "image/jpeg"
		case strings.Contains(r.URL.Path, "/search/movie"):
			body = `{"page":1,"results":[{"id":438631,"title":"Дюна","original_title":"Dune","release_date":"2021-09-15","original_language":"en","popularity":100}]}`
		case strings.Contains(r.URL.Path, "/movie/438631"):
			body = `{"id":438631,"title":"Дюна","original_title":"Dune","release_date":"2021-09-15","overview":"Український опис","poster_path":"/dune.jpg","genres":[],"credits":{"cast":[]}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(bytes.NewBufferString(body)), Request: r}, nil
	}))
	a.tmdbClient = client
	a.RunScan()
	a.wg.Wait()
	movie, err := a.db.GetMovieByFilename(context.Background(), "Dune.2021.mkv")
	if err != nil || movie == nil || movie.TmdbID != 438631 {
		t.Fatalf("movie not persisted before cleanup: movie=%+v err=%v", movie, err)
	}
	if movie.LocalPosterPath == "" {
		t.Fatal("poster path was not persisted")
	}
	if _, err := os.Stat(a.cfg.ResolvePosterPath(movie.LocalPosterPath)); err != nil {
		t.Fatalf("poster removed by cleanup: %v", err)
	}
}

func TestRunScanDiskErrorDoesNotCleanPosters(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	postersDir := filepath.Join(dir, "posters")
	if err := os.MkdirAll(postersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	poster := filepath.Join(postersDir, "keep.jpg")
	if err := os.WriteFile(poster, []byte("poster"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.cfg.PostersDir = postersDir
	a.diskFileScanner = func(context.Context) ([]string, error) { return nil, errors.New("disk unavailable") }
	a.RunScan()
	a.wg.Wait()
	if _, err := os.Stat(poster); err != nil {
		t.Fatalf("disk error triggered poster cleanup: %v", err)
	}
}

func TestSyncToGitHubEmptyDBDoesNotRunGit(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	called := false
	a.gitRunner = func(context.Context, string, string, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	var payload map[string]interface{}
	a.eventEmitter = func(_ context.Context, name string, data ...interface{}) {
		if name == "github-sync-finished" && len(data) == 1 {
			payload, _ = data[0].(map[string]interface{})
		}
	}
	a.SyncToGitHub()
	a.wg.Wait()
	if called || payload == nil || payload["success"] != false {
		t.Fatalf("gitCalled=%v payload=%#v; want no git and failure event", called, payload)
	}
}

func TestSetScanFoldersAppliesAndPersistsSelection(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	mediaDir := t.TempDir()
	if err := a.SetScanFolders([]string{mediaDir}); err != nil {
		t.Fatal(err)
	}
	want := filepath.Clean(mediaDir)
	if a.cfg.MediaFolderPath != want {
		t.Fatalf("selected folder not applied: cfg=%q want=%q", a.cfg.MediaFolderPath, want)
	}
	if saved := a.db.GetState(context.Background(), "media_folder_path"); saved != "" {
		t.Fatalf("media_folder_path must not be written to SQLite: got %q", saved)
	}
	a.cfg.MediaFolderPath = "stale"
	if err := a.reloadSettings(); err != nil {
		t.Fatal(err)
	}
	if a.cfg.MediaFolderPath != want {
		t.Fatalf("persisted folder not restored from settings.json: got %q want %q", a.cfg.MediaFolderPath, want)
	}
}

func TestFixSelectedCompletionTreatsCancellationAsFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	message, success := fixSelectedCompletion(ctx, 2, 1)
	if success || !strings.Contains(message, "перервано") {
		t.Fatalf("cancelled completion: message=%q success=%v", message, success)
	}
}

func TestSyncToGitHubEventsWaitGroupAndDuplicateGuard(t *testing.T) {
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TmdbID: 181886, TitleEN: "Enemy"}})
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	a.gitRunner = func(_ context.Context, _ string, _ string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "clone" {
			once.Do(func() { close(entered); <-release })
			return nil, nil
		}
		return nil, nil
	}
	var mu sync.Mutex
	var events []string
	a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
		mu.Lock()
		events = append(events, name)
		mu.Unlock()
	}
	a.SyncToGitHub()
	<-entered
	a.SyncToGitHub()
	close(release)
	a.wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	started, finished := 0, 0
	for _, event := range events {
		if event == "github-sync-started" {
			started++
		}
		if event == "github-sync-finished" {
			finished++
		}
	}
	if started != 1 || finished != 1 {
		t.Fatalf("events=%v; want one started and one finished", events)
	}
}

func TestSyncToGitHubPushFailureEmitsFailure(t *testing.T) {
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TmdbID: 181886}})
	a.gitRunner = func(_ context.Context, _ string, _ string, args ...string) ([]byte, error) {
		if args[0] == "diff" {
			return nil, pagesTestExit(1)
		}
		if len(args) > 0 && args[0] == "push" {
			return []byte("rejected"), errors.New("exit status 1")
		}
		return nil, nil
	}
	var payload map[string]interface{}
	a.eventEmitter = func(_ context.Context, name string, data ...interface{}) {
		if name == "github-sync-finished" && len(data) == 1 {
			payload, _ = data[0].(map[string]interface{})
		}
	}
	a.SyncToGitHub()
	a.wg.Wait()
	if payload == nil || payload["success"] != false {
		t.Fatalf("finished payload = %#v; want success=false", payload)
	}
}

func TestRunScanDiskErrorPreservesShowcaseAndState(t *testing.T) {
	a, dir := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TmdbID: 181886, TitleEN: "Enemy"}})
	a.diskFileScanner = func(context.Context) ([]string, error) { return nil, errors.New("disk unavailable") }
	var mu sync.Mutex
	var events []string
	a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
		mu.Lock()
		events = append(events, name)
		mu.Unlock()
	}
	a.RunScan()
	a.wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	assertFailedScanFinalization(t, a, dir, events)
}

func TestRunScanCancellationPreservesShowcaseAndState(t *testing.T) {
	a, dir := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TmdbID: 181886, TitleEN: "Enemy"}})
	entered := make(chan struct{})
	a.diskFileScanner = func(ctx context.Context) ([]string, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	var mu sync.Mutex
	var events []string
	a.eventEmitter = func(_ context.Context, name string, _ ...interface{}) {
		mu.Lock()
		events = append(events, name)
		mu.Unlock()
	}
	a.RunScan()
	<-entered
	a.StopScan()
	a.wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	assertFailedScanFinalization(t, a, dir, events)
}

func TestRunScanNoChangesUsesCurrentDatabase(t *testing.T) {
	a, dir := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TmdbID: 181886, TitleEN: "Enemy"}})
	a.cfg.MediaFolderPath = dir
	path := filepath.Join(dir, "Enemy.mkv")
	a.diskFileScanner = func(context.Context) ([]string, error) { return []string{path}, nil }
	a.RunScan()
	a.wg.Wait()
	content, err := os.ReadFile(a.cfg.HTMLPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "Enemy") {
		t.Fatal("no-change scan did not generate showcase from current database")
	}
	if got := a.db.GetState(context.Background(), "last_scan_at"); got == "" {
		t.Fatal("successful no-change scan did not set last_scan_at")
	}
}

func assertFailedScanFinalization(t *testing.T, a *App, dir string, events []string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, "local.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "Enemy") {
		t.Fatal("failed scan replaced showcase with an empty collection")
	}
	if got := a.db.GetState(context.Background(), "last_scan_at"); got != "" {
		t.Fatalf("failed scan changed last_scan_at to %q", got)
	}
	finished := 0
	for _, event := range events {
		if event == "scan-finished" {
			finished++
		}
	}
	if finished != 1 {
		t.Fatalf("events=%v; want exactly one scan-finished", events)
	}
}

// --- app_github_test.go ---

type pagesTestExit int

func (e pagesTestExit) Error() string { return fmt.Sprintf("exit status %d", e) }
func (e pagesTestExit) ExitCode() int { return int(e) }

func pagesTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runPagesGit(t.Context(), dir, "git", args...)
	if err != nil {
		t.Fatalf("fixture git %s: %s: %v", args[0], out, err)
	}
	return strings.TrimSpace(string(out))
}

func pagesTestWrite(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
}

// Only file transport is permitted, including for the real production runner.
// The configured HTTPS repository is rewritten solely in this test's Git config.
func pagesTestOrigin(t *testing.T) (a *App, author, origin string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	a, _ = newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv", TitleEN: "Enemy", PosterURL: "https://cdn.example/enemy", LocalPosterPath: "private-poster.jpg"}})
	origin = filepath.Join(root, "origin.git")
	author = filepath.Join(root, "author")
	originPath := filepath.ToSlash(origin)
	if !strings.HasPrefix(originPath, "/") {
		originPath = "/" + originPath
	}
	originURL := (&url.URL{Scheme: "file", Path: originPath}).String()
	for _, pair := range [][2]string{
		{"user.name", "Pages Test"}, {"user.email", "pages@example.invalid"}, {"core.autocrlf", "false"},
		{"url." + originURL + ".insteadOf", a.cfg.GithubURL},
	} {
		pagesTestGit(t, root, "config", "--global", pair[0], pair[1])
	}
	branch := a.cfg.GitHubPagesBranch
	pagesTestGit(t, root, "init", "--bare", "-b", branch, origin)
	pagesTestGit(t, root, "init", "-b", branch, author)
	pagesTestWrite(t, filepath.Join(author, "keep.txt"), "remote-only\n")
	pagesTestGit(t, author, "add", "keep.txt")
	pagesTestGit(t, author, "commit", "-m", "Initial remote")
	pagesTestGit(t, author, "remote", "add", "origin", origin)
	pagesTestGit(t, author, "push", "origin", branch)
	return
}

func TestPagesPublishesFromAnyDirectory(t *testing.T) {
	a, author, origin := pagesTestOrigin(t)
	plain := t.TempDir()
	unrelated := t.TempDir()
	pagesTestGit(t, unrelated, "init", "-b", "unrelated")
	pagesTestGit(t, unrelated, "commit", "--allow-empty", "-m", "Unrelated")
	stale := t.TempDir()
	pagesTestGit(t, plain, "clone", origin, stale)
	pagesTestGit(t, stale, "commit", "--allow-empty", "-m", "Unpublished local commit")
	pagesTestGit(t, author, "commit", "--allow-empty", "-m", "Advance remote")
	pagesTestGit(t, author, "push", "origin", "HEAD")
	run := a.gitRunner
	var clones []string
	a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if args[0] == "clone" {
			clones = append(clones, dir)
		}
		out, err := run(ctx, dir, name, args...)
		if args[0] == "clone" && err == nil && pagesTestGit(t, dir, "rev-parse", "--is-shallow-repository") != "true" {
			t.Fatal("expected a shallow clone")
		}
		return out, err
	}
	t.Setenv("GIT_DIR", filepath.Join(stale, ".git"))
	t.Setenv("GIT_WORK_TREE", stale)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(stale, ".git", "index"))
	for _, dir := range []string{plain, unrelated, stale} {
		t.Chdir(dir)
		pagesTestWrite(t, filepath.Join(dir, "index.html"), "local work")
		var before, status string
		if dir != plain {
			pagesTestGit(t, dir, "add", "index.html")
			before = pagesTestGit(t, dir, "rev-parse", "HEAD")
			status = pagesTestGit(t, dir, "status", "--porcelain")
		}
		parent := pagesTestGit(t, origin, "rev-parse", "HEAD")
		if err := a.db.SaveMoviesBatch(t.Context(), []storage.Movie{{Filename: fmt.Sprintf("Film-%d.mkv", len(clones)), TitleEN: "Film"}}); err != nil {
			t.Fatal(err)
		}
		ok, msg := a.syncToGitHub(t.Context())
		if !ok {
			t.Fatal(msg)
		}
		if got := pagesTestGit(t, origin, "rev-parse", "HEAD^"); got != parent {
			t.Fatalf("parent %s, want %s", got, parent)
		}
		if got := pagesTestGit(t, origin, "diff-tree", "--no-commit-id", "--name-only", "-r", "HEAD"); got != "index.html" {
			t.Fatal(got)
		}
		html := pagesTestGit(t, origin, "show", "HEAD:index.html")
		if !strings.Contains(html, "https://cdn.example/enemy") || strings.Contains(html, "private-poster.jpg") || strings.Contains(html, `base64,">`) {
			t.Fatal("mobile poster or embedded favicon missing")
		}
		data, err := os.ReadFile(filepath.Join(dir, "index.html"))
		if err != nil || string(data) != "local work" {
			t.Fatal("modified launch directory")
		}
		if dir != plain && (pagesTestGit(t, dir, "rev-parse", "HEAD") != before || pagesTestGit(t, dir, "status", "--porcelain") != status) {
			t.Fatal("modified foreign history or index")
		}
		if _, err := os.Stat(a.cfg.HTMLPath); !os.IsNotExist(err) {
			t.Fatal("local export changed")
		}
	}
	// Move the published timestamp into the past. Unchanged data must stay
	// a no-op across both a clock tick and a different process working directory.
	pagesTestGit(t, author, "pull", "--ff-only", "origin", a.cfg.GitHubPagesBranch)
	path := filepath.Join(author, "index.html")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := regexp.MustCompile(`(📅 Оновлено: <strong>)[0-9.]+ о [0-9:]+`).ReplaceAllString(string(data), "${1}01.01.2000 о 00:01")
	if old == string(data) {
		t.Fatal("missing template timestamp")
	}
	pagesTestWrite(t, path, old)
	pagesTestGit(t, author, "commit", "-am", "Previously published")
	pagesTestGit(t, author, "push", "origin", "HEAD")
	head := pagesTestGit(t, origin, "rev-parse", "HEAD")
	t.Chdir(plain)
	if ok, msg := a.syncToGitHub(t.Context()); !ok || !strings.Contains(msg, "актуальну") {
		t.Fatal(msg)
	}
	if pagesTestGit(t, origin, "rev-parse", "HEAD") != head {
		t.Fatal("created redundant commit")
	}
	if len(clones) != 4 {
		t.Fatalf("clones=%d", len(clones))
	}
	for _, dir := range clones {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("temporary clone remains")
		}
	}
}

func TestPagesConcurrentPush(t *testing.T) {
	for _, always := range []bool{false, true} {
		t.Run(fmt.Sprint("continuous=", always), func(t *testing.T) {
			a, author, origin := pagesTestOrigin(t)
			run := a.gitRunner
			var clones []string
			var pushes int
			var concurrentHead string
			a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				switch args[0] {
				case "clone":
					clones = append(clones, dir)
				case "push":
					pushes++
					if pushes == 1 || always {
						pagesTestGit(t, author, "commit", "--allow-empty", "-m", "Concurrent update")
						pagesTestGit(t, author, "push", "origin", "HEAD")
						concurrentHead = pagesTestGit(t, origin, "rev-parse", "HEAD")
					}
				}
				return run(ctx, dir, name, args...)
			}
			ok, msg := a.syncToGitHub(t.Context())
			if always {
				if ok || pushes != 3 || !strings.Contains(msg, "трьох") || pagesTestGit(t, origin, "rev-parse", "HEAD") != concurrentHead {
					t.Fatal(pushes, msg)
				}
			} else if !ok || pushes != 2 || pagesTestGit(t, origin, "rev-parse", "HEAD^") != concurrentHead {
				t.Fatal(pushes, msg)
			}
			if len(clones) != pushes {
				t.Fatalf("clones=%d pushes=%d", len(clones), pushes)
			}
			for _, dir := range clones {
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatal("temporary clone remains")
				}
			}
		})
	}
}

func TestPagesRefusesRemoteIndexSymlink(t *testing.T) {
	a, author, origin := pagesTestOrigin(t)
	victim := filepath.Join(t.TempDir(), "keep.html")
	pagesTestWrite(t, victim, "untouched")
	// Create a Git symlink entry on Windows even without OS symlink privileges.
	target := filepath.Join(author, "link-target")
	pagesTestWrite(t, target, filepath.ToSlash(victim))
	blob := pagesTestGit(t, author, "hash-object", "-w", "--", target)
	pagesTestGit(t, author, "update-index", "--add", "--cacheinfo", "120000,"+blob+",index.html")
	pagesTestGit(t, author, "commit", "-m", "Index is a link")
	pagesTestGit(t, author, "push", "origin", "HEAD")
	head := pagesTestGit(t, origin, "rev-parse", "HEAD")
	if ok, msg := a.syncToGitHub(t.Context()); ok || !strings.Contains(msg, "посилання") {
		t.Fatal(msg)
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "untouched" || pagesTestGit(t, origin, "rev-parse", "HEAD") != head {
		t.Fatal("symlink target or branch changed")
	}
}

func TestPagesFailureIsolation(t *testing.T) {
	a, _, origin := pagesTestOrigin(t)
	before := pagesTestGit(t, origin, "rev-parse", "HEAD")
	plain := t.TempDir()
	t.Chdir(plain)
	pagesTestWrite(t, filepath.Join(plain, "index.html"), "untouched")
	run := a.gitRunner
	for _, tc := range []struct{ label, stage, output, want string }{
		{"URL", "", "", "HTTPS"}, {"branch", "", "", "назва гілки"}, {"missing branch", "", "", "гілка"}, {"missing Git", "check-ref-format", "", "PATH"},
		{"auth", "clone", "fatal: Authentication failed", "автентифікації"}, {"network", "clone", "Could not resolve host", "мережі"},
		{"denied", "push", "Permission denied", "права"}, {"rejected", "push", "[remote rejected] (pre-receive hook declined)", "push"},
		{"commit", "commit", "fatal: unable to write index", "коміт"}, {"generate", "clone", "", "згенерувати"}, {"cancel", "clone", "", "скасовано"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			branch, remote := a.cfg.GitHubPagesBranch, a.cfg.GithubURL
			defer func() { a.cfg.GitHubPagesBranch = branch; a.cfg.GithubURL = remote }()
			switch tc.label {
			case "URL":
				a.cfg.GithubURL = "https://example.github.io/catalog"
			case "branch":
				a.cfg.GitHubPagesBranch = "bad..branch"
			case "missing branch":
				a.cfg.GitHubPagesBranch = "missing"
			}
			var dirs []string
			var pushes int
			a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				if args[0] == "check-ref-format" {
					dirs = append(dirs, dir)
				}
				if args[0] == "push" {
					pushes++
				}
				if args[0] == tc.stage {
					switch tc.label {
					case "cancel":
						cancel()
						return nil, ctx.Err()
					case "generate":
						out, err := run(ctx, dir, name, args...)
						if err == nil {
							err = os.Mkdir(filepath.Join(dir, "index.html"), 0755)
						}
						return out, err
					case "missing Git":
						return run(ctx, dir, "movielist-test-missing-git", args...)
					default:
						return []byte(tc.output), pagesTestExit(1)
					}
				}
				return run(ctx, dir, name, args...)
			}
			if ok, msg := a.syncToGitHub(ctx); ok || !strings.Contains(msg, tc.want) {
				t.Fatal(msg)
			}
			if len(dirs) > 1 || tc.stage != "push" && pushes != 0 {
				t.Fatal("unexpected retry/push")
			}
			for _, dir := range dirs {
				if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("clone remains")
				}
			}
			data, err := os.ReadFile(filepath.Join(plain, "index.html"))
			if err != nil || string(data) != "untouched" || pagesTestGit(t, origin, "rev-parse", "HEAD") != before {
				t.Fatal("side effects outside clone")
			}
		})
	}
}

func TestPagesShutdownCancelsBeforeDatabaseClose(t *testing.T) {
	a, _ := newTestAppDB(t, []storage.Movie{{Filename: "Enemy.mkv"}})
	entered := make(chan string, 1)
	a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		entered <- dir
		<-ctx.Done()
		return nil, ctx.Err()
	}
	a.SyncToGitHub()
	dir := <-entered
	done := make(chan struct{})
	go func() { a.shutdown(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown blocked")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("clone remains after shutdown")
	}
	a.SyncToGitHub()
	a.wg.Wait()
}

// A child with its own live connection lets the test distinguish stopping the
// command from also stopping its transport/credential helper.
func TestPagesProcessTreeCancellation(t *testing.T) {
	switch os.Getenv("MOVIELIST_TEST_PAGES_PROCESS") {
	case "parent", "parent-exits":
		child := pagesTestProcessCommand(context.Background(), "child", os.Getenv("MOVIELIST_TEST_PAGES_ADDR"))
		child.Env = append(child.Env, "MOVIELIST_TEST_PAGES_PARENT="+strconv.Itoa(os.Getpid()))
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if os.Getenv("MOVIELIST_TEST_PAGES_PROCESS") == "parent-exits" {
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			if _, err := io.ReadFull(os.Stdin, b[:]); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := child.Run(); err != nil {
			t.Fatal(err)
		}
		return
	case "child":
		conn, err := net.DialTimeout("tcp", os.Getenv("MOVIELIST_TEST_PAGES_ADDR"), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprintln(conn, os.Getenv("MOVIELIST_TEST_PAGES_PARENT"), os.Getpid()); err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	t.Run("active", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ln := pagesTestProcessListener(t)
		cmd := pagesTestProcessCommand(ctx, "parent", ln.Addr().String())
		done := make(chan error, 1)
		go func() {
			_, err := runPagesGitProcess(ctx, cmd)
			done <- err
		}()
		conn, _, _ := pagesTestAcceptProcess(t, ln)
		cancel()
		pagesTestAssertConnectionClosed(t, conn)
		pagesTestAssertWaitCanceled(t, done)
		if cmd.ProcessState == nil {
			t.Fatal("parent has no exit state")
		}
	})
	t.Run("early", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		cmd := pagesTestProcessCommand(ctx, "parent", "")
		if _, err := runPagesGitProcess(ctx, cmd); !errors.Is(err, context.Canceled) || cmd.Process != nil {
			t.Fatalf("pre-canceled command: process=%v err=%v", cmd.Process, err)
		}
	})
}

func TestPagesProcessCancellationCleansClone(t *testing.T) {
	a, _, _ := pagesTestOrigin(t)
	ln := pagesTestProcessListener(t)
	cloned := make(chan string, 1)
	run := a.gitRunner
	a.gitRunner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		out, err := run(ctx, dir, name, args...)
		if err != nil || args[0] != "clone" {
			return out, err
		}
		cloned <- dir
		cmd := pagesTestProcessCommand(ctx, "parent", ln.Addr().String())
		cmd.Dir = dir
		return runPagesGitProcess(ctx, cmd)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan string, 1)
	go func() {
		_, msg := a.syncToGitHub(ctx)
		done <- msg
	}()
	conn, _, _ := pagesTestAcceptProcess(t, ln)
	dir := <-cloned
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("expected real clone before cancellation: %v", err)
	}
	cancel()
	pagesTestAssertConnectionClosed(t, conn)
	select {
	case msg := <-done:
		if !strings.Contains(msg, "скасовано") {
			t.Fatal(msg)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("publication did not return after cancellation")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary clone remains: %v", err)
	}
}

func pagesTestProcessCommand(ctx context.Context, role, addr string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPagesProcessTreeCancellation$")
	cmd.Env = append(os.Environ(), "MOVIELIST_TEST_PAGES_PROCESS="+role, "MOVIELIST_TEST_PAGES_ADDR="+addr)
	cmd.WaitDelay = pagesGitWaitDelay
	return cmd
}

func pagesTestProcessListener(t *testing.T) *net.TCPListener {
	t.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func pagesTestAcceptProcess(t *testing.T, ln *net.TCPListener) (net.Conn, int, int) {
	t.Helper()
	_ = ln.SetDeadline(time.Now().Add(8 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var parentPID, childPID int
	if _, err := fmt.Fscanln(conn, &parentPID, &childPID); err != nil {
		t.Fatalf("read process readiness: %v", err)
	}
	return conn, parentPID, childPID
}

func pagesTestAssertConnectionClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	var b [1]byte
	if _, err := conn.Read(b[:]); err == nil {
		t.Fatal("unexpected helper data")
	} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		t.Fatal("child process survived cancellation")
	}
}

func pagesTestAssertWaitCanceled(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if !errors.Is(err, context.Canceled) && !errors.As(err, &exitErr) {
			t.Fatalf("expected canceled or terminated process, got %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Wait did not return after cancellation")
	}
}

func TestPagesCommitIgnoresGlobalGPGSignAndStripsUnsafeGitEnv(t *testing.T) {
	a, _, origin := pagesTestOrigin(t)
	pagesTestGit(t, t.TempDir(), "config", "--global", "commit.gpgsign", "true")
	pagesTestGit(t, t.TempDir(), "config", "--global", "gpg.program", "movielist-nonexistent-gpg")
	t.Setenv("GIT_HTTP_EXTRAHEADER", "Authorization: Bearer leaked")
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	t.Setenv("GIT_PROXY_COMMAND", "movielist-nonexistent-proxy")

	before := pagesTestGit(t, origin, "rev-parse", "HEAD")
	ok, msg := a.syncToGitHub(t.Context())
	if !ok {
		t.Fatalf("syncToGitHub failed with global commit.gpgsign=true: %s", msg)
	}
	after := pagesTestGit(t, origin, "rev-parse", "HEAD")
	if after == before {
		t.Fatal("expected new commit on origin")
	}
}

// --- app_git_log_test.go ---

func TestGitFailureLogsCauseWithoutCredentials(t *testing.T) {
	for _, command := range []string{"clone", "add", "commit", "push"} {
		t.Run(command, func(t *testing.T) {
			a, _ := newTestAppDB(t, nil)
			var output bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			defer slog.SetDefault(previous)
			var ui string
			a.eventEmitter = func(_ context.Context, name string, args ...interface{}) {
				if name == "log-message" {
					ui += args[0].(string)
				}
			}
			a.gitRunner = func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
				if args[0] == "diff" {
					return nil, pagesTestExit(1)
				}
				if args[0] != command {
					return nil, nil
				}
				return []byte("To https://user:private-password@github.com/example/repo.git?token=private-query\n! [rejected] main -> main (non-fast-forward)\nAuthorization: Bearer private-header\npassword=private-value\nghp_privateToken\nC:\\private\\repo"), pagesTestExit(1)
			}
			_, err := a.publishPagesAttempt(a.ctx, *a.cfg, nil)
			if err == nil {
				t.Fatal("expected publication failure")
			}
			ui += err.Error()
			var event map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
				t.Fatal(err)
			}
			if event["msg"] != "git_command_failed" || event["command"] != command || event["level"] != "ERROR" || !strings.Contains(event["output"].(string), "non-fast-forward") {
				t.Fatalf("missing Git failure cause: %v", event)
			}
			for _, secret := range []string{"private-password", "private-query", "private-header", "private-value", "ghp_privateToken", `C:\private\repo`} {
				if strings.Contains(output.String(), secret) || strings.Contains(ui, secret) {
					t.Fatalf("diagnostics exposed %q", secret)
				}
			}
		})
	}
}

func TestGitUnchangedCommitIsInformationalAndSkipsPush(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	defer slog.SetDefault(previous)
	pushed := false
	a.gitRunner = func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		if args[0] == "diff" {
			return nil, pagesTestExit(1)
		}
		if args[0] == "commit" {
			return []byte("nothing to commit, working tree clean"), pagesTestExit(1)
		}
		if args[0] == "push" {
			pushed = true
		}
		return nil, nil
	}
	if _, err := a.publishPagesAttempt(a.ctx, *a.cfg, nil); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
		t.Fatal(err)
	}
	if pushed || event["msg"] != "git_commit_no_changes" || event["level"] != "INFO" {
		t.Fatalf("unchanged commit handling: %v, pushed=%v", event, pushed)
	}
}

func TestSafeGitDiagnosticMasksUNCPaths(t *testing.T) {
	got := safeGitDiagnostic(`fatal: repository '\\server\share\repo' not found`)
	if strings.Contains(got, `\\server\share\repo`) {
		t.Fatalf("UNC path was not masked: %q", got)
	}
	if !strings.Contains(got, "[path]") {
		t.Fatalf("expected [path] placeholder, got %q", got)
	}
}

// --- app_diagnostics_test.go ---

func captureDiagnostics(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &output
}

func TestStartupLogsVersion(t *testing.T) {
	t.Setenv("APP_VERSION", "runtime-override-must-be-ignored")
	output := captureDiagnostics(t)
	a := NewApp()
	a.cfg = &config.Config{DBPath: filepath.Join(t.TempDir(), "movies.db"), PostersDir: t.TempDir()}
	a.startup(context.Background())
	defer a.db.Close()
	defer a.tmdbClient.Close()
	var event map[string]any
	if err := json.Unmarshal(bytes.Split(output.Bytes(), []byte("\n"))[0], &event); err != nil {
		t.Fatal(err)
	}
	if event["msg"] != "app_started" || event["version"] != version.Current {
		t.Fatal(event)
	}
}

func TestGetAppVersionWithoutRuntimeConfig(t *testing.T) {
	t.Setenv("APP_VERSION", "runtime-override-must-be-ignored")
	if NewApp().GetAppVersion() != version.Current {
		t.Fatal("API does not use embedded release version")
	}
}

func TestMetadataRepairLogDescribesChangesAndPreservedIdentity(t *testing.T) {
	output := captureDiagnostics(t)
	before := storage.Movie{Filename: "film.mkv", TmdbID: 42, MediaType: "movie", TitleUA: "Український фільм", Plot: "Це український опис.", VerificationScore: .9, NeedsReview: true, ReviewReason: "test"}
	a := repairTestApp(t, before)
	a.repairDetailsFetcher = func(context.Context, tmdb.MediaType, int) (*tmdb.MovieInfo, error) {
		return &tmdb.MovieInfo{TMDBID: 42, MediaType: tmdb.MediaTypeMovie, TitleUA: before.TitleUA, Plot: "Новий український опис."}, nil
	}
	if _, err := a.RepairMetadata(before.Filename); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n")) {
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event["msg"] == "metadata_repaired" {
			break
		}
	}
	for _, key := range []string{"tmdb_id", "media_type", "verification_score", "needs_review", "review_reason"} {
		if event["before_"+key] == nil || event["before_"+key] != event["after_"+key] {
			t.Fatalf("identity/state changed: %s: %v", key, event)
		}
	}
	if event["title_source"] != "tmdb" || event["plot_source"] != "tmdb" || event["duration_ms"] == nil || !reflect.DeepEqual(event["changed_fields"], []any{"plot"}) {
		t.Fatal(event)
	}
}
