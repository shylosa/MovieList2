package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goRuntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/sync/singleflight"
	"google.golang.org/genai"

	"movielist-app/internal/ai"
	"movielist-app/internal/config"
	"movielist-app/internal/scanner"
	"movielist-app/internal/sheets"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
	"movielist-app/internal/version"
	"movielist-app/internal/web"

	"github.com/google/uuid"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type App struct {
	ctx                        context.Context
	lifecycleMutex             sync.Mutex
	lifecycleParent            context.Context
	lifecycleCtx               context.Context
	lifecycleCancel            context.CancelFunc
	startupDone                chan struct{}
	startupStarted             bool
	startupClosed              bool
	closing                    bool
	cfg                        *config.Config
	cfgMu                      sync.RWMutex
	settingsMu                 sync.Mutex
	settingsStore              *config.SettingsStore
	startupNotice              *StartupNotice
	db                         *storage.DB
	tmdbClient                 *tmdb.Client
	aiClient                   *ai.Client
	aiModelsCache              []string
	discoveredMistralModels    []string
	discoveredGroqModels       []string
	discoveredAIModels         []string
	aiModelsHTTPClient         *http.Client
	modelsMutex                sync.RWMutex
	configFileMutex            sync.Mutex
	modelsGroup                singleflight.Group
	scanCancel                 context.CancelFunc
	isScanning                 bool
	scanClosing                bool
	scanMutex                  sync.Mutex
	githubSyncCancel           context.CancelFunc
	githubSyncClosing          bool
	githubSyncMutex            sync.Mutex
	isCloudSyncing             bool
	cloudSyncMutex             sync.Mutex
	cloudSyncRunner            func(context.Context, *config.Config, []storage.Movie) error
	confirmMutex               sync.RWMutex
	confirmCtx                 context.Context
	confirmCancel              context.CancelFunc
	confirmClosing             bool
	wg                         sync.WaitGroup
	gitRunner                  func(context.Context, string, string, ...string) ([]byte, error)
	eventEmitter               func(context.Context, string, ...interface{})
	diskFileScanner            func(context.Context) ([]string, error)
	candidateTranslationRunner func(context.Context, []string, map[string]int)
	repairMutex                sync.Mutex
	repairCancel               context.CancelFunc
	repairClosing              bool
	repairDetailsFetcher       func(context.Context, tmdb.MediaType, int) (*tmdb.MovieInfo, error)
	repairTranslator           func(context.Context, []ai.BulkTranslateItem) ([]ai.BulkTranslateItem, error)
}

type AIModelCatalog struct {
	Current   []string `json:"current"`
	Available []string `json:"available"`
}

var (
	reTMDBURL                = regexp.MustCompile(`themoviedb\.org/(movie|tv)/(\d+)`)
	reTMDBOpenPath           = regexp.MustCompile(`^/(movie|tv)/([0-9]+)$`)
	reTMDBID                 = regexp.MustCompile(`^\d{5,}$`) // TMDB IDs: мін. 5 цифр, щоб не сплутати з роком
	reIMDBHint               = regexp.MustCompile(`(?i)(?:imdb\.com/title/)?(tt\d{7,10})`)
	candidateWeakEpisodeRE   = regexp.MustCompile(`(?:^|\s)\d{1,3}(?:$|\s)`)
	candidateSpaceRE         = regexp.MustCompile(`\s{2,}`)
	manualStandaloneYearRE   = regexp.MustCompile(`^\s*[\(\[]?\s*(\d{4})\s*[\)\]]?\s*$`)
	manualDelimitedYearRE    = regexp.MustCompile(`^(.*?)(?:\s*(?:[,;/]\s*|\s+[-–—]\s*)[\(\[]?(\d{4})[\)\]]?|\s*[\(\[](\d{4})[\)\]])\s*[,;/\-–—]*\s*$`)
	manualBareTrailingYearRE = regexp.MustCompile(`^(.*?)\s+(\d{4})\s*$`)
)

func NewApp() *App {
	return &App{
		aiModelsHTTPClient: &http.Client{Timeout: 15 * time.Second},
		gitRunner:          runPagesGit,
		eventEmitter:       wailsRuntime.EventsEmit,
	}
}

func (a *App) prepareStartup() {
	a.lifecycleMutex.Lock()
	defer a.lifecycleMutex.Unlock()
	if a.startupDone == nil {
		a.startupDone = make(chan struct{})
	}
}

func (a *App) closeStartupDoneLocked() {
	if a.startupDone != nil && !a.startupClosed {
		a.startupClosed = true
		close(a.startupDone)
	}
}

func (a *App) waitStartup() {
	a.lifecycleMutex.Lock()
	done := a.startupDone
	a.lifecycleMutex.Unlock()
	if done != nil {
		<-done
	}
}

func (a *App) lifecycleContextLocked() context.Context {
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	if a.lifecycleCtx == nil {
		a.lifecycleCtx, a.lifecycleCancel = context.WithCancel(parent)
		a.lifecycleParent = parent
	}
	return a.lifecycleCtx
}

func (a *App) operationContextLocked() (context.Context, context.CancelFunc) {
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	lCtx := a.lifecycleContextLocked()
	if a.lifecycleParent == parent {
		return context.WithCancel(lCtx)
	}
	// Tests may replace a.ctx directly after initialization; honor both the
	// replaced context and shutdown cancellation of a.lifecycleCtx.
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(lCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// lifecycleContext returns the app-wide cancellable lifecycle context (never nil).
func (a *App) lifecycleContext() context.Context {
	a.lifecycleMutex.Lock()
	defer a.lifecycleMutex.Unlock()
	return a.lifecycleContextLocked()
}

// wailsContext returns the raw Wails runtime context when available.
func (a *App) wailsContext() context.Context {
	a.lifecycleMutex.Lock()
	defer a.lifecycleMutex.Unlock()
	return a.ctx
}

// beginOperation waits for startup completion, rejects calls during shutdown,
// tracks the call in a.wg, and returns a lifecycle-bound context with its cleanup func.
func (a *App) beginOperation() (context.Context, func(), error) {
	a.waitStartup()
	a.lifecycleMutex.Lock()
	if a.closing {
		a.lifecycleMutex.Unlock()
		return nil, nil, context.Canceled
	}
	ctx, cancel := a.operationContextLocked()
	if err := ctx.Err(); err != nil {
		a.lifecycleMutex.Unlock()
		cancel()
		return nil, nil, err
	}
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	return ctx, func() {
		cancel()
		a.wg.Done()
	}, nil
}

// beginLifecycleGoroutine registers an internal background goroutine on a.wg
// using the app lifecycle context so it survives STOP but cancels on shutdown.
func (a *App) beginLifecycleGoroutine() (context.Context, func(), error) {
	a.lifecycleMutex.Lock()
	if a.closing {
		a.lifecycleMutex.Unlock()
		return nil, nil, context.Canceled
	}
	ctx, cancel := a.operationContextLocked()
	if err := ctx.Err(); err != nil {
		a.lifecycleMutex.Unlock()
		cancel()
		return nil, nil, err
	}
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	return ctx, func() {
		cancel()
		a.wg.Done()
	}, nil
}

func (a *App) focusWindow() {
	a.waitStartup()
	a.lifecycleMutex.Lock()
	if a.closing || a.ctx == nil {
		a.lifecycleMutex.Unlock()
		return
	}
	ctx := a.ctx
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	defer a.wg.Done()
	wailsRuntime.WindowUnminimise(ctx)
	wailsRuntime.WindowShow(ctx)
}

// configSnapshot returns a shallow struct copy with cloned mutable slice fields under cfgMu.
func (a *App) configSnapshot() *config.Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	if a.cfg == nil {
		return nil
	}
	cp := *a.cfg
	if a.cfg.MediaFolders != nil {
		cp.MediaFolders = append([]string{}, a.cfg.MediaFolders...)
	}
	if a.cfg.MediaSources != nil {
		cp.MediaSources = append([]string{}, a.cfg.MediaSources...)
	}
	if a.cfg.ExcludeFolders != nil {
		cp.ExcludeFolders = append([]string{}, a.cfg.ExcludeFolders...)
	}
	if a.cfg.GeminiModels != nil {
		cp.GeminiModels = append([]string{}, a.cfg.GeminiModels...)
	}
	if a.cfg.GroqModels != nil {
		cp.GroqModels = append([]string{}, a.cfg.GroqModels...)
	}
	if a.cfg.MistralModels != nil {
		cp.MistralModels = append([]string{}, a.cfg.MistralModels...)
	}
	return &cp
}

func (a *App) resolveMediaPath(filename string) string {
	cfg := a.configSnapshot()
	if cfg == nil {
		return filename
	}
	return cfg.ResolveMediaPath(filename)
}

func (a *App) enrichMovieDisplayFields(m *storage.Movie) {
	a.enrichMovieDisplayFieldsWithConfig(a.configSnapshot(), m)
}

func (a *App) enrichMovieDisplayFieldsWithConfig(cfg *config.Config, m *storage.Movie) {
	if m == nil {
		return
	}
	m.FileLabel = utils.DisplayFileLabel(m.Filename)
	if cfg != nil {
		m.FilePath = cfg.ResolveMediaPath(m.Filename)
	} else {
		m.FilePath = m.Filename
	}
}

func (a *App) emitEvent(ctx context.Context, name string, data ...interface{}) {
	a.confirmMutex.RLock()
	defer a.confirmMutex.RUnlock()
	if !a.confirmClosing && a.eventEmitter != nil && ctx != nil {
		a.eventEmitter(ctx, name, data...)
	}
}

func (a *App) getDiskFiles(ctx context.Context) ([]string, map[string]scanner.FolderEvidence, []scanner.SourceResult, error) {
	cfg := a.configSnapshot()
	if a.diskFileScanner != nil {
		paths, err := a.diskFileScanner(ctx)
		var sources []scanner.SourceResult
		if cfg != nil {
			for _, root := range cfg.ScanRoots() {
				source := scanner.SourceResult{Root: root, State: scanner.SourceNotStarted}
				switch {
				case ctx.Err() != nil:
					source.State = scanner.SourceCancelled
				case err == nil:
					source.State = scanner.SourceEmpty
					for _, path := range paths {
						if config.PathWithin(root, path) {
							source.State = scanner.SourceNonempty
							source.Files++
							source.VideoCount++
						}
					}
				}
				sources = append(sources, source)
			}
		}
		return paths, nil, sources, err
	}
	return scanner.NewScanner(cfg).GetDiskSnapshot(ctx)
}

func (a *App) startup(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	a.lifecycleMutex.Lock()
	if a.startupDone == nil {
		a.startupDone = make(chan struct{})
	}
	if a.closing {
		a.closeStartupDoneLocked()
		a.lifecycleMutex.Unlock()
		return
	}
	a.startupStarted = true
	a.ctx = ctx
	a.lifecycleParent = ctx
	a.lifecycleCtx, a.lifecycleCancel = context.WithCancel(ctx)
	lCtx := a.lifecycleCtx
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	defer func() {
		a.lifecycleMutex.Lock()
		a.closeStartupDoneLocked()
		a.lifecycleMutex.Unlock()
		a.wg.Done()
	}()

	slog.Info("app_started", slog.String("version", version.Current))

	cfg := a.configSnapshot()
	if _, err := os.Stat(cfg.DBPath); errors.Is(err, os.ErrNotExist) {
		slog.Info("db_initializing", slog.String("path", cfg.DBPath))
	}
	var err error
	a.db, err = storage.New(cfg.DBPath)
	if err != nil {
		slog.Error("db_critical_error", slog.String("path", cfg.DBPath), slog.Any("error", err))
		utils.CloseLogger()
		os.Exit(1)
	}
	if err := a.db.InitSchema(lCtx); err != nil {
		if lCtx.Err() != nil {
			return
		}
		slog.Error("db_schema_init_error", slog.String("path", cfg.DBPath), slog.Any("error", err))
		utils.CloseLogger()
		os.Exit(1)
	}
	a.initSettings(lCtx)
	cfg = a.configSnapshot()
	a.tmdbClient = tmdb.NewClient(cfg)
	a.aiClient = ai.NewClient(cfg)
	if lCtx.Err() != nil {
		return
	}
	if err := a.auditDuplicateMovieIdentities(lCtx); err != nil && lCtx.Err() == nil {
		slog.Warn("duplicate_identity_audit_failed", slog.Any("error", err))
	}
}

func (a *App) shutdown(ctx context.Context) {
	a.lifecycleMutex.Lock()
	a.closing = true
	lifecycleCancel := a.lifecycleCancel
	if !a.startupStarted {
		a.closeStartupDoneLocked()
	}
	a.lifecycleMutex.Unlock()
	if lifecycleCancel != nil {
		lifecycleCancel()
	}

	a.confirmMutex.Lock()
	a.confirmClosing = true
	if a.confirmCancel != nil {
		a.confirmCancel()
	}
	a.confirmMutex.Unlock()
	slog.Info("app_closed")
	a.repairMutex.Lock()
	a.repairClosing = true
	if a.repairCancel != nil {
		a.repairCancel()
	}
	a.repairMutex.Unlock()
	a.githubSyncMutex.Lock()
	a.githubSyncClosing = true
	if a.githubSyncCancel != nil {
		a.githubSyncCancel()
	}
	a.githubSyncMutex.Unlock()
	a.scanMutex.Lock()
	a.scanClosing = true
	a.scanMutex.Unlock()
	a.cancelScan() // Cancel active scan operations before waiting.
	a.wg.Wait()    // Wait for graceful completion of all registered operations.
	if a.aiModelsHTTPClient != nil {
		a.aiModelsHTTPClient.CloseIdleConnections()
	}
	if a.aiClient != nil {
		a.aiClient.Close()
	}
	if a.tmdbClient != nil {
		a.tmdbClient.Close()
	}
	if a.db != nil {
		a.db.Close()
	}
}

func (a *App) logFront(msg string) {
	ctx := a.wailsContext()
	if ctx == nil {
		slog.Debug("log_front_fallback")
		return
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Warn("log_front_emit_panic", slog.Any("panic", r))
				slog.Debug("log_front_fallback")
			}
		}()
		a.emitEvent(ctx, "log-message", msg)
	}()
}

func (a *App) cancelScan() bool {
	a.scanMutex.Lock()
	cancel := a.scanCancel
	a.scanCancel = nil
	a.scanMutex.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

// ── Публічні методи інтерфейсу ──────────────────────────────────────────────

func (a *App) GetMovies() ([]storage.Movie, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return nil, err
	}
	defer release()
	if a.db == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	movies, err := a.db.GetAllMovies(ctx)
	if err != nil {
		return nil, err
	}
	if movies == nil {
		return []storage.Movie{}, nil
	}
	cfg := a.configSnapshot()
	for i := range movies {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a.enrichMovieDisplayFieldsWithConfig(cfg, &movies[i])
	}
	return movies, nil
}

func (a *App) GetStats() map[string]interface{} {
	ctx, release, err := a.beginOperation()
	if err != nil || a.db == nil {
		return map[string]interface{}{"total": 0, "unrec": 0, "last": "Помилка"}
	}
	defer release()
	total, unrec, suspicious, err := a.db.GetStatsCounts(ctx)
	if err != nil {
		return map[string]interface{}{"total": 0, "unrec": 0, "last": "Помилка"}
	}

	lastScan := "Ніколи"
	if val := a.db.GetState(ctx, "last_scan_at"); val != "" {
		lastScan = val
	}
	return map[string]interface{}{
		"total":      total,
		"unrec":      unrec,
		"suspicious": suspicious,
		"last":       lastScan,
	}
}

func (a *App) GetAppVersion() string {
	return version.Current
}

func (a *App) DeleteMovie(filename string) error {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return err
	}
	defer release()
	if a.db == nil {
		return fmt.Errorf("database unavailable")
	}
	cfg := a.configSnapshot()
	m, err := a.db.DeleteMovieWithPoster(ctx, cfg, filename)
	if err != nil {
		a.logFront(fmt.Sprintf("❌ Помилка видалення %s: %v", utils.DisplayFileLabel(filename), err))
		return err
	}
	logger := utils.LoggerWithTrace(utils.EnsureTrace(ctx))
	oldID := 0
	if m != nil {
		oldID = m.TmdbID
	}
	logger.Debug("catalog_record_deleted", slog.String("file", filename), slog.Int("previous_tmdb_id", oldID))

	a.logFront(fmt.Sprintf("🗑 Видалено: %s", utils.DisplayFileLabel(filename)))
	return nil
}

func (a *App) OpenURL(raw string) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return
	}
	defer release()
	if validTMDBOpenURL(raw) {
		wailsRuntime.BrowserOpenURL(ctx, raw)
	}
}

func validTMDBOpenURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" ||
		u.RawPath != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return false
	}
	if !strings.EqualFold(u.Host, "www.themoviedb.org") && !strings.EqualFold(u.Host, "themoviedb.org") {
		return false
	}
	match := reTMDBOpenPath.FindStringSubmatch(u.Path)
	if match == nil {
		return false
	}
	id, err := strconv.Atoi(match[2])
	return err == nil && id > 0
}

func (a *App) OpenLogs() {
	_, release, err := a.beginOperation()
	if err != nil {
		return
	}
	defer release()
	cfg := a.configSnapshot()
	if cfg == nil {
		return
	}
	path := config.LogsDir(cfg.BaseDir)
	if err := os.MkdirAll(path, 0755); err != nil {
		slog.Warn("logs_dir_create_failed", slog.Any("error", err))
	}
	a.openInExplorer(path)
}
func (a *App) SelectMediaFolder() (string, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return "", err
	}
	defer release()
	path, err := wailsRuntime.OpenDirectoryDialog(ctx, wailsRuntime.OpenDialogOptions{
		Title: "Виберіть папку з медіафайлами",
	})
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", nil
	}
	return a.setMediaFolderWithContext(ctx, path)
}

func (a *App) setMediaFolder(path string) (string, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return "", err
	}
	defer release()
	return a.setMediaFolderWithContext(ctx, path)
}

func (a *App) setMediaFolderWithContext(ctx context.Context, path string) (string, error) {
	a.scanMutex.Lock()
	defer a.scanMutex.Unlock()
	if a.isScanning {
		return "", fmt.Errorf("cannot change media folder while scanning")
	}
	path = filepath.Clean(path)
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("selected media folder: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("selected media path is not a directory")
	}
	a.cfgMu.RLock()
	prevRoot := ""
	var prevFolders, sources []string
	if a.cfg != nil {
		prevRoot = a.cfg.MediaFolderPath
		prevFolders = append([]string(nil), a.cfg.MediaFolders...)
		sources = append([]string(nil), a.cfg.MediaSources...)
	}
	a.cfgMu.RUnlock()

	anchor := strings.TrimSpace(prevRoot)
	if anchor != "" {
		if abs, err := filepath.Abs(anchor); err == nil {
			anchor = abs
		} else {
			anchor = filepath.Clean(anchor)
		}
	}
	if anchor == "" {
		anchor = path
	}
	appendUniqueRoot := func(list []string, root string) []string {
		root = strings.TrimSpace(root)
		if root == "" {
			return list
		}
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		} else {
			root = filepath.Clean(root)
		}
		for _, old := range list {
			if strings.EqualFold(filepath.Clean(old), root) {
				return list
			}
		}
		return append(list, root)
	}
	sources = appendUniqueRoot(sources, anchor)
	for _, oldFolder := range prevFolders {
		sources = appendUniqueRoot(sources, oldFolder)
	}
	sources = appendUniqueRoot(sources, path)

	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := a.updateSettings(func(s *config.Settings) error {
		s.ScanFolders = []string{path}
		return nil
	}); err != nil {
		return "", fmt.Errorf("save selected media folder: %w", err)
	}
	a.cfgMu.Lock()
	if a.cfg != nil {
		a.cfg.MediaFolderPath = anchor
		a.cfg.MediaSources = sources
	}
	a.cfgMu.Unlock()
	if a.tmdbClient != nil {
		a.tmdbClient.SetMediaRoots(anchor, append([]string{path}, sources...))
	}
	slog.Info("media_folder_selected", slog.String("path", path))
	return path, nil
}
func (a *App) OpenSheet() {
	a.OpenGoogleSheet()
}

func (a *App) OpenGoogleSheet() {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return
	}
	defer release()
	cfg := a.configSnapshot()
	if cfg == nil || cfg.GoogleSheetURL == "" {
		a.logFront("❌ URL таблиці не вказано у конфігурації")
		return
	}
	a.logFront("🌐 Відкриваю Google Таблицю...")
	wailsRuntime.BrowserOpenURL(ctx, cfg.GoogleSheetURL)
}

func (a *App) OpenGitHubRepo() {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return
	}
	defer release()
	cfg := a.configSnapshot()
	if cfg == nil || cfg.GithubURL == "" {
		a.logFront("❌ URL репозиторію не вказано у конфігурації")
		return
	}
	a.logFront("🌐 Відкриваю GitHub Repository...")
	wailsRuntime.BrowserOpenURL(ctx, cfg.GithubURL)
}

func (a *App) OpenGitHubPage() {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return
	}
	defer release()
	cfg := a.configSnapshot()
	if cfg == nil || cfg.GithubPageURL == "" {
		a.logFront("❌ URL сторінки проєкту не вказано у конфігурації")
		return
	}
	a.logFront("🌐 Відкриваю GitHub Pages...")
	wailsRuntime.BrowserOpenURL(ctx, cfg.GithubPageURL)
}

func (a *App) OpenShowcase() {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return
	}
	defer release()
	if a.db == nil {
		a.logFront("❌ База даних недоступна")
		return
	}
	a.logFront("🎬 Підготовка вітрини...")
	movies, err := a.db.GetAllMovies(ctx)
	if err != nil {
		slog.Warn("get_movies_for_showcase_failed", slog.Any("error", err))
		a.logFront("❌ Помилка читання БД: " + err.Error())
		return
	}
	cfg := a.configSnapshot()
	if cfg == nil {
		return
	}
	if err := web.Generate(cfg, movies, false); err != nil {
		a.logFront(fmt.Sprintf("❌ Помилка генерації вітрини: %v", err))
		return
	}
	a.openInExplorer(cfg.HTMLPath)
	a.logFront("✅ Вітрину відкрито!")
}

func (a *App) SyncToCloud() {
	opCtx, release, err := a.beginOperation()
	if err != nil {
		return
	}
	defer release()

	a.cloudSyncMutex.Lock()
	if a.isCloudSyncing {
		a.cloudSyncMutex.Unlock()
		a.logFront("⚠️ Синхронізація з хмарою вже йде. Ігнорую повторний виклик.")
		return
	}
	a.isCloudSyncing = true
	a.cloudSyncMutex.Unlock()

	defer func() {
		a.cloudSyncMutex.Lock()
		a.isCloudSyncing = false
		a.cloudSyncMutex.Unlock()
	}()

	ctx, cancel := context.WithTimeout(opCtx, 2*time.Minute)
	defer cancel()

	if a.db == nil {
		a.logFront("❌ База даних недоступна")
		return
	}
	a.logFront("🚀 Підготовка до синхронізації...")
	movies, err := a.db.GetAllMovies(ctx)
	if err != nil {
		a.logFront("❌ Помилка читання БД: " + err.Error())
		return
	}
	if len(movies) == 0 {
		a.logFront("⚠️ База порожня, нічого відправляти.")
		return
	}
	cfg := a.configSnapshot()
	if cfg == nil {
		return
	}
	if a.cloudSyncRunner != nil {
		a.logFront(fmt.Sprintf("📦 Відправка %d записів...", len(movies)))
		if err = a.cloudSyncRunner(ctx, cfg, movies); err != nil {
			a.logFront("❌ Збій синхронізації: " + err.Error())
		} else {
			a.logFront("✅ Хмарна таблиця оновлена!")
		}
		return
	}
	sheetsClient, err := sheets.NewClient(ctx, cfg)
	if err != nil {
		a.logFront("❌ Помилка підключення до Google Sheets: " + err.Error())
		return
	}
	a.logFront(fmt.Sprintf("📦 Відправка %d записів...", len(movies)))
	if err = sheetsClient.SyncMovies(ctx, movies); err != nil {
		a.logFront("❌ Збій синхронізації: " + err.Error())
	} else {
		a.logFront("✅ Хмарна таблиця оновлена!")
	}
}

func (a *App) SyncToGitHub() {
	a.waitStartup()
	a.githubSyncMutex.Lock()
	if a.githubSyncClosing {
		a.githubSyncMutex.Unlock()
		return
	}
	if a.githubSyncCancel != nil {
		a.githubSyncMutex.Unlock()
		a.logFront("⚠️ Синхронізація GitHub вже йде. Ігнорую повторний виклик.")
		return
	}
	a.lifecycleMutex.Lock()
	if a.closing {
		a.lifecycleMutex.Unlock()
		a.githubSyncMutex.Unlock()
		return
	}
	opCtx, opCancel := a.operationContextLocked()
	if opCtx.Err() != nil {
		a.lifecycleMutex.Unlock()
		a.githubSyncMutex.Unlock()
		opCancel()
		return
	}
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	ctx, timeoutCancel := context.WithTimeout(opCtx, 5*time.Minute)
	cancel := func() {
		timeoutCancel()
		opCancel()
	}
	a.githubSyncCancel = cancel
	a.githubSyncMutex.Unlock()
	go func() {
		defer a.wg.Done()
		defer func() {
			a.githubSyncMutex.Lock()
			cancel()
			a.githubSyncCancel = nil
			a.githubSyncMutex.Unlock()
		}()

		emitFinished := func(success bool, msg string) {
			a.emitEvent(a.wailsContext(), "github-sync-finished", map[string]interface{}{
				"success": success,
				"message": msg,
			})
		}

		a.emitEvent(a.wailsContext(), "github-sync-started")
		a.logFront("📱 Підготовка мобільної вітрини для GitHub Pages...")
		success, msg := a.syncToGitHub(ctx)
		emitFinished(success, msg)
	}()
}

// GetAIModels is the exported Wails method (no context param).
// It delegates to fetchAIModels using the lifecycle context and ensures
// any error is recorded in the logs for observability.
func (a *App) GetAIModels() ([]string, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return nil, err
	}
	defer release()
	names, err := a.fetchAIModels(utils.WithOperation(ctx, "gemini_model_catalog"))
	if err != nil {
		slog.Error("get_ai_models_error", slog.Any("error", err))
	}
	return names, err
}

// GetAIModelCatalog refreshes Gemini's model list and returns configured models
// separately from every compatible model reported by the API.
func (a *App) GetAIModelCatalog() (AIModelCatalog, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return AIModelCatalog{}, err
	}
	defer release()
	return a.getAIModelCatalog(utils.WithOperation(ctx, "gemini_model_catalog"))
}

func (a *App) getAIModelCatalog(ctx context.Context) (AIModelCatalog, error) {
	if ctx == nil {
		ctx = a.lifecycleContext()
	}
	current := a.configuredGeminiModelsWith(ctx)
	cfg := a.configSnapshot()
	if cfg == nil || cfg.GeminiAPIKey == "" {
		return AIModelCatalog{Current: current}, fmt.Errorf("GEMINI_API_KEY not configured")
	}
	if err := ctx.Err(); err != nil {
		return AIModelCatalog{Current: current}, err
	}
	apiKey := cfg.GeminiAPIKey
	resCh := a.modelsGroup.DoChan("gemini_catalog", func() (interface{}, error) {
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		client := a.aiModelsHTTPClient
		if client == nil {
			client = &http.Client{Timeout: 15 * time.Second}
		}
		genClient, err := genai.NewClient(reqCtx, &genai.ClientConfig{APIKey: apiKey, Backend: genai.BackendGeminiAPI, HTTPClient: utils.ObserveHTTP(client, "gemini", "model_catalog")})
		if err != nil {
			if reqCtx.Err() != nil {
				return nil, reqCtx.Err()
			}
			return nil, fmt.Errorf("Gemini catalog initialization failed")
		}
		available := []string{}
		filteredOut := []string{}
		total := 0
		for model, listErr := range genClient.Models.All(reqCtx) {
			if err := reqCtx.Err(); err != nil {
				return nil, err
			}
			if listErr != nil {
				return nil, fmt.Errorf("Gemini catalog request failed")
			}
			total++
			name := strings.TrimPrefix(model.Name, "models/")
			if isUsableGeminiModel(name, model.SupportedActions) {
				available = append(available, name)
			} else {
				filteredOut = append(filteredOut, name)
			}
		}
		sort.Strings(available)
		logModelCatalogFetched(reqCtx, "gemini", total, available, filteredOut)
		a.modelsMutex.Lock()
		a.discoveredAIModels = append([]string(nil), available...)
		a.modelsMutex.Unlock()
		if a.aiClient != nil {
			a.aiClient.SyncCatalogAvailability("gemini", current, available)
		}
		return available, nil
	})
	select {
	case <-ctx.Done():
		return AIModelCatalog{Current: current}, ctx.Err()
	case res := <-resCh:
		if res.Err != nil {
			return AIModelCatalog{Current: current}, res.Err
		}
		return AIModelCatalog{Current: current, Available: res.Val.([]string)}, nil
	}
}

func (a *App) SetAIModels(names []string) error {
	return a.SetProviderModels("gemini", names)
}

func (a *App) configuredGeminiModels() []string {
	return a.configuredGeminiModelsWith(a.lifecycleContext())
}

func (a *App) configuredGeminiModelsWith(_ context.Context) []string {
	cfg := a.configSnapshot()
	if cfg != nil && len(cfg.GeminiModels) > 0 {
		return append([]string(nil), cfg.GeminiModels...)
	}
	return config.DefaultGeminiModels()
}

// fetchAIModels is the internal implementation that accepts a context.
// Discovery shares the same singleflight request as the settings catalog.
func (a *App) fetchAIModels(ctx context.Context) ([]string, error) {
	if ctx == nil {
		ctx = a.lifecycleContext()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cfg := a.configSnapshot()
	if cfg == nil {
		return nil, fmt.Errorf("no AI API key configured")
	}
	if cfg.GeminiAPIKey == "" {
		if cfg.GroqAPIKey != "" {
			return a.configuredGroqModelsWith(ctx), nil
		}
		if cfg.MistralAPIKey != "" {
			return a.configuredMistralModelsWith(ctx), nil
		}
		return nil, fmt.Errorf("no AI API key configured")
	}
	a.modelsMutex.RLock()
	cached := append([]string(nil), a.aiModelsCache...)
	a.modelsMutex.RUnlock()
	if len(cached) > 0 {
		return cached, nil
	}
	catalog, err := a.getAIModelCatalog(ctx)
	configured := a.configuredGeminiModelsWith(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fallback := []string{}
		for _, name := range configured {
			if ai.IsGeminiTextModelCandidate(name) {
				fallback = append(fallback, name)
			}
		}
		if len(fallback) == 0 {
			return nil, err
		}
		slog.Warn("ai_models_discovery_fallback", slog.Any("error", err))
		return fallback, nil
	}
	discovered := make(map[string]bool)
	for _, name := range catalog.Available {
		discovered[name] = true
	}
	names := selectConfiguredGeminiModels(configured, discovered)
	if len(names) == 0 {
		return nil, fmt.Errorf("no configured Gemini generateContent models are available")
	}
	a.modelsMutex.Lock()
	a.aiModelsCache = append([]string(nil), names...)
	a.modelsMutex.Unlock()
	return names, nil
}

func isUsableGeminiModel(name string, methods []string) bool {
	return ai.IsGeminiTextModelCandidate(name) && slices.Contains(methods, "generateContent")
}

func selectConfiguredGeminiModels(configured []string, discovered map[string]bool) []string {
	if len(configured) == 0 {
		selected := make([]string, 0, len(discovered))
		for name := range discovered {
			selected = append(selected, name)
		}
		sort.Strings(selected)
		return selected
	}
	selected := make([]string, 0, len(configured))
	for _, name := range configured {
		if discovered[strings.TrimPrefix(name, "models/")] {
			selected = append(selected, name)
		} else {
			slog.Warn("gemini_configured_model_unavailable", slog.String("model", name))
		}
	}
	return selected
}

// ── Сканування ───────────────────────────────────────────────────────────────

func (a *App) RunScan() {
	slog.Info("scan_triggered")
	ctx, end := a.beginScanOperation("scan")
	if end == nil {
		a.logFront("Сканування або виправлення вже триває.")
		return
	}

	go func() {
		defer end()
		// ctx і cancel доступні через closure — не створювати повторно

		// 2. Trace ID для всієї сесії сканування
		scanTraceID := uuid.New().String()[:8]
		scanID := utils.NewLogID()
		var counts utils.RequestCounts
		scanCtx := utils.LogScope(utils.ContextWithTrace(ctx, scanTraceID), &counts,
			"scan_id", scanID, "operation_id", scanID, "operation", "scan")
		scanCtx, api, closeAPI := tmdb.WithScanAuthorization(scanCtx)
		defer closeAPI()
		scanStartedAt := time.Now()
		utils.LoggerWithTrace(scanCtx).Info("scan_session_start")
		diskTotal, plannedTotal := 0, 0
		scanOutcome, message := "completed", ""
		catalogCleanup, posterCleanup := "skipped", "skipped"
		var cleanup scanCleanup

		defer func() {
			failure := tmdb.ScanAuthorizationError(scanCtx)
			stoppedByUser := ctx.Err() != nil
			switch {
			case failure != nil:
				scanOutcome = "tmdb_authorization_error"
				reason := "TMDB відхилив авторизацію"
				if failure.Status == http.StatusForbidden {
					reason = "TMDB заборонив доступ"
				}
				message = "Сканування зупинено: " + reason + ". Перевірте API-ключ і права доступу. Раніше збережені дані збережено."
			case stoppedByUser:
				scanOutcome, message = "cancelled", "Сканування перервано користувачем"
			}
			if message == "" {
				if scanOutcome == "completed" {
					message = "Сканування завершено"
					if plannedTotal == 0 {
						message = "Змін не знайдено."
					}
				} else {
					message = "Сканування завершено частково."
				}
			}
			finalization := a.finalizeScanWithStateContext(scanCtx, message, scanOutcome == "completed")
			if failure == nil && finalization.LastScanAt == "cancelled" {
				scanOutcome, stoppedByUser = "cancelled", true
			}
			if scanOutcome == "completed" && finalization.failed() {
				scanOutcome = "degraded"
			}
			cleanup.log(scanCtx, scanOutcome, catalogCleanup, posterCleanup)

			metrics := counts.Snapshot()
			var catalogReview any
			if _, _, suspicious, err := a.db.GetStatsCounts(scanCtx); err == nil {
				catalogReview = suspicious
			}
			if stoppedByUser {
				utils.LoggerWithTrace(scanCtx).Info("scan_cancelled",
					slog.Int64("duration_ms", time.Since(scanStartedAt).Milliseconds()))
			}
			level := slog.LevelInfo
			switch scanOutcome {
			case "disk_error", "storage_error":
				level = slog.LevelError
			case "cleanup_blocked", "degraded", "tmdb_authorization_error":
				level = slog.LevelWarn
			}
			utils.LoggerWithTrace(scanCtx).Log(scanCtx, level, "scan_completed",
				"duration_ms", time.Since(scanStartedAt).Milliseconds(),
				"outcome", scanOutcome, "cancelled", stoppedByUser,
				"disk_total", diskTotal, "planned_total", plannedTotal,
				"recognition_started", metrics["recognition.started"], "recognition_completed", metrics["recognition.completed"],
				"tmdb_accepted", metrics["recognition.tmdb_accepted"], "ai_accepted", metrics["recognition.ai_accepted"],
				"unresolved", metrics["recognition.unresolved"], "needs_review", metrics["recognition.saved_needs_review"],
				"catalog_suspicious", catalogReview, "requests_and_outcomes", metrics,
				"tmdb_api", api.Stats(), "cleanup", catalogCleanup, "poster_cleanup", posterCleanup,
				"recognition_not_started", plannedTotal-metrics["recognition.started"],
				"finalization", finalization,
			)
		}()

		a.emitEvent(a.wailsContext(), "scan-started")

		// Asynchronously refresh discoveredAIModels/aiModelsCache and call
		// RefreshModelAvailability on a.aiClient. Tracked in a.wg on lifecycleCtx
		// so STOP does not abort it while shutdown cancels it immediately.
		if warmupCtx, releaseWarmup, err := a.beginLifecycleGoroutine(); err == nil {
			go func() {
				defer releaseWarmup()
				warmupCtx = utils.WithOperation(warmupCtx, "gemini_model_warmup")
				if _, err := a.fetchAIModels(warmupCtx); err != nil {
					utils.LoggerWithTrace(warmupCtx).Debug("ai_models_warmup_failed", slog.Any("error", err))
				}
			}()
		}

		// Reset Gemini quota lock so recovered quotas are retried in this session.
		// Legacy client snapshots remain available to internal callers. The
		// scan summary uses the isolated scope above.
		if a.tmdbClient != nil {
			a.tmdbClient.ResetRequestMetrics()
		}
		if a.aiClient != nil {
			a.aiClient.ResetQuotaLock()
			a.aiClient.ResetCallMetrics()
		}

		diskStarted := time.Now()
		diskPaths, folderEvidence, sources, diskErr := a.getDiskFiles(scanCtx)
		diskTotal = len(diskPaths)
		utils.LoggerWithTrace(scanCtx).Info("scan_stage_completed", "stage", "disk_walk",
			"duration_ms", time.Since(diskStarted).Milliseconds())

		confirmEpoch := a.db.ConfirmationEpoch()
		catalog, catalogErr := a.db.GetAllMovies(scanCtx)
		cleanup = a.planScanCleanup(sources, diskPaths, catalog)
		if diskErr != nil {
			scanOutcome, message = "disk_error", fmt.Sprintf("❌ Помилка сканування диску: %v", diskErr)
			return
		}
		if catalogErr != nil {
			scanOutcome = "storage_error"
			message = "Не вдалося перевірити бібліотеку. Очищення бібліотеки зупинено для захисту даних."
			utils.LoggerWithTrace(scanCtx).Warn("scan_catalog_read_failed", "error", catalogErr)
			return
		}
		if diskTotal == 0 {
			if len(catalog) > 0 {
				scanOutcome = "cleanup_blocked"
				message = "⚠️ Сканування не знайшло жодного відеофайлу, але в бібліотеці є записи. Очищення бібліотеки зупинено для захисту даних."
				utils.LoggerWithTrace(scanCtx).Warn("empty_scan_cleanup_blocked", "movies_in_db", len(catalog))
				return
			}
			utils.LoggerWithTrace(scanCtx).Info("empty_scan_empty_library")
		}

		housekeepingStarted := time.Now()
		filesToProcess := a.filterUnrecognizedPaths(diskPaths, catalog)
		plannedTotal = len(filesToProcess)
		if err := a.backfillCatalogRatings(scanCtx, catalog, cleanup.skip); err != nil {
			if scanCtx.Err() != nil || tmdb.ScanAuthorizationError(scanCtx) != nil {
				return
			}
			scanOutcome = "degraded"
			utils.LoggerWithTrace(scanCtx).Warn("rating_backfill_failed", "error", err)
		}
		utils.LoggerWithTrace(scanCtx).Info("scan_stage_completed", "stage", "housekeeping",
			"duration_ms", time.Since(housekeepingStarted).Milliseconds())
		var recognition automaticRecognitionResult
		if plannedTotal > 0 {
			a.logFront(fmt.Sprintf("📂 Файлів для обробки: %d", plannedTotal))
			recognition = a.recognizeAutomaticScan(context.WithValue(scanCtx, scanFolderEvidenceKey{}, folderEvidence), filesToProcess)
		}
		if scanCtx.Err() != nil || tmdb.ScanAuthorizationError(scanCtx) != nil {
			return
		}
		a.localizeScan(scanCtx, recognition.translationQueue, cleanup.skip)
		metrics := counts.Snapshot()
		switch {
		case scanCtx.Err() != nil:
			return
		case metrics["recognition.storage_error"] > 0:
			scanOutcome = "storage_error"
		case metrics["recognition.api_error"] > 0 || metrics["recognition.incomplete"] > 0 ||
			metrics["recognition.cancelled"] > 0 || metrics["localization.timeout"] > 0:
			scanOutcome = "degraded"
		}
		if scanOutcome != "completed" {
			return
		}

		// Cleanup is the last destructive stage. An authorization failure or
		// incomplete recognition leaves the pre-scan catalogue intact.
		// Exclude keys confirmed during this scan or with active confirmation sessions.
		deleted, err := a.db.DeleteMissingMovieKeysSince(scanCtx, cleanup.missing, confirmEpoch)
		if err != nil {
			scanOutcome, catalogCleanup = "storage_error", "failed"
			utils.LoggerWithTrace(scanCtx).Warn("clean_missing_movies_failed", "error", err)
			return
		}
		catalogCleanup = "completed"
		for _, key := range deleted {
			cleanup.sources[cleanup.owners[key]].deleted++
		}
		if len(deleted) > 0 {
			utils.LoggerWithTrace(scanCtx).Info("missing_movies_cleaned", "count", len(deleted))
			a.logFront(fmt.Sprintf("🗑 Вичищено з бази відсутніх файлів: %d", len(deleted)))
		}
		if cleanup.blocked {
			scanOutcome = "cleanup_blocked"
			message = "Сканування завершено частково. Очищення пропущено для записів із порожніх або невизначених джерел. Їхні дані й постери збережено."
			return
		}
		if scanCtx.Err() == nil {
			posterCleanup = a.cleanOrphanPostersAfterSuccess(scanCtx)
			if posterCleanup == "failed" {
				scanOutcome = "degraded"
			}
		}
	}()
}

func (a *App) backfillMissingRatings(ctx context.Context) error {
	movies, err := a.db.GetAllMovies(ctx)
	if err != nil {
		return err
	}
	return a.backfillCatalogRatings(ctx, movies, nil)
}

const ratingBackfillCooldown = 7 * 24 * time.Hour

func (a *App) backfillCatalogRatings(ctx context.Context, movies []storage.Movie, skip map[string]bool) error {
	var candidates []storage.Movie
	for _, movie := range movies {
		if skip[movie.Filename] || movie.TmdbID <= 0 || movie.VoteCount > 0 {
			continue
		}
		mediaType := tmdb.MediaType(movie.MediaType)
		if mediaType != tmdb.MediaTypeMovie && mediaType != tmdb.MediaTypeTV {
			continue
		}
		candidates = append(candidates, movie)
	}
	if len(candidates) == 0 {
		return nil
	}

	checkedAt, err := a.db.GetRatingCheckedAt(ctx)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	cutoff := now - int64(ratingBackfillCooldown.Seconds())

	patches := make([]storage.Movie, 0)
	checked := make([]storage.Movie, 0, len(candidates))
	for _, movie := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ts := checkedAt[movie.Filename]; ts > cutoff {
			continue
		}
		mediaType := tmdb.MediaType(movie.MediaType)
		fileCtx := utils.LogScope(ctx, nil, "file_key", utils.FileKey(movie.Filename), "scan_phase", "rating_backfill")
		details, err := a.tmdbClient.GetCandidateDetails(fileCtx, mediaType, movie.TmdbID)
		if err != nil {
			if failure := tmdb.ScanAuthorizationError(ctx); failure != nil {
				return failure
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			utils.LoggerWithTrace(ctx).Debug("rating_backfill_item_failed", slog.String("file", movie.Filename), slog.Any("error", err))
			continue
		}
		checked = append(checked, movie)
		if details.VoteCount != movie.VoteCount || details.VoteAverage != movie.VoteAverage {
			movie.VoteAverage, movie.VoteCount = details.VoteAverage, details.VoteCount
			patches = append(patches, movie)
		}
	}
	if len(patches) > 0 {
		if err := a.db.SaveMoviesBatch(ctx, patches); err != nil {
			return err
		}
		utils.LoggerWithTrace(ctx).Info("rating_backfill_completed", slog.Int("updated", len(patches)))
	}
	if len(checked) > 0 {
		if err := a.db.MarkRatingsChecked(ctx, checked, now); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) cleanOrphanPostersAfterSuccess(ctx context.Context) string {
	utils.LoggerWithTrace(ctx).Info("poster_cleanup_started")
	checked, deleted, err := a.db.CleanOrphanPosters(ctx, a.configSnapshot())
	if err != nil {
		utils.LoggerWithTrace(ctx).Warn("poster_cleanup_failed", slog.Any("error", err))
		return "failed"
	}
	utils.LoggerWithTrace(ctx).Info("poster_cleanup_completed", slog.Int("checked", checked), slog.Int("deleted", deleted))
	return "completed"
}

// StopScan зупиняє поточний процес сканування
func (a *App) StopScan() {
	if !a.cancelScan() {
		a.logFront("⚠️ [СТОП] Немає активного сканування для зупинки.")
		return
	}

	a.logFront("🚨 [СТОП] Сигнал скасування отримано бекендом!")
}

// ── Ручне виправлення ─────────────────────────────────────────────────────────

type FixRequest struct {
	Filename  string `json:"filename"`
	Hint      string `json:"hint"`
	MediaType string `json:"media_type,omitempty"`
}

type CandidateSearchRequest struct {
	Filename  string `json:"filename"`
	Title     string `json:"title"`
	MediaType string `json:"media_type"`
}

type CandidateConfirmRequest struct {
	Filename  string `json:"filename"`
	TMDBID    int    `json:"tmdb_id"`
	MediaType string `json:"media_type"`
}

type CandidateSearchResult struct {
	Candidates []tmdb.TMDBCandidate `json:"candidates"`
	Warning    string               `json:"warning,omitempty"`
}

func (a *App) SearchTMDBCandidates(request CandidateSearchRequest) ([]tmdb.TMDBCandidate, error) {
	result, err := a.SearchTMDBVariants(request)
	return result.Candidates, err
}

func (a *App) SearchTMDBVariants(request CandidateSearchRequest) (result CandidateSearchResult, resultErr error) {
	result = CandidateSearchResult{Candidates: make([]tmdb.TMDBCandidate, 0, 5)}
	opCtx, release, err := a.beginOperation()
	if err != nil {
		return result, err
	}
	defer release()
	ctx := a.modelContext(utils.WithOperation(opCtx, "candidate_search", "file_key", utils.FileKey(request.Filename)))
	logger := utils.LoggerWithTrace(ctx)
	manual := &tmdb.ManualSearch{}
	reason := ""
	defer func() {
		if len(result.Candidates) == 0 {
			switch {
			case errors.Is(resultErr, context.Canceled):
				reason = "cancelled"
			case errors.Is(resultErr, context.DeadlineExceeded):
				reason = "deadline"
			case resultErr != nil && reason == "":
				reason = "api_error"
			case reason == "":
				reason = manual.EmptyReason()
			}
		}
		logger.Info("candidate_search_completed", "count", len(result.Candidates), "partial", result.Warning != "",
			"reason_code", reason)
	}()
	if strings.TrimSpace(request.Filename) == "" {
		reason = "missing_filename"
		return result, fmt.Errorf("filename required")
	}
	filter := strings.ToLower(strings.TrimSpace(request.MediaType))
	if filter != "" && filter != "auto" && filter != "movie" && filter != "tv" {
		reason = "invalid_media_type"
		return result, fmt.Errorf("invalid media_type")
	}
	path := a.resolveMediaPath(request.Filename)
	parsed := tmdb.ParseFilename(path)
	current, hint, err := a.db.GetMovieAndReviewCandidate(ctx, request.Filename)
	if err != nil {
		reason = "storage_error"
		return result, err
	}
	if hint.Valid() {
		logger.Info("review_candidate_loaded", "tmdb_id", hint.TMDBID, "media_type", hint.MediaType)
	}
	explicit := strings.TrimSpace(request.Title) != ""
	if explicit {
		id, kind := extractTMDBID(request.Title)
		imdb := extractIMDBID(request.Title)
		if id > 0 || imdb != "" {
			if id > 0 && !strings.Contains(request.Title, "themoviedb.org/") && (filter == "tv" || filter == "movie") {
				kind = tmdb.MediaType(filter)
			}
			logger.Debug("candidate_search_query", "source", "explicit_id", "tmdb_id", id, "media_type", kind)
			candidate, err := a.tmdbClient.LookupManualCandidate(ctx, imdb, kind, id)
			if err == nil && candidate.TMDBID > 0 {
				result.Candidates = append(result.Candidates, candidate)
			} else if err == nil {
				reason = "typed_id_not_found"
			}
			return result, err
		}
	}
	parsedInput := parseManualCandidateInput(request.Title, request.Filename, parsed)
	baseYear := candidateSearchYear(parsed.Year, current)
	if parsed.StrictTV || parsed.YearUncertain {
		baseYear = 0
	}
	year := baseYear
	if parsedInput.year > 0 {
		year = parsedInput.year
		manual.QueryYear = parsedInput.year
	}
	var queries []candidateQuery
	if parsedInput.explicit {
		source := "manual"
		if parsedInput.yearRefinement {
			source = "year_refinement"
		}
		if parsedInput.title != "" {
			queries = []candidateQuery{{source: source, title: parsedInput.title}}
		}
	} else {
		queries = candidateSearchQueries("", request.Filename, current)
	}
	var initial []tmdb.TMDBCandidate
	if !parsedInput.explicit {
		initial = currentReviewCandidate(current)
	}
	var searched []tmdb.TMDBCandidate
	var searchErr error
	for _, query := range queries {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		logger.Info("candidate_search_query", "source", query.source, "query", utils.DiagnosticText(query.title), "query_year", manual.QueryYear)
		searched, searchErr = a.tmdbClient.SearchManualCandidates(ctx, query.title, year, filter, manual, false)
		before := len(searched)
		searched = excludeCurrentCandidate(searched, current)
		if len(searched) < before {
			logger.Debug("candidate_search_filtered", "reason_code", "current_identity_duplicate", "count", before-len(searched),
				"tmdb_id", current.TmdbID, "media_type", current.MediaType)
		}
		if searchErr != nil || len(searched) > 0 {
			break
		}
	}

	appendHint := !parsedInput.explicit && hint.Valid() && (filter == "" || filter == "auto" || filter == hint.MediaType)
	fallbackReason := ""
	switch {
	case searchErr != nil:
		fallbackReason = "search_error"
	case !parsedInput.explicit && current != nil && current.TmdbID > 0:
		fallbackReason = "current_identity_available"
	case tmdb.HasReliableManualCandidate(searched, year):
		fallbackReason = "reliable_candidate"
	case parsedInput.explicit && utils.HasCyrillic(parsedInput.title):
		fallbackReason = "explicit_cyrillic_query"
	}
	logger.Debug("candidate_search_b1", "b1_available", hint.Valid(), "b1_eligible", appendHint)
	if fallbackReason == "" {
		cleaned := cleanCandidateFilenameTitle(path)
		source := "cleaned_filename"
		if parsedInput.explicit {
			cleaned, source = parsedInput.title, "manual"
			if parsedInput.yearRefinement {
				source = "year_refinement"
			}
		}
		reason := "weak_primary"
		if len(searched) == 0 {
			reason = "empty_primary"
		}
		logger.Info("candidate_search_reverse_transliteration", "query", utils.DiagnosticText(cleaned),
			"source", source, "reason_code", reason)
		more, err := a.tmdbClient.SearchManualCandidates(ctx, cleaned, year, filter, manual, true)
		searched = append(searched, more...)
		searchErr = err
	} else {
		logger.Debug("candidate_search_fallback_skipped", "reason_code", fallbackReason)
	}
	if parsedInput.explicit && parsedInput.bareYearSplit && searchErr == nil &&
		len(excludeCurrentCandidate(searched, current)) == 0 &&
		parsedInput.rawTitle != "" && parsedInput.rawTitle != parsedInput.title {
		savedQueryYear := manual.QueryYear
		manual.QueryYear = 0
		logger.Info("candidate_search_query", "source", "manual_unsplit_retry",
			"query", utils.DiagnosticText(parsedInput.rawTitle), "query_year", 0)
		unsplit, err := a.tmdbClient.SearchManualCandidates(ctx, parsedInput.rawTitle, baseYear, filter, manual, false)
		if err != nil {
			searchErr = err
		} else if len(excludeCurrentCandidate(unsplit, current)) > 0 {
			searched = append(searched, unsplit...)
			year = baseYear
		} else {
			manual.QueryYear = savedQueryYear
		}
	}
	if searchErr == nil {
		var next []tmdb.TMDBCandidate
		next, searchErr = a.tmdbClient.SearchManualNextPage(ctx, manual, year)
		searched = append(searched, next...)
	}
	if parsedInput.explicit && searchErr == nil &&
		len(excludeCurrentCandidate(searched, current)) == 0 &&
		a.aiClient != nil && ctx.Err() == nil {
		aiCandidates, aiRankYear, aiSearchErr := a.searchManualCandidatesWithAI(
			ctx, request.Filename, path, parsed, parsedInput, year, filter, manual, current,
		)
		if aiSearchErr != nil {
			searchErr = aiSearchErr
		}
		if len(aiCandidates) > 0 {
			searched = append(searched, aiCandidates...)
			if aiRankYear > 0 {
				year = aiRankYear
			}
		}
	}
	if appendHint {
		searched = append(searched, tmdb.TMDBCandidate{
			TMDBID: hint.TMDBID, MediaType: tmdb.MediaType(hint.MediaType), Title: hint.Title, Year: hint.Year,
		})
	}
	result.Candidates = append(initial, tmdb.RankManualCandidates(excludeCurrentCandidate(searched, current), year)...)
	if len(result.Candidates) > 5 {
		result.Candidates = result.Candidates[:5]
	}
	b1Rank := 0
	for index, candidate := range result.Candidates {
		rank := index + 1
		logger.Debug("candidate_search_rank", "tmdb_id", candidate.TMDBID, "media_type", candidate.MediaType,
			"rank", rank, "exact", candidate.Exact, "candidate_year", candidate.Year, "target_year", year)
		if appendHint && candidate.TMDBID == hint.TMDBID && string(candidate.MediaType) == hint.MediaType {
			b1Rank = rank
		}
	}
	if appendHint {
		rankReason := "outside_top_five"
		if b1Rank > 0 {
			rankReason = "ranked"
			logger.Info("review_candidate_displayed", "tmdb_id", hint.TMDBID, "media_type", hint.MediaType, "rank", b1Rank)
		}
		logger.Info("candidate_search_b1_rank", "tmdb_id", hint.TMDBID, "media_type", hint.MediaType, "rank", b1Rank, "reason_code", rankReason)
	}
	if ctx.Err() != nil {
		return CandidateSearchResult{}, ctx.Err()
	}
	if searchErr != nil {
		if len(result.Candidates) == 0 {
			return result, searchErr
		}
		result.Warning = "TMDB search incomplete"
	}
	return result, nil
}

func currentReviewCandidate(current *storage.Movie) []tmdb.TMDBCandidate {
	if current == nil || current.TmdbID <= 0 || !current.NeedsReview {
		return make([]tmdb.TMDBCandidate, 0, 5)
	}
	mediaType := tmdb.MediaType(current.MediaType)
	if mediaType != tmdb.MediaTypeMovie && mediaType != tmdb.MediaTypeTV {
		return make([]tmdb.TMDBCandidate, 0, 5)
	}
	year, _ := strconv.Atoi(current.Year)
	title := current.TitleUA
	if title == "" {
		title = current.TitleEN
	}
	return []tmdb.TMDBCandidate{{
		TMDBID: current.TmdbID, Title: title, OriginalTitle: current.TitleEN,
		Year: year, MediaType: mediaType, Exact: true,
	}}
}

func excludeCurrentCandidate(candidates []tmdb.TMDBCandidate, current *storage.Movie) []tmdb.TMDBCandidate {
	if current == nil || current.TmdbID <= 0 {
		return candidates
	}
	filtered := make([]tmdb.TMDBCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.TMDBID == current.TmdbID && string(candidate.MediaType) == current.MediaType {
			continue
		}
		filtered = append(filtered, candidate)
	}
	return filtered
}

func (a *App) auditDuplicateMovieIdentities(ctx context.Context) error {
	movies, err := a.db.GetAllMovies(ctx)
	if err != nil {
		return err
	}
	patches := duplicateMovieIdentitiesForReview(movies)
	if len(patches) == 0 {
		return nil
	}
	if err := a.db.SaveMoviesBatch(ctx, patches); err != nil {
		return err
	}
	utils.LoggerWithTrace(ctx).Info("duplicate_identity_audit_completed", slog.Int("flagged", len(patches)))
	return nil
}

func duplicateMovieIdentitiesForReview(movies []storage.Movie) []storage.Movie {
	groups := make(map[int][]int)
	for i := range movies {
		if movies[i].TmdbID > 0 && movies[i].MediaType != "tv" {
			groups[movies[i].TmdbID] = append(groups[movies[i].TmdbID], i)
		}
	}
	patches := make([]storage.Movie, 0)
	for _, indexes := range groups {
		if len(indexes) < 2 {
			continue
		}
		titles := make(map[string]struct{})
		for _, index := range indexes {
			title := strings.ToLower(strings.TrimSpace(tmdb.ParseFilename(movies[index].Filename).CleanTitle))
			if title != "" {
				titles[title] = struct{}{}
			}
		}
		if len(titles) < 2 {
			continue
		}
		for _, index := range indexes {
			movie := movies[index]
			switch movie.RecognitionSource {
			case "manual_id", "manual_title", "manual_confirmed", "imdb":
				continue
			}
			if movie.NeedsReview && movie.ReviewReason != "" {
				continue
			}
			movie.NeedsReview = true
			movie.ReviewReason = "duplicate_tmdb_id"
			patches = append(patches, movie)
		}
	}
	return patches
}

func candidateSearchTitle(title, filename string) string {
	title = strings.TrimSpace(title)
	if strings.HasPrefix(strings.ToLower(title), "unresolved:") || sameCandidatePlaceholder(title, filename) {
		return ""
	}
	return title
}

type candidateQuery struct{ source, title string }

type manualCandidateInput struct {
	title          string
	rawTitle       string
	year           int
	explicit       bool
	yearRefinement bool
	bareYearSplit  bool
}

func isPlausibleManualYear(year int) bool {
	return year >= 1888 && year <= time.Now().Year()+2
}

func cleanManualTitleSeparators(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimRight(value, " \t,;/-–—")
	return strings.TrimSpace(value)
}

func parseManualCandidateInput(rawTitle, filename string, parsed tmdb.ParsedFile) manualCandidateInput {
	raw := strings.TrimSpace(rawTitle)
	if raw == "" || strings.HasPrefix(strings.ToLower(raw), "unresolved:") {
		return manualCandidateInput{}
	}
	resolveStandaloneYear := func(yearStr string) (manualCandidateInput, bool) {
		y, err := strconv.Atoi(yearStr)
		if err != nil || !isPlausibleManualYear(y) {
			return manualCandidateInput{}, false
		}
		fileTitle := cleanCandidateFilenameTitle(filename)
		if fileTitle == "" {
			fileTitle = strings.TrimSpace(parsed.CleanTitle)
		}
		if fileTitle != "" && !strings.EqualFold(strings.TrimSpace(fileTitle), yearStr) {
			return manualCandidateInput{
				title:          fileTitle,
				rawTitle:       fileTitle,
				year:           y,
				explicit:       true,
				yearRefinement: true,
			}, true
		}
		return manualCandidateInput{
			title:    yearStr,
			rawTitle: yearStr,
			year:     0,
			explicit: true,
		}, true
	}

	if m := manualStandaloneYearRE.FindStringSubmatch(raw); len(m) == 2 {
		if out, ok := resolveStandaloneYear(m[1]); ok {
			return out
		}
	}
	if sameCandidatePlaceholder(raw, filename) {
		return manualCandidateInput{}
	}
	if m := manualDelimitedYearRE.FindStringSubmatch(raw); len(m) == 4 {
		yearStr := m[2]
		if yearStr == "" {
			yearStr = m[3]
		}
		if y, err := strconv.Atoi(yearStr); err == nil && isPlausibleManualYear(y) {
			cleaned := cleanManualTitleSeparators(m[1])
			if cleaned != "" {
				return manualCandidateInput{
					title:    cleaned,
					rawTitle: raw,
					year:     y,
					explicit: true,
				}
			}
			if out, ok := resolveStandaloneYear(yearStr); ok {
				return out
			}
		}
	}
	if m := manualBareTrailingYearRE.FindStringSubmatch(raw); len(m) == 3 {
		if y, err := strconv.Atoi(m[2]); err == nil && isPlausibleManualYear(y) {
			cleaned := cleanManualTitleSeparators(m[1])
			if cleaned != "" {
				return manualCandidateInput{
					title:         cleaned,
					rawTitle:      raw,
					year:          y,
					explicit:      true,
					bareYearSplit: true,
				}
			}
		}
	}
	return manualCandidateInput{
		title:    cleanManualTitleSeparators(raw),
		rawTitle: raw,
		explicit: true,
	}
}

func (a *App) searchManualCandidatesWithAI(
	ctx context.Context,
	filename, path string,
	parsed tmdb.ParsedFile,
	input manualCandidateInput,
	effectiveYear int,
	filter string,
	manual *tmdb.ManualSearch,
	current *storage.Movie,
) ([]tmdb.TMDBCandidate, int, error) {
	logger := utils.LoggerWithTrace(ctx)
	a.aiClient.ResetQuotaLock()

	queryTitle := input.title
	if queryTitle == "" {
		queryTitle = input.rawTitle
	}
	mediaHint := string(parsed.MediaType)
	if filter == "movie" || filter == "tv" {
		mediaHint = filter
	}
	if mediaHint == "" {
		mediaHint = string(tmdb.MediaTypeMovie)
	}
	yearRole := "unknown"
	if input.year > 0 {
		yearRole = "release_year"
	} else if effectiveYear > 0 {
		yearRole = "filename_year"
	}
	parentDir := ""
	if parsed.ParentDir != "" && parsed.ParentDir != "." {
		parentDir = parsed.ParentDir
	}
	translitHint := ""
	if input.yearRefinement {
		translitHint = tmdb.TransliterationHintFromPath(path)
	}
	const requestID = "manual-candidate-0"
	evidence := tmdb.RecognitionEvidence{
		Reason:             "tmdb_no_match",
		OriginalFile:       filepath.Base(path),
		CleanTitle:         queryTitle,
		ParentDir:          parentDir,
		TransliteratedHint: translitHint,
		Year:               effectiveYear,
		YearRole:           yearRole,
		MediaType:          mediaHint,
		StrictTV:           filter == "tv" || (filter != "movie" && parsed.StrictTV),
		IMDBID:             parsed.IMDBID,
		Candidates:         []tmdb.RecognitionOption{},
	}
	logger.Info("candidate_search_ai_fallback_started",
		"query", utils.DiagnosticText(queryTitle), "year", effectiveYear, "media_type", mediaHint)

	aiCtx := ai.WithRecognitionMembers(ctx, map[string]ai.RecognitionLogMember{
		requestID: {Filename: filename},
	})
	responses, err := a.aiClient.RecognizeBulk(aiCtx, []ai.FileRecognitionContext{
		{RequestID: requestID, RecognitionEvidence: evidence},
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		logger.Warn("candidate_search_ai_fallback_failed", "error", err)
		return nil, 0, nil
	}
	var out []tmdb.TMDBCandidate
	rankYear := effectiveYear
	seenProposal := make(map[string]bool)
	for _, resp := range responses {
		if resp == nil || resp.Action != "propose" {
			continue
		}
		proposedTitle := strings.TrimSpace(resp.SearchTitle)
		if proposedTitle == "" {
			continue
		}
		proposalYear := effectiveYear
		if input.year == 0 && resp.Year != nil && isPlausibleManualYear(*resp.Year) {
			proposalYear = *resp.Year
		}
		key := fmt.Sprintf("%s|%d", strings.ToLower(proposedTitle), proposalYear)
		if seenProposal[key] {
			continue
		}
		seenProposal[key] = true

		var hits []tmdb.TMDBCandidate
		var searchErr error
		if proposalYear > 0 {
			manual.QueryYear = proposalYear
			hits, searchErr = a.tmdbClient.SearchManualCandidates(ctx, proposedTitle, proposalYear, filter, manual, false)
			if searchErr == nil && len(excludeCurrentCandidate(hits, current)) == 0 {
				manual.QueryYear = 0
				hits, searchErr = a.tmdbClient.SearchManualCandidates(ctx, proposedTitle, proposalYear, filter, manual, false)
			}
		} else {
			manual.QueryYear = 0
			hits, searchErr = a.tmdbClient.SearchManualCandidates(ctx, proposedTitle, 0, filter, manual, false)
		}
		logger.Info("candidate_search_ai_fallback_completed",
			"provider", resp.Provider, "model", resp.Model,
			"proposed_title", utils.DiagnosticText(proposedTitle),
			"proposed_year", proposalYear, "count", len(hits))
		if searchErr != nil {
			return out, rankYear, searchErr
		}
		if len(hits) > 0 && proposalYear > 0 {
			rankYear = proposalYear
		}
		out = append(out, hits...)
	}
	return out, rankYear, nil
}

func candidateSearchQueries(title, filename string, current *storage.Movie) []candidateQuery {
	queries := make([]candidateQuery, 0, 4)
	seen := make(map[string]bool)
	add := func(source, value string, minLen int) {
		value = strings.TrimSpace(value)
		key := normalizeCandidatePlaceholder(value)
		if value == "" || len([]rune(value)) < minLen || seen[key] {
			return
		}
		seen[key] = true
		queries = append(queries, candidateQuery{source, value})
	}
	if manual := candidateSearchTitle(title, filename); manual != "" {
		add("manual", manual, 1)
		return queries
	}
	if current != nil && current.TmdbID > 0 {
		add("stored_title", current.TitleEN, 3)
		add("stored_title", current.TitleUA, 3)
	}
	add("filename", cleanCandidateFilenameTitle(filename), 3)
	parent := filepath.Base(filepath.Dir(filename))
	if parent != "." {
		add("parent", cleanCandidateFilenameTitle(parent), 3)
	}
	return queries
}

func cleanCandidateFilenameTitle(value string) string {
	cleaned := tmdb.CleanRecoveryTitle(tmdb.ParseFilename(filepath.Base(value)).CleanTitle)
	cleaned = candidateWeakEpisodeRE.ReplaceAllString(cleaned, " ")
	return strings.TrimSpace(candidateSpaceRE.ReplaceAllString(cleaned, " "))
}

func sameCandidatePlaceholder(title, filename string) bool {
	want := normalizeCandidatePlaceholder(title)
	return want != "" && (want == normalizeCandidatePlaceholder(filename) || want == normalizeCandidatePlaceholder(filepath.Base(filename)))
}

func normalizeCandidatePlaceholder(value string) string {
	value = tmdb.StripVideoExt(value)
	value = strings.ToLower(filepath.ToSlash(value))
	return strings.Join(strings.FieldsFunc(value, func(r rune) bool {
		return r == '/' || r == '\\' || r == '.' || r == '_' || r == '-' || unicode.IsSpace(r)
	}), " ")
}

func candidateSearchYear(parsedYear int, current *storage.Movie) int {
	if current != nil && current.TmdbID > 0 {
		if year, err := strconv.Atoi(current.Year); err == nil && year > 0 {
			return year
		}
	}
	return parsedYear
}

func (a *App) ConfirmTMDBCandidate(request CandidateConfirmRequest) (resultErr error) {
	a.waitStartup()
	a.confirmMutex.Lock()
	if a.confirmClosing {
		a.confirmMutex.Unlock()
		return context.Canceled
	}
	a.lifecycleMutex.Lock()
	if a.closing {
		a.lifecycleMutex.Unlock()
		a.confirmMutex.Unlock()
		return context.Canceled
	}
	if a.confirmCtx == nil {
		a.confirmCtx, a.confirmCancel = a.operationContextLocked()
	}
	ctx := a.confirmCtx
	if ctx.Err() != nil {
		a.lifecycleMutex.Unlock()
		a.confirmMutex.Unlock()
		return ctx.Err()
	}
	a.wg.Add(1)
	a.lifecycleMutex.Unlock()
	a.confirmMutex.Unlock()
	var complete func()
	defer func() {
		if complete == nil {
			a.wg.Done()
		} else {
			go complete()
		}
	}()
	ctx = withCatalogLocalization(a.modelContext(utils.WithOperation(ctx, "candidate_confirm", "file_key", utils.FileKey(request.Filename))))
	startedAt := time.Now()
	change := manualCorrection{ctx: ctx, started: startedAt, candidateConfirm: true}
	defer func() { change.finish(resultErr) }()
	if strings.TrimSpace(request.Filename) == "" || request.TMDBID <= 0 {
		return fmt.Errorf("valid filename and tmdb_id required")
	}
	mediaType := tmdb.MediaType(strings.ToLower(strings.TrimSpace(request.MediaType)))
	if mediaType != tmdb.MediaTypeMovie && mediaType != tmdb.MediaTypeTV {
		return fmt.Errorf("media_type must be movie or tv")
	}
	detailsStartedAt := time.Now()
	// Filename is deliberately empty: local poster download belongs to the
	// background completion phase and must not delay the visible selection.
	info, err := a.tmdbClient.GetDetails(ctx, mediaType, request.TMDBID, "")
	if err != nil {
		return err
	}
	detailsDuration := time.Since(detailsStartedAt)
	if info == nil || info.TMDBID <= 0 {
		return fmt.Errorf("TMDB %s/%d not found", mediaType, request.TMDBID)
	}
	existing, priorHint, err := a.db.GetMovieAndReviewCandidate(ctx, request.Filename)
	if err != nil {
		return err
	}
	if existing == nil {
		existing = &storage.Movie{Filename: request.Filename}
	}
	previous := *existing
	change.before = &previous
	applyTMDBToMovie(existing, info)
	existing.RecognitionSource = "manual_id"
	if err := change.save(a.db, *existing); err != nil {
		return err
	}
	if priorHint.Valid() && priorHint.TMDBID == request.TMDBID && priorHint.MediaType == string(mediaType) {
		utils.LoggerWithTrace(ctx).Info("review_candidate_confirmed", "tmdb_id", priorHint.TMDBID, "media_type", priorHint.MediaType)
	}
	utils.LoggerWithTrace(ctx).Info("candidate_confirmed",
		slog.String("file", request.Filename), slog.Int("tmdb_id", request.TMDBID), slog.String("media_type", string(mediaType)),
		slog.Duration("details_duration", detailsDuration), slog.Duration("foreground_duration", time.Since(startedAt)))
	needsTranslation := a.aiClient != nil && movieNeedsLocalization(ctx, *existing)
	confirmation := change.confirmation
	if info.PosterURL != "" || needsTranslation {
		filename, expectedID, expectedMediaType := request.Filename, request.TMDBID, string(mediaType)
		posterURL := info.PosterURL
		backgroundCtx := ctx
		complete = func() {
			defer a.wg.Done()
			defer a.db.FinishCandidateConfirmation(confirmation)
			translationStartedAt := time.Now()
			utils.LoggerWithTrace(backgroundCtx).Info("candidate_background_started", slog.String("file", filename), slog.Int("tmdb_id", expectedID))
			if posterURL != "" {
				posterStartedAt := time.Now()
				staged, posterErr := a.tmdbClient.StagePoster(backgroundCtx, posterURL)
				if posterErr != nil {
					utils.LoggerWithTrace(backgroundCtx).Warn("candidate_poster_failed", slog.String("file", filename), slog.Any("error", posterErr))
				} else {
					_, err := a.db.PublishCandidatePoster(backgroundCtx, a.configSnapshot(), confirmation, staged)
					_ = os.Remove(staged)
					if err != nil {
						utils.LoggerWithTrace(backgroundCtx).Warn("candidate_poster_save_failed", slog.String("file", filename), slog.Any("error", err))
					}
				}
				utils.LoggerWithTrace(backgroundCtx).Info("candidate_poster_completed", slog.String("file", filename), slog.Duration("duration", time.Since(posterStartedAt)))
			}
			if needsTranslation && backgroundCtx.Err() == nil && a.db.CandidateConfirmationCurrent(confirmation) {
				utils.LoggerWithTrace(backgroundCtx).Info("candidate_translation_started", slog.String("file", filename), slog.Int("tmdb_id", expectedID))
				if a.candidateTranslationRunner != nil {
					a.candidateTranslationRunner(backgroundCtx, []string{filename}, map[string]int{filename: expectedID})
				} else {
					stageCtx, cancel := ai.WithStageBudget(backgroundCtx, ai.LocalizationTimeout)
					defer cancel()
					a.processTranslationQueueWithinBudget(backgroundCtx, stageCtx, []string{filename}, a.aiClient,
						map[string]localizationIdentity{filename: {expectedID, expectedMediaType}}, confirmation)
				}
			}
			if backgroundCtx.Err() == nil && a.db.CandidateConfirmationCurrent(confirmation) {
				a.emitEvent(a.wailsContext(), "movie-updated", map[string]any{"filename": filename, "tmdb_id": expectedID})
			}
			utils.LoggerWithTrace(backgroundCtx).Info("candidate_background_completed", slog.String("file", filename), slog.Int("tmdb_id", expectedID), slog.Duration("duration", time.Since(translationStartedAt)))
		}
	} else {
		a.db.FinishCandidateConfirmation(confirmation)
	}
	return nil
}

func (a *App) GetTMDBCandidateDetails(request CandidateConfirmRequest) (*tmdb.CandidateDetails, error) {
	opCtx, release, err := a.beginOperation()
	if err != nil {
		return nil, err
	}
	defer release()
	ctx := a.modelContext(utils.WithOperation(opCtx, "candidate_preview", "file_key", utils.FileKey(request.Filename)))
	mediaType := tmdb.MediaType(strings.ToLower(strings.TrimSpace(request.MediaType)))
	if request.TMDBID <= 0 || (mediaType != tmdb.MediaTypeMovie && mediaType != tmdb.MediaTypeTV) {
		return nil, fmt.Errorf("valid tmdb_id and media_type required")
	}
	details, err := a.tmdbClient.GetCandidateDetails(ctx, mediaType, request.TMDBID)
	if err != nil {
		return nil, err
	}
	utils.LoggerWithTrace(ctx).Debug("candidate_details_loaded", slog.Int("tmdb_id", request.TMDBID), slog.String("media_type", string(mediaType)))
	return details, nil
}

// FixSelected fixes the selected catalog entries.
// hint may be a TMDB URL/ID, movie title, year, or empty (falls back to AI).
func (a *App) FixSelected(selected []FixRequest) {
	ctx, end := a.beginScanOperation("fix_selected")
	if end == nil {
		a.logFront("Сканування або виправлення вже триває.")
		return
	}
	defer end()

	a.emitEvent(a.wailsContext(), "scan-started")
	if a.tmdbClient != nil {
		a.tmdbClient.ResetRequestMetrics()
	}
	if a.aiClient != nil {
		a.aiClient.ResetQuotaLock()
	}

	var withHint []FixRequest
	var geminiQueue []string

	for _, s := range selected {
		if s.Filename == "" {
			utils.LoggerWithTrace(ctx).Warn("fix_selected_invalid_filename", slog.Any("entry", s))
			continue
		}

		existing, lookupErr := a.db.GetMovieByFilename(ctx, s.Filename)
		if lookupErr != nil {
			utils.LoggerWithTrace(ctx).Warn("fix_selected_existing_lookup_failed", slog.String("file", s.Filename), slog.Any("error", lookupErr))
		}
		if fixRequestUsesDirectPath(s, existing) {
			withHint = append(withHint, s)
		} else {
			geminiQueue = append(geminiQueue, a.resolveMediaPath(s.Filename))
		}
	}

	total := len(withHint) + len(geminiQueue)
	current := 0
	a.logFront(fmt.Sprintf("🛠 Виправлення %d файлів...", total))

	var translationQueue []string // 👈 НОВЕ
	succeeded := 0
	failed := 0

	// 2. Перший цикл (ручне виправлення) 🟢
	for _, fix := range withHint {
		// Перевірка, чи не натиснули СТОП
		if ctx.Err() != nil {
			a.logFront("🛑 Виправлення перервано.")
			a.finalizeScan("Виправлення перервано користувачем", false)
			return
		}

		current++
		a.emitProgress(current, total, "🔄 "+utils.DisplayFileLabel(fix.Filename))

		// Передаємо локальний ctx
		if err := a.updateMovieWithMediaType(ctx, fix.Filename, fix.Hint, fix.MediaType); err != nil {
			failed++
			utils.LoggerWithTrace(ctx).Warn("fix_selected_item_failed", slog.String("file", fix.Filename), slog.Any("error", err))
			continue
		}
		m, err := a.db.GetMovieByFilename(ctx, fix.Filename)
		if err != nil || m == nil || m.TmdbID == 0 {
			failed++
			utils.LoggerWithTrace(ctx).Warn("fix_selected_item_unresolved", slog.String("file", fix.Filename))
			continue
		}
		succeeded++
		if !movieNeedsLocalization(ctx, *m) {
			utils.LoggerWithTrace(ctx).Debug("localization_skipped", slog.String("file", fix.Filename), slog.String("reason", "already_localized"))
			a.logFront(fmt.Sprintf("🎯 [TMDB Істина] Пропуск черги локалізації для '%s' (офіційний переклад та опис вже є)", m.TitleUA))
			continue
		}
		translationQueue = append(translationQueue, fix.Filename)
		utils.LoggerWithTrace(ctx).Debug("localization_queued", slog.String("file", fix.Filename), slog.Int("tmdb_id", m.TmdbID))
	}

	// 3. Другий етап (черга Gemini) 🟢
	if len(geminiQueue) > 0 {
		// Перевіряємо стоп перед початком черги
		if ctx.Err() == nil {
			// ПЕРЕДАЄМО ctx у функцію (як ми домовились раніше)
			recognized := a.processGeminiQueue(ctx, geminiQueue, a.aiClient)
			translationQueue = append(translationQueue, recognized...) // 👈 Додаємо
			succeeded += len(recognized)
			failed += len(geminiQueue) - len(recognized)
		}
	}

	// 🟢 НОВЕ: Запускаємо переклад для виправлених
	if len(translationQueue) > 0 {
		a.processTranslationQueue(ctx, translationQueue, a.aiClient, nil)
	}
	message, success := fixSelectedCompletion(ctx, succeeded, failed)
	if !success {
		a.finalizeScan(message, false)
		return
	}

	utils.LoggerWithTrace(ctx).Info("fix_selected_completed",
		slog.Int("requested", total),
		slog.Int("resolved", succeeded),
		slog.Int("unresolved", failed),
	)
	a.finalizeScan(message, true)
}

func fixRequestUsesDirectPath(request FixRequest, existing *storage.Movie) bool {
	requestedType := strings.ToLower(strings.TrimSpace(request.MediaType))
	return (request.Hint != "" && request.Hint != "skip") || requestedType == "movie" || requestedType == "tv" || (existing != nil && existing.TmdbID > 0)
}

func fixSelectedCompletion(ctx context.Context, succeeded, failed int) (string, bool) {
	if ctx.Err() != nil {
		return "Виправлення перервано користувачем", false
	}
	return fmt.Sprintf("Успішно виправлено: %d; не виправлено: %d", succeeded, failed), true
}

// UpdateMovie updates a single catalog entry using the user-provided hint.
func (a *App) UpdateMovie(filename, hint string) error {
	opCtx, release, err := a.beginOperation()
	if err != nil {
		return err
	}
	defer release()
	ctx := withCatalogLocalization(a.modelContext(utils.WithOperation(opCtx, "manual_update")))
	if err := a.updateMovie(ctx, filename, hint); err != nil {
		return err
	}
	if a.aiClient == nil {
		return nil
	}
	movie, err := a.db.GetMovieByFilename(ctx, filename)
	if err != nil {
		return err
	}
	if movie != nil && movie.TmdbID > 0 && movieNeedsLocalization(ctx, *movie) {
		a.processTranslationQueue(ctx, []string{filename}, a.aiClient, map[string]localizationIdentity{filename: {movie.TmdbID, movie.MediaType}})
	}
	return nil
}

// updateMovie — внутрішня реалізація з контекстом (FixSelected, тести).
// hint може бути: TMDB URL (themoviedb.org/movie/123), числовий ID, або текстова назва/рік.
func (a *App) updateMovie(ctx context.Context, filename, hint string) error {
	return a.updateMovieWithMediaType(ctx, filename, hint, "")
}

func (a *App) updateMovieWithMediaType(ctx context.Context, filename, hint, requestedMediaType string) error {
	return a.updateMovieHint(ctx, filename, hint, requestedMediaType, &manualCorrection{})
}

func (a *App) updateMovieHint(ctx context.Context, filename, hint, requestedMediaType string, change *manualCorrection) (resultErr error) {
	ctx = utils.LogScope(ctx, nil, "file_key", utils.FileKey(filename))
	change.ctx, change.started = ctx, time.Now()
	defer func() {
		change.finish(resultErr)
		if change.persistence == "failed" {
			resultErr = &manualFixError{reason: "storage_error", cause: resultErr}
		}
	}()
	hint = strings.TrimSpace(hint)

	existing, priorCandidate, err := a.db.GetMovieAndReviewCandidate(ctx, filename)
	if err != nil {
		return &manualFixError{reason: "storage_error", cause: err}
	}
	if existing == nil {
		if change.guardExisting {
			return storage.ErrMovieChanged
		}
		existing = &storage.Movie{Filename: filename}
	}
	previous := *existing
	change.before = &previous
	change.beforeCandidate = priorCandidate
	requestedMediaType = strings.ToLower(strings.TrimSpace(requestedMediaType))
	if hint == "" && existing.TmdbID > 0 && (requestedMediaType == "movie" || requestedMediaType == "tv") && requestedMediaType == existing.MediaType {
		existing.NeedsReview = false
		existing.ReviewReason = ""
		existing.RecognitionSource = "manual_id"
		if err := change.save(a.db, *existing); err != nil {
			return err
		}
		utils.LoggerWithTrace(ctx).Info("manual_type_confirmed", slog.String("file", filename), slog.Int("tmdb_id", existing.TmdbID), slog.String("media_type", existing.MediaType))
		return nil
	}

	// IMDb URL/ID є однозначною максимальною підказкою: тільки TMDB /find,
	// без title scoring, року filename або Gemini fallback.
	if imdbID := extractIMDBID(hint); imdbID != "" {
		logger := utils.LoggerWithTrace(ctx).With(
			slog.String("hint_type", "imdb"),
			slog.String("imdb_id", imdbID),
		)
		logger.Info("imdb_hint_lookup_started")
		preferredType := tmdb.MediaType("")
		if requestedMediaType == string(tmdb.MediaTypeMovie) || requestedMediaType == string(tmdb.MediaTypeTV) {
			preferredType = tmdb.MediaType(requestedMediaType)
		}
		info, err := a.tmdbClient.FetchByIMDBWithType(ctx, imdbID, filename, preferredType)
		if err != nil {
			logger.Warn("imdb_hint_lookup_failed", "reason_code", "tmdb_error")
			return &manualFixError{reason: "tmdb_error", cause: err}
		}
		if info == nil || info.TMDBID == 0 {
			logger.Warn("imdb_hint_not_found")
			return &manualFixError{reason: "not_found"}
		}
		applyTMDBToMovie(existing, info)
		existing.RecognitionSource = "imdb"
		if err := change.save(a.db, *existing); err != nil {
			return err
		}
		logger.Info("imdb_hint_resolved",
			slog.Int("tmdb_id", info.TMDBID),
			slog.String("media_type", string(info.MediaType)),
			slog.String("title", info.TitleEN),
		)
		return nil
	}

	// Варіант 1: TMDB URL або числовий ID
	if tmdbID, mediaType := extractTMDBID(hint); tmdbID > 0 {
		info, err := a.tmdbClient.GetDetails(ctx, mediaType, tmdbID, filename)
		if err != nil {
			if errors.Is(err, tmdb.ErrNotFound) {
				return &manualFixError{reason: "not_found"}
			}
			return &manualFixError{reason: "tmdb_error", cause: err}
		}
		if info != nil {
			existing.RecognitionSource = "manual_id"
			applyTMDBToMovie(existing, info)
			if !movieNeedsLocalization(ctx, *existing) {
				a.logFront(fmt.Sprintf("🎯 [TMDB Істина] Знайдено офіційний переклад '%s', пропуск Gemini", info.TitleUA))
			}
			if err := change.save(a.db, *existing); err != nil {
				return err
			}
			return nil
		}
		return &manualFixError{reason: "not_found"}
	}

	// Text hints require an exact TMDB lookup without AI.
	if hint != "" {
		path := a.resolveMediaPath(filename)
		origParsed := tmdb.ParseFilename(path)
		searchTitle := hint
		searchYear := origParsed.Year
		preferredType := origParsed.MediaType
		strictType := origParsed.StrictTV
		if origParsed.StrictTV || origParsed.YearUncertain {
			searchYear = 0
		}
		switch strings.ToLower(strings.TrimSpace(requestedMediaType)) {
		case "movie":
			preferredType, strictType = tmdb.MediaTypeMovie, true
		case "tv":
			preferredType, strictType = tmdb.MediaTypeTV, true
		}

		logger := utils.LoggerWithTrace(ctx)
		logger.Info("manual_title_lookup_started", "hint_year", searchYear, "parsed_year", origParsed.Year,
			"year_uncertain", origParsed.YearUncertain, "media_type", preferredType, "strict_media_type", strictType)
		info, err := a.tmdbClient.SearchExactTitle(ctx, searchTitle, searchYear, preferredType, strictType, path)
		if err != nil {
			if manualTitleRejection(err) != "" {
				return err
			}
			return &manualFixError{reason: "tmdb_error", cause: err}
		}
		if info == nil || info.TMDBID == 0 {
			logger.Info("manual_title_not_found", "reason_code", "not_found")
			return errManualTitleNotFound
		}
		applyTMDBToMovie(existing, info)
		existing.NeedsReview, existing.ReviewReason = info.NeedsReview, info.ReviewReason
		existing.RecognitionSource = "manual_title"
		if err := change.save(a.db, *existing); err != nil {
			return err
		}
		logger.Info("manual_title_resolved", slog.Int("tmdb_id", info.TMDBID), slog.String("media_type", string(info.MediaType)), slog.String("title", info.TitleEN))
		logger.Debug("manual_title_saved", slog.String("title_ua", existing.TitleUA), slog.Bool("needs_title_localization", existing.TitleUA == "" || needsTranslation(existing.TitleUA)))
		return nil
	}

	_, err = a.fixManualRecognition(ctx, filename, requestedMediaType)
	return err
}

func identityReplacementConflicts(existing *storage.Movie, replacement storage.Movie) bool {
	return existing != nil && existing.TmdbID > 0 && replacement.TmdbID > 0 &&
		(replacement.TmdbID != existing.TmdbID || replacement.MediaType != existing.MediaType)
}

func sameMovieIdentity(existing *storage.Movie, replacement storage.Movie) bool {
	return existing != nil && existing.TmdbID > 0 && replacement.TmdbID == existing.TmdbID && replacement.MediaType == existing.MediaType
}

// ── Helpers ───────────────────────────────────────────────────────────────────

// getFileIdentifier повертає відносний шлях до файлу (захищає від колізій імен файлів)
func (a *App) getFileIdentifier(p string) string {
	cfg := a.configSnapshot()
	if cfg == nil {
		return p
	}
	return cfg.MediaIdentifier(p)
}

// filterUnprocessed повертає файли яких немає в БД або які нерозпізнані
func (a *App) filterUnprocessed(ctx context.Context, diskPaths []string) []string {
	movies, err := a.db.GetAllMovies(ctx)
	if err != nil {
		utils.CountRequest(ctx, "scan.storage_filter_error")
		utils.LoggerWithTrace(ctx).Error("filter_unprocessed_get_movies_failed", slog.Any("error", err))
		return nil
	}
	return a.filterUnrecognizedPaths(diskPaths, movies)
}

func (a *App) filterUnrecognizedPaths(diskPaths []string, movies []storage.Movie) []string {
	cfg := a.configSnapshot()
	recognized := make(map[string]bool, len(movies))
	recognizedPaths := make(map[string]bool, len(movies))
	for _, m := range movies {
		// A file counts as recognized only when it has a confirmed TMDB ID.
		if m.TmdbID > 0 {
			recognized[m.Filename] = true
			if cfg != nil {
				if resolved, ok := cfg.ScannedMediaPath(m.Filename); ok {
					recognizedPaths[scanPathKey(resolved)] = true
				}
			}
		}
	}

	var result []string
	for _, p := range diskPaths {
		fname := p
		if cfg != nil {
			fname = cfg.MediaIdentifier(p)
		}
		pathKey := scanPathKey(p)
		if !recognized[fname] && !recognizedPaths[pathKey] {
			result = append(result, p)
			recognized[fname] = true
			recognizedPaths[pathKey] = true
		}
	}
	return result
}

// applyTMDBToMovie — перезаписує поля movie з tmdbInfo (для ручного виправлення)
func applyTMDBToMovie(movie *storage.Movie, info *tmdb.MovieInfo) {
	sameIdentity := movie.TmdbID > 0 && movie.TmdbID == info.TMDBID && movie.MediaType == string(info.MediaType)
	oldTitle, oldPlot := movie.TitleUA, movie.Plot
	movie.TmdbID = info.TMDBID
	movie.VoteAverage = info.VoteAverage
	movie.VoteCount = info.VoteCount
	movie.NeedsReview = false
	movie.ReviewReason = ""
	movie.TitleEN = info.TitleEN
	movie.Year = info.Year
	movie.PosterURL = info.PosterURL
	movie.LocalPosterPath = info.LocalPosterPath
	movie.TitleUA = info.TitleUA
	movie.Plot = info.Plot
	if sameIdentity {
		if !needsTranslation(oldTitle) && !trustedLocalizationText(movie.TitleUA, info.TitleSource) {
			movie.TitleUA = oldTitle
		}
		if !needsTranslation(oldPlot) && !trustedLocalizationText(movie.Plot, info.PlotSource) {
			movie.Plot = oldPlot
		}
	}
	movie.Genres = info.Genres
	movie.Cast = info.Cast
	movie.MediaType = string(info.MediaType)
}

// extractTMDBID витягує TMDB ID та тип медіа з підказки користувача.
// Підтримує: https://themoviedb.org/movie/123, /tv/456, або просто "123456"
func extractTMDBID(hint string) (int, tmdb.MediaType) {
	// TMDB URL з типом
	if m := reTMDBURL.FindStringSubmatch(hint); len(m) > 2 {
		id, err := strconv.Atoi(m[2])
		if err != nil {
			slog.Warn("tmdb_url_id_parse_failed", slog.Any("error", err))
			return 0, tmdb.MediaTypeMovie
		}
		mt := tmdb.MediaTypeMovie
		if m[1] == "tv" {
			mt = tmdb.MediaTypeTV
		}
		return id, mt
	}

	// Чистий числовий ID (більше 4 цифр щоб не сплутати з роком)
	if reTMDBID.MatchString(hint) {
		id, err := strconv.Atoi(hint)
		if err != nil {
			slog.Warn("tmdb_id_parse_failed", slog.Any("error", err))
			return 0, tmdb.MediaTypeMovie
		}
		return id, tmdb.MediaTypeMovie
	}

	return 0, tmdb.MediaTypeMovie
}

func extractIMDBID(hint string) string {
	hint = strings.TrimSpace(hint)
	if hint == "" {
		return ""
	}
	m := reIMDBHint.FindStringSubmatch(hint)
	if len(m) != 2 {
		return ""
	}
	return strings.ToLower(m[1])
}

func (a *App) emitProgress(current, total int, filename string) {
	a.emitEvent(a.wailsContext(), "scan-progress", map[string]interface{}{
		"current": current, "total": total, "filename": filename,
	})
}

type scanFinalization struct {
	CatalogRead string `json:"catalog_read"`
	Showcase    string `json:"showcase"`
	LastScanAt  string `json:"last_scan_at"`
}

func (f scanFinalization) failed() bool {
	return f.CatalogRead == "failed" || f.Showcase == "failed" || f.LastScanAt == "failed"
}

func (a *App) finalizeScan(msg string, success bool) scanFinalization {
	return a.finalizeScanWithStateContext(a.lifecycleContext(), msg, success)
}

func (a *App) finalizeScanWithStateContext(stateCtx context.Context, msg string, success bool) scanFinalization {
	lifecycleCtx := a.lifecycleContext()
	if stateCtx == nil {
		stateCtx = lifecycleCtx
	}
	finalization := scanFinalization{CatalogRead: "success", Showcase: "success", LastScanAt: "not_attempted"}
	movies, err := a.db.GetAllMovies(lifecycleCtx)
	if err != nil {
		finalization.CatalogRead = "failed"
		slog.Warn("finalize_scan_get_movies_failed", slog.Any("error", err))
		finalization.Showcase = "not_attempted"
	} else if cfg := a.configSnapshot(); cfg == nil {
		finalization.Showcase = "failed"
	} else if err := web.Generate(cfg, movies, false); err != nil {
		finalization.Showcase = "failed"
		slog.Error("web_generate_failed", slog.Any("error", err))
	}
	// Persist last_scan_at only on successful completion with an active state context.
	if success && !finalization.failed() {
		err := a.db.SetState(stateCtx, "last_scan_at", time.Now().Format("2006-01-02 15:04"))
		switch {
		case err == nil:
			finalization.LastScanAt = "success"
		case stateCtx.Err() != nil:
			finalization.LastScanAt = "cancelled"
			success, msg = false, "Сканування перервано користувачем"
		default:
			finalization.LastScanAt = "failed"
			utils.LoggerWithTrace(lifecycleCtx).Warn("set_last_scan_at_failed", slog.Any("error", err))
		}
	}
	eventCtx := a.wailsContext()
	if !success || finalization.failed() {
		if success {
			msg = "Не вдалося завершити сканування."
		}
		a.emitEvent(eventCtx, "scan-finished", msg, "scan_incomplete")
	} else {
		a.emitEvent(eventCtx, "scan-finished", msg)
	}
	return finalization
}

func (a *App) openInExplorer(path string) {
	var cmd *exec.Cmd
	switch goRuntime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", path)
	case "darwin":
		cmd = exec.Command("open", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	if err := cmd.Start(); err != nil {
		a.logFront(fmt.Sprintf("❌ Не вдалося відкрити: %v", err))
	}
}

func (a *App) localizeScan(ctx context.Context, queue []string, skip map[string]bool) {
	started := time.Now()
	stageCtx, cancel := ai.WithStageBudget(ctx, ai.LocalizationTimeout)
	defer cancel()
	if len(queue) > 0 {
		a.processTranslationQueueWithinBudget(ctx, stageCtx, queue, a.aiClient, nil, nil)
	}
	attempted := append([]string(nil), queue...)
	for filename := range skip {
		attempted = append(attempted, filename)
	}
	a.localizeStoredMoviesWithinBudget(ctx, stageCtx, attempted)
	reason := ai.BudgetReason(stageCtx)
	if ctx.Err() == nil && errors.Is(stageCtx.Err(), context.DeadlineExceeded) {
		utils.CountRequest(ctx, "localization.timeout")
		a.logFront("Вичерпано час на локалізацію. Решта записів доступна для повторної спроби.")
	}
	utils.LoggerWithTrace(ctx).Info("scan_stage_completed", "stage", "localization",
		"duration_ms", time.Since(started).Milliseconds(), "reason_code", reason)
}

func (a *App) localizeStoredMovies(ctx context.Context, attempted []string) {
	stageCtx, cancel := ai.WithStageBudget(ctx, ai.LocalizationTimeout)
	defer cancel()
	a.localizeStoredMoviesWithinBudget(ctx, stageCtx, attempted)
}

// localizeStoredMoviesWithinBudget retries localization for recognized records from earlier scans.
// Entries already attempted in this scan are excluded to avoid duplicate AI calls.
func (a *App) localizeStoredMoviesWithinBudget(ctx, stageCtx context.Context, attempted []string) {
	if a.aiClient == nil || stageCtx.Err() != nil {
		return
	}
	excluded := make(map[string]struct{}, len(attempted))
	for _, filename := range attempted {
		excluded[filename] = struct{}{}
	}
	var queue []string
	err := a.db.ForEachRecognizedLocalization(stageCtx, func(filename, titleUA, plot string) error {
		if _, skip := excluded[filename]; !skip && needsStoredLocalization(titleUA, plot) {
			queue = append(queue, filename)
		}
		return nil
	})
	if err != nil {
		if stageCtx.Err() == nil {
			utils.LoggerWithTrace(ctx).Warn("localization_backfill_read_failed", slog.Any("error", err))
		}
		return
	}
	if len(queue) > 0 {
		a.processTranslationQueueWithinBudget(ctx, stageCtx, queue, a.aiClient, nil, nil)
	}
}

func needsStoredLocalization(titleUA, plot string) bool {
	return titleUA == "" || needsTranslation(titleUA) || (plot != "" && needsTranslation(plot))
}

// needsTranslation повертає true, якщо текст треба перекласти (англійська або підозріла кирилиця)
func needsTranslation(s string) bool {
	return !trustedLocalizationText(s, "catalog")
}

func (a *App) processTranslationQueue(ctx context.Context, filenames []string, aiClient *ai.Client, expected map[string]localizationIdentity) {
	stageCtx, cancel := ai.WithStageBudget(ctx, ai.LocalizationTimeout)
	defer cancel()
	a.processTranslationQueueWithinBudget(ctx, stageCtx, filenames, aiClient, expected, nil)
}

func (a *App) processTranslationQueueWithinBudget(ctx, stageCtx context.Context, filenames []string, aiClient *ai.Client, expected map[string]localizationIdentity, confirmation *storage.CandidateConfirmation) {
	if aiClient == nil || stageCtx.Err() != nil {
		return
	}

	logger := utils.LoggerWithTrace(ctx)
	logger.Debug("localization_started", "requested", len(filenames))
	a.logFront(fmt.Sprintf("🌍 Аналіз локалізації для %d файлів...", len(filenames)))
	movies, err := a.db.GetMoviesByFilenames(stageCtx, filenames)
	if err != nil {
		logger.Warn("localization_read_failed", "error", err)
		return
	}

	var items []ai.BulkTranslateItem
	for _, filename := range filenames {
		if stageCtx.Err() != nil {
			return
		}
		movie, exists := movies[filename]
		if !exists || movie.TmdbID <= 0 {
			continue
		}
		if identity, guarded := expected[filename]; guarded {
			if _, current := translationTargetCurrent(movies, filename, identity.id, identity.kind); !current {
				logger.Info("candidate_translation_stale_skipped", "file", filename, "expected_tmdb_id", identity.id)
				continue
			}
		}
		item := localizationInput(movie, catalogLocalizationSources(ctx, movie))
		if item.Title != "" || item.Plot != "" {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return
	}

	const batchSize = 20
	totalBatches := (len(items) + batchSize - 1) / batchSize
	updatedCount := 0
	for i := 0; i < len(items); i += batchSize {
		if stageCtx.Err() != nil {
			return
		}
		batch := items[i:min(i+batchSize, len(items))]
		a.logFront(fmt.Sprintf("📦 Переклад: пачка %d/%d (%d файлів)...", i/batchSize+1, totalBatches, len(batch)))

		var request ai.LocalizationRequest
		results, err := aiClient.TranslateBulk(ai.ObserveLocalizationRequest(stageCtx, &request), batch)
		if stageCtx.Err() != nil {
			err = stageCtx.Err()
		}
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && stageCtx.Err() == nil {
			utils.CountRequest(ctx, "localization.timeout")
		}
		returned := make(map[string]ai.BulkTranslateItem, len(results))
		duplicates := make(map[string]bool)
		for _, result := range results {
			if _, exists := returned[result.Filename]; exists {
				duplicates[result.Filename] = true
			}
			returned[result.Filename] = result
		}
		updates := make([]localizationUpdate, 0, len(batch))
		for _, item := range batch {
			result, found := returned[item.Filename]
			issue := localizationResponseIssue(err, found, duplicates[item.Filename])
			updates = append(updates, prepareLocalizationUpdate(movies[item.Filename], item, result, issue))
		}

		persistence := "not_written"
		var saved []bool
		if err == nil && stageCtx.Err() == nil {
			saved, err = a.saveLocalizationUpdates(stageCtx, updates, confirmation)
			persistence = "stale_snapshot"
			if err != nil {
				persistence = "write_error"
				logger.Warn("translation_batch_save_failed", "error", err)
				a.logFront("⚠️ Локалізацію не збережено через помилку запису.")
			}
		} else if stageCtx.Err() == nil {
			a.logFront("⚠️ Не вдалося отримати переклад пачки.")
		}
		for j, update := range updates {
			item := batch[j]
			state := persistence
			if saved != nil && saved[j] {
				state = "unchanged"
				if update.TitleChanged || update.PlotChanged {
					state = "committed"
					updatedCount++
					a.logFront(localizationSavedMessage(update))
				} else {
					a.logFront(localizationUnchangedMessage(update))
				}
			}
			logLocalizationResult(ctx, update, item, returned[item.Filename], catalogLocalizationSources(ctx, update.Before), request, state)
		}
	}
	if stageCtx.Err() == nil {
		logger.Debug("localization_completed", "updated_records", updatedCount)
		a.logFront(fmt.Sprintf("Фаза перекладу завершена. Оновлено записів: %d", updatedCount))
	}
}
func translationTargetCurrent(movies map[string]storage.Movie, filename string, expectedTMDBID int, expectedMediaType string) (storage.Movie, bool) {
	movie, exists := movies[filename]
	return movie, exists && movie.TmdbID == expectedTMDBID && movie.MediaType == expectedMediaType
}
