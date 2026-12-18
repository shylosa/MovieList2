package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/joho/godotenv"

	"movielist-app/internal/version"
)

// Config holds runtime paths, secrets and Google Sheets config from .env,
// and all other non-sensitive application settings from settings.json.
type Config struct {
	BaseDir            string
	EnvPath            string
	SettingsPath       string
	SettingsRecovered  bool
	SettingsBackupPath string
	LogLevel           string
	GithubName         string
	GithubURL          string
	GithubPageURL      string
	MediaFolderPath    string
	MediaFolders       []string
	MediaSources       []string
	ExcludeFolders     []string
	GeminiAPIKey       string
	GeminiModels       []string
	TMDBAPIKey         string
	DBPath             string
	HTMLPath           string
	PostersDir         string
	GoogleSheetURL     string
	SheetWorksheetName string
	MistralAPIKey      string
	MistralModels      []string
	GroqAPIKey         string
	GroqModels         []string
	GitHubPagesBranch  string
}

func ExecutableDir() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find executable: %w", err)
	}
	if !filepath.IsAbs(exePath) {
		return "", errors.New("executable path is not absolute")
	}
	return filepath.Dir(exePath), nil
}

// BuildMode reports the compile-time build mode ("dev" or "release").
func BuildMode() string {
	if !devMode && version.IsRelease() {
		return "release"
	}
	return "dev"
}

// BaseDir resolves the base directory for internal application files.
// Regular builds (`wails build`, `go build`) always use the executable directory
// regardless of process CWD. Dev builds (`wails dev`, build tag "dev") use the
// project root CWD so .env, settings.json, DB, and posters live in the repo root.
func BaseDir() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find executable: %w", err)
	}
	if !filepath.IsAbs(exePath) {
		return "", errors.New("executable path is not absolute")
	}
	return baseDirForExe(exePath), nil
}

func baseDirForExe(exePath string) string {
	exeDir := filepath.Dir(exePath)
	if devMode {
		if cwd, err := os.Getwd(); err == nil && filepath.IsAbs(cwd) {
			slog.Info("dev_base_dir_from_cwd")
			return cwd
		}
	}
	return exeDir
}

// BaseFilePath resolves a top-level file beside the executable (production)
// or in the development root directory (`wails dev`). Both .env and settings.json
// share this helper so their locations never diverge.
func BaseFilePath(baseDir, filename string) string {
	return filepath.Join(baseDir, filename)
}

// EnvFilePath returns the resolved .env file path for baseDir.
func EnvFilePath(baseDir string) string {
	return BaseFilePath(baseDir, ".env")
}

// SettingsFilePath returns the resolved settings.json file path for baseDir.
func SettingsFilePath(baseDir string) string {
	return BaseFilePath(baseDir, "settings.json")
}

// SettingsBackupPath returns the resolved settings.json.bak path for baseDir.
func SettingsBackupPath(baseDir string) string {
	return BaseFilePath(baseDir, "settings.json.bak")
}

// Load reads API secrets and Google Sheets configuration from .env (and process
// environment) and all other non-sensitive settings exclusively from settings.json.
// If settings.json exists but is corrupted, it is backed up to settings.json.bak
// and replaced with clean defaults.
func Load(baseDir string) (*Config, error) {
	if !filepath.IsAbs(baseDir) {
		return nil, errors.New("executable directory is not absolute")
	}
	envPath := EnvFilePath(baseDir)
	settingsPath := SettingsFilePath(baseDir)

	var envMap map[string]string
	if loaded, err := godotenv.Read(envPath); err == nil {
		envMap = loaded
		slog.Info("env_loaded", slog.String("path", envPath))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot read or parse .env beside the executable")
	}

	envVal := func(key string) string {
		if val, ok := os.LookupEnv(key); ok {
			return val
		}
		return envMap[key]
	}

	sheetName := strings.TrimSpace(envVal("GOOGLE_SHEET_WORKSHEET_NAME"))
	if sheetName == "" {
		sheetName = DefaultSheetWorksheetName
	}

	loadRes, err := LoadOrRecoverSettingsFile(settingsPath)
	if err != nil {
		return nil, err
	}
	if loadRes.Existed && !loadRes.Recovered {
		slog.Info("settings_loaded", slog.String("path", settingsPath))
	}

	cfg := &Config{
		BaseDir:            baseDir,
		EnvPath:            envPath,
		SettingsPath:       settingsPath,
		SettingsRecovered:  loadRes.Recovered,
		SettingsBackupPath: loadRes.BackupPath,
		TMDBAPIKey:         envVal("TMDB_API_KEY"),
		GeminiAPIKey:       envVal("GEMINI_API_KEY"),
		GroqAPIKey:         envVal("GROQ_API_KEY"),
		MistralAPIKey:      envVal("MISTRAL_API_KEY"),
		GoogleSheetURL:     strings.TrimSpace(envVal("GOOGLE_SHEET_URL")),
		SheetWorksheetName: sheetName,
	}
	if err := cfg.ApplySettings(loadRes.Settings); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ApplySettings copies all non-sensitive settings onto Config and validates
// internal paths against BaseDir when BaseDir is set.
func (c *Config) ApplySettings(s Settings) error {
	cp := s.Clone()
	normalizeSettings(&cp)

	if c.BaseDir != "" {
		dbPath, err := internalPathValue(c.BaseDir, "db_path", cp.DBPath, DefaultDBPath)
		if err != nil {
			return err
		}
		htmlPath, err := internalPathValue(c.BaseDir, "html_path", cp.HTMLPath, DefaultHTMLPath)
		if err != nil {
			return err
		}
		postersDir, err := internalPathValue(c.BaseDir, "posters_dir", cp.PostersDir, DefaultPostersDir)
		if err != nil {
			return err
		}
		c.DBPath = dbPath
		c.HTMLPath = htmlPath
		c.PostersDir = postersDir
	}

	c.LogLevel = ResolveLogLevel(cp.LogLevel)
	c.MediaFolders = cp.ScanFolders
	if len(cp.ScanFolders) > 0 {
		c.MediaFolderPath = cp.ScanFolders[0]
	} else {
		c.MediaFolderPath = ""
	}
	c.MediaSources = mergeUniqueFolderRoots(c.MediaSources, cp.ScanFolders)
	c.ExcludeFolders = cp.ExcludedFolders
	c.GeminiModels = cp.AIModels.Gemini
	c.GroqModels = cp.AIModels.Groq
	c.MistralModels = cp.AIModels.Mistral
	c.GithubName = cp.GithubName
	c.GithubURL = cp.GithubURL
	c.GithubPageURL = cp.GithubPageURL
	c.GitHubPagesBranch = cp.GitHubPagesBranch
	return nil
}

// ApplyHotSettings updates safe runtime settings in memory without altering active
// DBPath or PostersDir. Any storage paths that differ from the active runtime values
// are returned in restartFields so the UI can show a calm restart notice.
func (c *Config) ApplyHotSettings(s Settings) ([]string, error) {
	cp := s.Clone()
	normalizeSettings(&cp)

	var restartFields []string
	if c.BaseDir != "" {
		dbPath, err := internalPathValue(c.BaseDir, "db_path", cp.DBPath, DefaultDBPath)
		if err != nil {
			return nil, err
		}
		htmlPath, err := internalPathValue(c.BaseDir, "html_path", cp.HTMLPath, DefaultHTMLPath)
		if err != nil {
			return nil, err
		}
		postersDir, err := internalPathValue(c.BaseDir, "posters_dir", cp.PostersDir, DefaultPostersDir)
		if err != nil {
			return nil, err
		}
		if c.DBPath != "" && !sameResolvedPath(c.DBPath, dbPath) {
			restartFields = append(restartFields, "db_path")
		}
		if c.PostersDir != "" && !sameResolvedPath(c.PostersDir, postersDir) {
			restartFields = append(restartFields, "posters_dir")
		}
		c.HTMLPath = htmlPath
	} else {
		if c.DBPath != "" && !sameResolvedPath(c.DBPath, cp.DBPath) {
			restartFields = append(restartFields, "db_path")
		}
		if c.PostersDir != "" && !sameResolvedPath(c.PostersDir, cp.PostersDir) {
			restartFields = append(restartFields, "posters_dir")
		}
		c.HTMLPath = cp.HTMLPath
	}

	c.LogLevel = ResolveLogLevel(cp.LogLevel)
	c.MediaFolders = cp.ScanFolders
	if len(cp.ScanFolders) > 0 {
		c.MediaFolderPath = cp.ScanFolders[0]
	} else {
		c.MediaFolderPath = ""
	}
	c.MediaSources = mergeUniqueFolderRoots(c.MediaSources, cp.ScanFolders)
	c.ExcludeFolders = cp.ExcludedFolders
	c.GeminiModels = cp.AIModels.Gemini
	c.GroqModels = cp.AIModels.Groq
	c.MistralModels = cp.AIModels.Mistral
	c.GithubName = cp.GithubName
	c.GithubURL = cp.GithubURL
	c.GithubPageURL = cp.GithubPageURL
	c.GitHubPagesBranch = cp.GitHubPagesBranch
	return restartFields, nil
}

func sameResolvedPath(a, b string) bool {
	ca := filepath.Clean(strings.TrimSpace(a))
	cb := filepath.Clean(strings.TrimSpace(b))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// ToSettings exports Config's non-sensitive fields into a Settings snapshot.
func (c *Config) ToSettings() Settings {
	s := DefaultSettings()
	if c == nil {
		return s
	}
	if strings.TrimSpace(c.LogLevel) != "" {
		s.LogLevel = c.LogLevel
	}
	s.DBPath = relativeSettingPath(c.BaseDir, c.DBPath, DefaultDBPath)
	s.HTMLPath = relativeSettingPath(c.BaseDir, c.HTMLPath, DefaultHTMLPath)
	s.PostersDir = relativeSettingPath(c.BaseDir, c.PostersDir, DefaultPostersDir)
	if roots := c.ScanRoots(); len(roots) > 0 {
		s.ScanFolders = append([]string{}, roots...)
	} else {
		s.ScanFolders = []string{}
	}
	if c.ExcludeFolders != nil {
		s.ExcludedFolders = append([]string{}, c.ExcludeFolders...)
	}
	if len(c.GeminiModels) > 0 {
		s.AIModels.Gemini = append([]string{}, c.GeminiModels...)
	}
	if len(c.GroqModels) > 0 {
		s.AIModels.Groq = append([]string{}, c.GroqModels...)
	}
	if len(c.MistralModels) > 0 {
		s.AIModels.Mistral = append([]string{}, c.MistralModels...)
	}
	if c.GithubName != "" {
		s.GithubName = c.GithubName
	}
	if c.GithubURL != "" {
		s.GithubURL = c.GithubURL
	}
	if c.GithubPageURL != "" {
		s.GithubPageURL = c.GithubPageURL
	}
	if strings.TrimSpace(c.GitHubPagesBranch) != "" {
		s.GitHubPagesBranch = c.GitHubPagesBranch
	}
	normalizeSettings(&s)
	return s
}

func relativeSettingPath(baseDir, current, fallback string) string {
	current = strings.TrimSpace(current)
	if current == "" {
		return fallback
	}
	if baseDir != "" && filepath.IsAbs(current) {
		if rel, ok := relativeInside(baseDir, current); ok && rel != "." {
			return filepath.ToSlash(rel)
		}
		return fallback
	}
	return filepath.ToSlash(current)
}
