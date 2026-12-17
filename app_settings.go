package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"movielist-app/internal/config"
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

func (a *App) updateSettings(fn func(*config.Settings) error) error {
	store, err := a.getSettingsStore()
	if err != nil {
		return err
	}
	updated, err := store.Update(fn)
	if err != nil {
		return err
	}
	a.applySettingsToConfig(updated)
	return nil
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
