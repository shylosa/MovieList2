package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"
)

// Config зберігає всі налаштування програми
type Config struct {
	BaseDir            string
	EnvPath            string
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
	GrokAPIKey         string
	GrokModel          string
	GroqAPIKey         string
	GroqModel          string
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

// BaseDir визначає базову директорію внутрішніх файлів програми.
// Dev-збірка Wails розміщує EXE у <проєкт>/build/bin і запускається з CWD
// кореня проєкту, тому в dev-режимі базою є CWD (папка розробки).
// Для звичайного запуску базою є каталог EXE, CWD ігнорується.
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
	if isDevBuildDir(exeDir) {
		if cwd, err := os.Getwd(); err == nil && filepath.IsAbs(cwd) {
			slog.Info("dev_base_dir_from_cwd", slog.String("exe_dir", exeDir), slog.String("base_dir", cwd))
			return cwd
		}
	}
	return exeDir
}

// isDevBuildDir reports whether dir is the Wails build output directory
// (<project>/build/bin), куди wails dev і wails build кладуть бінарник.
func isDevBuildDir(dir string) bool {
	return filepath.Base(dir) == "bin" && filepath.Base(filepath.Dir(dir)) == "build"
}

// Load зчитує .env та заповнює структуру Config
func Load(baseDir string) (*Config, error) {
	if !filepath.IsAbs(baseDir) {
		return nil, errors.New("executable directory is not absolute")
	}
	envPath := filepath.Join(baseDir, ".env")
	if err := godotenv.Load(envPath); err == nil {
		slog.Info("env_loaded", slog.String("path", envPath))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot read or parse .env beside the executable")
	}

	dbPath, err := internalPath(baseDir, "DB_PATH", "movies.db")
	if err != nil {
		return nil, err
	}
	htmlPath, err := internalPath(baseDir, "HTML_PATH", "local_index.html")
	if err != nil {
		return nil, err
	}
	postersDir, err := internalPath(baseDir, "POSTERS_DIR", "posters")
	if err != nil {
		return nil, err
	}

	// Парсимо список виключень
	excludeRaw := getEnvOrDefault("EXCLUDE_FOLDERS", "")
	var excludeList []string
	if excludeRaw != "" {
		for _, item := range strings.Split(excludeRaw, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				excludeList = append(excludeList, trimmed)
			}
		}
	}

	modelsRaw := getEnvOrDefault("GEMINI_MODELS", "gemini-2.5-flash,gemini-flash-lite-latest")
	var modelsList []string
	for _, m := range strings.Split(modelsRaw, ",") {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			modelsList = append(modelsList, trimmed)
		}
	}

	// Налаштування середовища; версія збірки зберігається окремо.
	groqKey := os.Getenv("GROQ_API_KEY")
	// Compatibility for the Groq credential previously stored under GROK_API_KEY.
	if groqKey == "" && strings.HasPrefix(os.Getenv("GROK_API_KEY"), "gsk_") {
		groqKey = os.Getenv("GROK_API_KEY")
	}
	return &Config{
		BaseDir:            baseDir,
		EnvPath:            envPath,
		LogLevel:           getEnvOrDefault("LOG_LEVEL", "info"),
		GithubName:         getEnvOrDefault("GITHUB_NAME", "shylosa"),
		GithubURL:          getEnvOrDefault("GITHUB_URL", "https://github.com/shylosa/MovieList2"),
		GithubPageURL:      getEnvOrDefault("GITHUB_PAGE_URL", "https://shylosa.github.io/MovieList2"),
		MediaFolderPath:    getEnvOrDefault("MEDIA_FOLDER_PATH", ""),
		ExcludeFolders:     excludeList,
		GeminiAPIKey:       os.Getenv("GEMINI_API_KEY"),
		GeminiModels:       modelsList,
		TMDBAPIKey:         getEnvOrDefault("TMDB_API_KEY", ""),
		DBPath:             dbPath,
		HTMLPath:           htmlPath,
		PostersDir:         postersDir,
		GoogleSheetURL:     getEnvOrDefault("GOOGLE_SHEET_URL", ""),
		SheetWorksheetName: getEnvOrDefault("GOOGLE_SHEET_WORKSHEET_NAME", "base"),
		GrokAPIKey:         os.Getenv("GROK_API_KEY"),
		GrokModel:          getEnvOrDefault("GROK_MODEL", "grok-3-mini"),
		GroqAPIKey:         groqKey,
		GroqModel:          getEnvOrDefault("GROQ_MODEL", "openai/gpt-oss-120b"),
		GitHubPagesBranch:  getEnvOrDefault("GITHUB_PAGES_BRANCH", "main"),
	}, nil
}

// getEnvOrDefault дістає значення або повертає передане дефолтне
func getEnvOrDefault(key, fallback string) string {
	val := os.Getenv(key)
	if val == "" {
		return fallback
	}
	return val
}
