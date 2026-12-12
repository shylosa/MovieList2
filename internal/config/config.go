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

// BuildMode reports the compile-time Wails build mode.
func BuildMode() string {
	if devMode {
		return "dev"
	}
	return "production"
}

// BaseDir визначає базову директорію внутрішніх файлів програми — ту саму
// функцію, що використовує main.go.
// Будь-яка звичайна збірка (`wails build`, `go build`), де б не лежав EXE,
// завжди використовує каталог фактичного EXE; CWD процесу ігнорується, тому
// каталог програми можна копіювати в будь-яке місце.
// Dev-збірка `wails dev` компілюється з build tag "dev" і запускається з
// CWD = корінь проєкту, тому лише в ній базою є CWD (папка розробки).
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

	// Environment settings; build version is stored separately.
	groqKey := os.Getenv("GROQ_API_KEY")
	grokKey := os.Getenv("GROK_API_KEY")
	// Compatibility for the Groq credential previously stored under GROK_API_KEY.
	// Clear grokKey so a Groq key is never sent to xAI.
	if strings.HasPrefix(grokKey, "gsk_") {
		if groqKey == "" {
			groqKey = grokKey
		}
		grokKey = ""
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
		GrokAPIKey:         grokKey,
		GrokModel:          getEnvOrDefault("GROK_MODEL", "grok-3-mini"),
		GroqAPIKey:         groqKey,
		GroqModel:          getEnvOrDefault("GROQ_MODEL", "openai/gpt-oss-120b"),
		GitHubPagesBranch:  getEnvOrDefault("GITHUB_PAGES_BRANCH", "gh-pages"),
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
