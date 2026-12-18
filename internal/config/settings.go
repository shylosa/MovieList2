package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	DefaultDBPath             = "movies.db"
	DefaultHTMLPath           = "local_index.html"
	DefaultPostersDir         = "posters"
	DefaultSheetWorksheetName = "base"
	DefaultGithubName         = ""
	DefaultGithubURL          = ""
	DefaultGithubPageURL      = ""
	DefaultGitHubPagesBranch  = "gh-pages"
)

// DefaultLogLevel returns the build-mode-appropriate default log level:
// "info" in release builds and "debug" in dev builds.
func DefaultLogLevel() string {
	if BuildMode() == "release" {
		return "info"
	}
	return "debug"
}

// ResolveLogLevel resolves "auto" or empty values to the build-mode default,
// while preserving explicit levels ("debug", "info", "warn", "error").
func ResolveLogLevel(level string) string {
	switch normalized := strings.ToLower(strings.TrimSpace(level)); normalized {
	case "", "auto":
		return DefaultLogLevel()
	default:
		return normalized
	}
}

// DefaultGeminiModels returns the clean cold-start fallback cascade for Gemini.
func DefaultGeminiModels() []string {
	return []string{
		"gemini-2.5-flash",
		"gemini-3.5-flash",
		"gemini-flash-latest",
		"gemini-2.5-flash-lite",
		"gemini-3.5-flash-lite",
		"gemini-flash-lite-latest",
	}
}

// DefaultGroqModels returns the clean cold-start fallback cascade for Groq.
func DefaultGroqModels() []string {
	return []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"}
}

// DefaultMistralModels returns the clean cold-start fallback cascade for Mistral.
func DefaultMistralModels() []string {
	return []string{"mistral-large-latest", "mistral-medium-latest", "mistral-small-latest"}
}

// AIModelSettings stores ordered per-provider AI model selections.
type AIModelSettings struct {
	Gemini  []string `json:"gemini"`
	Groq    []string `json:"groq"`
	Mistral []string `json:"mistral"`
}

// Settings holds all non-sensitive application settings persisted in settings.json.
// Secrets (API keys) and Google Sheets configuration remain in .env.
type Settings struct {
	LogLevel          string          `json:"log_level"`
	DBPath            string          `json:"db_path"`
	HTMLPath          string          `json:"html_path"`
	PostersDir        string          `json:"posters_dir"`
	ScanFolders       []string        `json:"scan_folders"`
	ExcludedFolders   []string        `json:"excluded_folders"`
	AIModels          AIModelSettings `json:"ai_models"`
	GithubName        string          `json:"github_name"`
	GithubURL         string          `json:"github_url"`
	GithubPageURL     string          `json:"github_page_url"`
	GitHubPagesBranch string          `json:"github_pages_branch"`
}

// legacyFolderSettings decodes deprecated folder keys from older settings.json files
// so they can be migrated transparently into ScanFolders on load.
type legacyFolderSettings struct {
	MediaFolderPath string   `json:"media_folder_path"`
	MediaSources    []string `json:"media_sources"`
}

// SettingsLoadResult reports the outcome of loading or recovering settings.json.
type SettingsLoadResult struct {
	Settings   Settings
	Existed    bool
	Recovered  bool
	BackupPath string
}

// DefaultSettings returns clean cold-start application settings.
func DefaultSettings() Settings {
	return Settings{
		LogLevel:        DefaultLogLevel(),
		DBPath:          DefaultDBPath,
		HTMLPath:        DefaultHTMLPath,
		PostersDir:      DefaultPostersDir,
		ScanFolders:     []string{},
		ExcludedFolders: []string{},
		AIModels: AIModelSettings{
			Gemini:  DefaultGeminiModels(),
			Groq:    DefaultGroqModels(),
			Mistral: DefaultMistralModels(),
		},
		GithubName:        DefaultGithubName,
		GithubURL:         DefaultGithubURL,
		GithubPageURL:     DefaultGithubPageURL,
		GitHubPagesBranch: DefaultGitHubPagesBranch,
	}
}

// Clone returns a deep copy of Settings so callers cannot mutate shared slices.
func (s Settings) Clone() Settings {
	cp := s
	if s.ScanFolders != nil {
		cp.ScanFolders = append([]string{}, s.ScanFolders...)
	}
	if s.ExcludedFolders != nil {
		cp.ExcludedFolders = append([]string{}, s.ExcludedFolders...)
	}
	if s.AIModels.Gemini != nil {
		cp.AIModels.Gemini = append([]string{}, s.AIModels.Gemini...)
	}
	if s.AIModels.Groq != nil {
		cp.AIModels.Groq = append([]string{}, s.AIModels.Groq...)
	}
	if s.AIModels.Mistral != nil {
		cp.AIModels.Mistral = append([]string{}, s.AIModels.Mistral...)
	}
	return cp
}

func normalizeSettings(s *Settings) {
	s.LogLevel = strings.ToLower(strings.TrimSpace(s.LogLevel))
	if s.LogLevel == "" {
		s.LogLevel = DefaultLogLevel()
	}
	s.DBPath = strings.TrimSpace(s.DBPath)
	if s.DBPath == "" {
		s.DBPath = DefaultDBPath
	}
	s.HTMLPath = strings.TrimSpace(s.HTMLPath)
	if s.HTMLPath == "" {
		s.HTMLPath = DefaultHTMLPath
	}
	s.PostersDir = strings.TrimSpace(s.PostersDir)
	if s.PostersDir == "" {
		s.PostersDir = DefaultPostersDir
	}
	s.ScanFolders = cleanFolderList(s.ScanFolders)
	if s.ExcludedFolders == nil {
		s.ExcludedFolders = []string{}
	}
	s.AIModels.Gemini = cleanModelList(s.AIModels.Gemini, DefaultGeminiModels())
	s.AIModels.Groq = cleanModelList(s.AIModels.Groq, DefaultGroqModels())
	s.AIModels.Mistral = cleanModelList(s.AIModels.Mistral, DefaultMistralModels())
	s.GithubName = strings.TrimSpace(s.GithubName)
	s.GithubURL = strings.TrimSpace(s.GithubURL)
	s.GithubPageURL = strings.TrimSpace(s.GithubPageURL)
	s.GitHubPagesBranch = strings.TrimSpace(s.GitHubPagesBranch)
	if s.GitHubPagesBranch == "" {
		s.GitHubPagesBranch = DefaultGitHubPagesBranch
	}
}

func folderDedupKey(path string) string {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

func cleanFolderList(folders []string) []string {
	out := make([]string, 0, len(folders))
	seen := make(map[string]bool, len(folders))
	for _, f := range folders {
		trimmed := strings.TrimSpace(f)
		if trimmed == "" {
			continue
		}
		key := folderDedupKey(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out
}

func mergeUniqueFolderRoots(existing, additions []string) []string {
	combined := make([]string, 0, len(existing)+len(additions))
	combined = append(combined, existing...)
	combined = append(combined, additions...)
	return cleanFolderList(combined)
}

func migrateLegacyFolders(raw []byte, s *Settings) {
	if len(cleanFolderList(s.ScanFolders)) > 0 {
		return
	}
	var legacy legacyFolderSettings
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return
	}
	var migrated []string
	if trimmed := strings.TrimSpace(legacy.MediaFolderPath); trimmed != "" {
		migrated = append(migrated, trimmed)
	}
	for _, src := range legacy.MediaSources {
		if trimmed := strings.TrimSpace(src); trimmed != "" {
			migrated = append(migrated, trimmed)
		}
	}
	if cleaned := cleanFolderList(migrated); len(cleaned) > 0 {
		s.ScanFolders = cleaned
	}
}

func cleanModelList(models, fallback []string) []string {
	out := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return append([]string{}, fallback...)
	}
	return out
}

// ReadSettingsFile loads settings.json if present. Unknown JSON keys are ignored.
// If the file does not exist, it returns DefaultSettings(), existed=false, err=nil.
func ReadSettingsFile(path string) (Settings, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultSettings(), false, nil
		}
		return Settings{}, true, fmt.Errorf("read settings.json: %w", err)
	}
	// Strip optional UTF-8 BOM so externally edited files still decode cleanly.
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Settings{}, true, errors.New("parse settings.json: expected a JSON object")
	}

	s := DefaultSettings()
	s.ScanFolders = nil
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return Settings{}, true, fmt.Errorf("parse settings.json: %w", err)
	}
	migrateLegacyFolders(trimmed, &s)
	normalizeSettings(&s)
	return s, true, nil
}

// LoadOrRecoverSettingsFile reads settings.json from path. If the file exists
// but cannot be read or parsed, it is renamed to settings.json.bak, a fresh
// settings.json with clean defaults is written atomically, a WARN is logged,
// and Recovered=true is returned.
func LoadOrRecoverSettingsFile(path string) (SettingsLoadResult, error) {
	s, existed, err := ReadSettingsFile(path)
	if err == nil {
		return SettingsLoadResult{Settings: s, Existed: existed}, nil
	}
	if !existed {
		return SettingsLoadResult{}, err
	}

	bakPath := path + ".bak"
	if backupErr := backupCorruptedSettingsFile(path, bakPath); backupErr != nil {
		return SettingsLoadResult{}, fmt.Errorf("recover corrupted settings.json (%w): backup failed: %v", err, backupErr)
	}

	fresh := DefaultSettings()
	if writeErr := WriteSettingsFile(path, fresh); writeErr != nil {
		return SettingsLoadResult{}, fmt.Errorf("recover corrupted settings.json (%w): write defaults failed: %v", err, writeErr)
	}

	slog.Warn("settings_corrupted_recovered",
		slog.String("path", path),
		slog.String("backup_path", bakPath),
		slog.Any("error", err),
	)
	return SettingsLoadResult{
		Settings:   fresh,
		Existed:    true,
		Recovered:  true,
		BackupPath: bakPath,
	}, nil
}

func backupCorruptedSettingsFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else {
		// Retry once after removing a stale backup (e.g. if an existing .bak
		// prevented direct rename on Windows).
		if rmErr := os.Remove(dst); rmErr == nil {
			if retryErr := os.Rename(src, dst); retryErr == nil {
				return nil
			}
		}
		return err
	}
}

// ValidateLogLevel reports whether level is an accepted log_level value.
func ValidateLogLevel(level string) bool {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "auto", "debug", "info", "warn", "error":
		return true
	default:
		return false
	}
}

// FormatSettingsJSON normalizes and encodes s as pretty-printed UTF-8 JSON (LF, no BOM).
func FormatSettingsJSON(s Settings) (string, error) {
	cp := s.Clone()
	normalizeSettings(&cp)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cp); err != nil {
		return "", fmt.Errorf("encode settings.json: %w", err)
	}
	return buf.String(), nil
}

// ParseAndValidateSettingsJSON strictly validates raw JSON text for settings.json
// and returns normalized Settings on success or a user-readable Ukrainian error.
func ParseAndValidateSettingsJSON(raw, baseDir string) (Settings, error) {
	if len(raw) > 1024*1024 || !utf8.ValidString(raw) || strings.ContainsRune(raw, '\x00') {
		return Settings{}, errors.New("Некоректний вміст settings.json (очікується UTF-8 текст до 1 МБ).")
	}
	cleaned := strings.ReplaceAll(raw, "\r\n", "\n")
	cleaned = strings.ReplaceAll(cleaned, "\r", "\n")
	cleaned = strings.TrimPrefix(cleaned, "\ufeff")
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return Settings{}, errors.New("Файл settings.json не може бути порожнім. Очікується JSON-об’єкт.")
	}
	if trimmed[0] != '{' {
		return Settings{}, errors.New("Коренем settings.json має бути JSON-об’єкт ({...}).")
	}

	s := DefaultSettings()
	s.ScanFolders = nil

	dec := json.NewDecoder(strings.NewReader(trimmed))
	if err := dec.Decode(&s); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			if typeErr.Field != "" {
				return Settings{}, fmt.Errorf("Некоректний тип поля %q у settings.json.", typeErr.Field)
			}
			return Settings{}, errors.New("Некоректний тип значення у settings.json.")
		}
		var syntaxErr *json.SyntaxError
		if errors.As(err, &syntaxErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return Settings{}, fmt.Errorf("Некоректний синтаксис JSON у settings.json: %v", err)
		}
		return Settings{}, fmt.Errorf("Не вдалося розібрати settings.json: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Settings{}, errors.New("Некоректний синтаксис JSON: зайві дані після кореневого об’єкта.")
	}

	var topLevel map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &topLevel); err == nil {
		if rawAI, ok := topLevel["ai_models"]; ok && string(bytes.TrimSpace(rawAI)) == "null" {
			return Settings{}, errors.New("Некоректний тип поля \"ai_models\" у settings.json: очікується об’єкт.")
		}
	}

	if !ValidateLogLevel(s.LogLevel) {
		return Settings{}, fmt.Errorf("Непідтримуване значення log_level: %q. Допустимі значення: auto, debug, info, warn, error.", strings.TrimSpace(s.LogLevel))
	}

	migrateLegacyFolders([]byte(trimmed), &s)
	normalizeSettings(&s)

	if baseDir != "" {
		if _, err := internalPathValue(baseDir, "db_path", s.DBPath, DefaultDBPath); err != nil {
			return Settings{}, errors.New("Поле \"db_path\" має вказувати на файл усередині каталогу програми.")
		}
		if _, err := internalPathValue(baseDir, "html_path", s.HTMLPath, DefaultHTMLPath); err != nil {
			return Settings{}, errors.New("Поле \"html_path\" має вказувати на файл усередині каталогу програми.")
		}
		if _, err := internalPathValue(baseDir, "posters_dir", s.PostersDir, DefaultPostersDir); err != nil {
			return Settings{}, errors.New("Поле \"posters_dir\" має вказувати на папку всередині каталогу програми.")
		}
	}

	return s, nil
}

// WriteSettingsFile persists settings atomically as pretty-printed UTF-8 JSON (LF, no BOM).
func WriteSettingsFile(path string, s Settings) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("settings path is empty")
	}
	formatted, err := FormatSettingsJSON(s)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create settings directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".settings-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp settings file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	perm := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp settings file: %w", err)
	}
	if _, err := tmp.WriteString(formatted); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp settings file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp settings file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp settings file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace settings.json: %w", err)
	}
	cleanup = false
	return nil
}

// SettingsStore provides thread-safe read and atomic write access to settings.json.
type SettingsStore struct {
	mu      sync.RWMutex
	path    string
	current Settings
}

// NewSettingsStore wraps an in-memory Settings snapshot bound to path.
func NewSettingsStore(path string, initial Settings) *SettingsStore {
	cp := initial.Clone()
	normalizeSettings(&cp)
	return &SettingsStore{
		path:    path,
		current: cp,
	}
}

// LoadSettingsStore reads settings.json from path into a new thread-safe store.
func LoadSettingsStore(path string) (*SettingsStore, bool, error) {
	s, existed, err := ReadSettingsFile(path)
	if err != nil {
		return nil, existed, err
	}
	return NewSettingsStore(path, s), existed, nil
}

// LoadOrRecoverSettingsStore loads settings.json into a thread-safe store,
// recovering a corrupted file to settings.json.bak with clean defaults.
func LoadOrRecoverSettingsStore(path string) (*SettingsStore, SettingsLoadResult, error) {
	res, err := LoadOrRecoverSettingsFile(path)
	if err != nil {
		return nil, SettingsLoadResult{}, err
	}
	return NewSettingsStore(path, res.Settings), res, nil
}

// Path returns the bound settings.json file path.
func (s *SettingsStore) Path() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.path
}

// Get returns a thread-safe deep copy of the current settings.
func (s *SettingsStore) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current.Clone()
}

// Save atomically writes next to disk and updates the in-memory snapshot only on success.
func (s *SettingsStore) Save(next Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := next.Clone()
	normalizeSettings(&cp)
	if err := WriteSettingsFile(s.path, cp); err != nil {
		return err
	}
	s.current = cp
	return nil
}

// Update clones the current settings, applies fn, atomically persists the result,
// and updates the in-memory snapshot only when both fn and persistence succeed.
func (s *SettingsStore) Update(fn func(*Settings) error) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.current.Clone()
	if err := fn(&next); err != nil {
		return Settings{}, err
	}
	normalizeSettings(&next)
	if err := WriteSettingsFile(s.path, next); err != nil {
		return Settings{}, err
	}
	s.current = next
	return next.Clone(), nil
}

// Reload refreshes the in-memory snapshot from disk.
func (s *SettingsStore) Reload() (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	loaded, _, err := ReadSettingsFile(s.path)
	if err != nil {
		return Settings{}, err
	}
	s.current = loaded
	return loaded.Clone(), nil
}
