package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"unicode/utf8"

	"movielist-app/internal/config"
	"movielist-app/internal/utils"
)

const (
	startupNoticeCodeSettingsRecovered = "settings_recovered"
	startupNoticeMsgSettingsRecovered  = "Не вдалося прочитати settings.json — створено новий файл зі стандартними налаштуваннями. Попередню копію збережено як settings.json.bak."
)

// StartupNotice describes a single calm informational notice shown to the user
// after startup (for example, when a corrupted settings.json was reset to defaults).
type StartupNotice struct {
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
	BackupPath string `json:"backup_path,omitempty"`
}

// SettingsDocument represents the raw settings.json content and revision for the UI editor.
type SettingsDocument struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Revision string `json:"revision"`
}

// SaveSettingsResult reports the outcome of validating, saving, and hot-applying settings.json.
type SaveSettingsResult struct {
	Saved           bool     `json:"saved"`
	RestartRequired bool     `json:"restartRequired"`
	RestartFields   []string `json:"restartFields,omitempty"`
	Content         string   `json:"content"`
	Revision        string   `json:"revision"`
}

// GetStartupNotice returns the startup informational notice, if any.
func (a *App) GetStartupNotice() StartupNotice {
	_, release, err := a.beginOperation()
	if err != nil {
		return StartupNotice{}
	}
	defer release()

	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	if a.startupNotice == nil {
		return StartupNotice{}
	}
	return *a.startupNotice
}

func (a *App) setSettingsRecoveredNotice(backupPath string) {
	a.settingsMu.Lock()
	a.startupNotice = &StartupNotice{
		Code:       startupNoticeCodeSettingsRecovered,
		Message:    startupNoticeMsgSettingsRecovered,
		BackupPath: backupPath,
	}
	a.settingsMu.Unlock()
}

func (a *App) resolveSettingsPath() string {
	cfg := a.configSnapshot()
	if cfg == nil {
		return ""
	}
	if strings.TrimSpace(cfg.SettingsPath) != "" {
		return cfg.SettingsPath
	}
	if strings.TrimSpace(cfg.BaseDir) != "" {
		return config.SettingsFilePath(cfg.BaseDir)
	}
	return ""
}

func (a *App) getSettingsStore() (*config.SettingsStore, error) {
	path := a.resolveSettingsPath()
	if path == "" {
		return nil, fmt.Errorf("settings path unavailable")
	}

	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()

	if a.settingsStore != nil && a.settingsStore.Path() == path {
		return a.settingsStore, nil
	}
	store, existed, err := config.LoadSettingsStore(path)
	if err != nil {
		return nil, err
	}
	if !existed {
		if cfg := a.configSnapshot(); cfg != nil {
			store = config.NewSettingsStore(path, cfg.ToSettings())
		}
	}
	a.settingsStore = store
	return store, nil
}

func (a *App) applySettingsToConfig(s config.Settings) {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	if a.cfg == nil {
		return
	}
	if err := a.cfg.ApplySettings(s); err != nil {
		slog.Warn("settings_apply_failed", slog.Any("error", err))
	}
}

func (a *App) applyHotSettingsToConfig(s config.Settings) ([]string, error) {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	if a.cfg == nil {
		return nil, nil
	}
	return a.cfg.ApplyHotSettings(s)
}

func (a *App) updateSettings(fn func(*config.Settings) error) error {
	store, err := a.getSettingsStore()
	if err != nil {
		return err
	}
	updated, err := store.Update(fn)
	if err != nil {
		return err
	}
	if _, err := a.applyHotSettingsToConfig(updated); err != nil {
		slog.Warn("settings_apply_failed", slog.Any("error", err))
	}
	return nil
}

// GetSettingsRaw reads the current raw settings.json content (formatted UTF-8 JSON).
// If the file is missing on disk, it returns the formatted active settings snapshot.
func (a *App) GetSettingsRaw() (SettingsDocument, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return SettingsDocument{}, err
	}
	defer release()

	a.configFileMutex.Lock()
	defer a.configFileMutex.Unlock()

	if err := ctx.Err(); err != nil {
		return SettingsDocument{}, err
	}
	cfg := a.configSnapshot()
	if cfg == nil {
		return SettingsDocument{}, fmt.Errorf("Конфігурація недоступна.")
	}
	path := a.resolveSettingsPath()
	if path == "" {
		return SettingsDocument{}, fmt.Errorf("Шлях до settings.json недоступний.")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return SettingsDocument{}, fmt.Errorf("Не вдалося прочитати settings.json: %w", err)
		}
		active := cfg.ToSettings()
		if store, storeErr := a.getSettingsStore(); storeErr == nil && store != nil {
			active = store.Get()
		}
		formatted, fmtErr := config.FormatSettingsJSON(active)
		if fmtErr != nil {
			return SettingsDocument{}, fmt.Errorf("Не вдалося сформувати settings.json: %w", fmtErr)
		}
		return SettingsDocument{
			Path:     path,
			Content:  formatted,
			Revision: fmt.Sprintf("%x", sha256.Sum256(nil)),
		}, nil
	}

	if !utf8.Valid(data) {
		return SettingsDocument{}, fmt.Errorf("Файл settings.json має бути у UTF-8.")
	}
	content := strings.TrimPrefix(string(data), "\ufeff")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	return SettingsDocument{
		Path:     path,
		Content:  content,
		Revision: fmt.Sprintf("%x", sha256.Sum256(data)),
	}, nil
}

// SaveSettingsRaw strictly validates raw JSON, atomically saves settings.json via
// SettingsStore, hot-applies safe runtime settings in memory, and reports whether
// changing db_path or posters_dir requires an application restart.
func (a *App) SaveSettingsRaw(content, revision string) (SaveSettingsResult, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return SaveSettingsResult{}, err
	}
	defer release()

	a.configFileMutex.Lock()
	defer a.configFileMutex.Unlock()

	if err := ctx.Err(); err != nil {
		return SaveSettingsResult{}, err
	}
	cfg := a.configSnapshot()
	if cfg == nil {
		return SaveSettingsResult{}, fmt.Errorf("Конфігурація недоступна.")
	}
	path := a.resolveSettingsPath()
	if path == "" {
		return SaveSettingsResult{}, fmt.Errorf("Шлях до settings.json недоступний.")
	}

	if revision != "" {
		currentBytes, readErr := os.ReadFile(path)
		if readErr != nil && !os.IsNotExist(readErr) {
			return SaveSettingsResult{}, fmt.Errorf("Не вдалося прочитати settings.json: %w", readErr)
		}
		currentRev := fmt.Sprintf("%x", sha256.Sum256(currentBytes))
		if currentRev != revision {
			return SaveSettingsResult{}, fmt.Errorf("Файл settings.json змінено поза програмою. Оновіть редактор перед збереженням.")
		}
	}

	parsed, err := config.ParseAndValidateSettingsJSON(content, cfg.BaseDir)
	if err != nil {
		return SaveSettingsResult{}, err
	}

	if err := ctx.Err(); err != nil {
		return SaveSettingsResult{}, err
	}

	store, err := a.getSettingsStore()
	if err != nil {
		return SaveSettingsResult{}, fmt.Errorf("Не вдалося відкрити сховище налаштувань: %w", err)
	}
	if err := store.Save(parsed); err != nil {
		return SaveSettingsResult{}, fmt.Errorf("Не вдалося зберегти settings.json: %w", err)
	}

	restartFields, applyErr := a.applyHotSettingsToConfig(parsed)
	if applyErr != nil {
		slog.Warn("settings_hot_apply_failed", slog.Any("error", applyErr))
	}
	utils.SetLogLevel(config.ResolveLogLevel(parsed.LogLevel))
	if a.tmdbClient != nil {
		if snap := a.configSnapshot(); snap != nil {
			a.tmdbClient.SetMediaRoots(snap.MediaFolderPath, append(append([]string{}, snap.ScanRoots()...), snap.MediaSources...))
		}
	}
	a.modelsMutex.Lock()
	a.aiModelsCache = nil
	a.modelsMutex.Unlock()

	savedBytes, readErr := os.ReadFile(path)
	var savedContent, savedRevision string
	if readErr == nil {
		savedContent = string(savedBytes)
		savedRevision = fmt.Sprintf("%x", sha256.Sum256(savedBytes))
	} else {
		formatted, _ := config.FormatSettingsJSON(parsed)
		savedContent = formatted
		savedRevision = fmt.Sprintf("%x", sha256.Sum256([]byte(formatted)))
	}

	return SaveSettingsResult{
		Saved:           true,
		RestartRequired: len(restartFields) > 0,
		RestartFields:   restartFields,
		Content:         savedContent,
		Revision:        savedRevision,
	}, nil
}

// reloadSettings reloads settings.json from disk into memory and applies it to a.cfg.
func (a *App) reloadSettings() error {
	store, err := a.getSettingsStore()
	if err != nil {
		return err
	}
	loaded, err := store.Reload()
	if err != nil {
		return err
	}
	a.applySettingsToConfig(loaded)
	return nil
}

// initSettings binds settings.json on startup as the single source of truth for
// all non-sensitive application settings. On a cold start (file absent), clean
// defaults are written atomically. If settings.json was corrupted, it is backed
// up to settings.json.bak, replaced with clean defaults, and exposed to the UI
// via GetStartupNotice().
func (a *App) initSettings(ctx context.Context) {
	if cfg := a.configSnapshot(); cfg != nil && cfg.SettingsRecovered {
		a.setSettingsRecoveredNotice(cfg.SettingsBackupPath)
	}

	path := a.resolveSettingsPath()
	if path == "" {
		return
	}
	store, res, err := config.LoadOrRecoverSettingsStore(path)
	if err != nil {
		slog.Error("settings_load_failed", slog.String("path", path), slog.Any("error", err))
		return
	}
	if res.Recovered {
		a.cfgMu.Lock()
		if a.cfg != nil {
			a.cfg.SettingsRecovered = true
			a.cfg.SettingsBackupPath = res.BackupPath
		}
		a.cfgMu.Unlock()
		a.setSettingsRecoveredNotice(res.BackupPath)
	}
	if res.Existed {
		a.settingsMu.Lock()
		a.settingsStore = store
		a.settingsMu.Unlock()
		a.applySettingsToConfig(store.Get())
		return
	}

	initial := config.DefaultSettings()
	if cfg := a.configSnapshot(); cfg != nil {
		initial = cfg.ToSettings()
	}
	if ctx.Err() != nil {
		return
	}
	if err := store.Save(initial); err != nil {
		slog.Warn("settings_init_save_failed", slog.String("path", path), slog.Any("error", err))
		store = config.NewSettingsStore(path, initial)
	} else {
		slog.Info("settings_initialized_defaults", slog.String("path", path))
	}

	a.settingsMu.Lock()
	a.settingsStore = store
	a.settingsMu.Unlock()
	a.applySettingsToConfig(initial)
}
