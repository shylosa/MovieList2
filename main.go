//go:build !bindings

package main

import (
	"embed"
	"log/slog"
	"os"
	"runtime/debug"

	"movielist-app/internal/config"
	"movielist-app/internal/utils"
	"movielist-app/internal/version"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var assets embed.FS

const singleInstanceUniqueID = "e5b8c7a0-6c2d-4c87-9f31-4f8f5f1d7a2b"

func main() {
	if code := run(); code != 0 {
		os.Exit(code)
	}
}

func run() (exitCode int) {
	baseDir, err := config.BaseDir()
	if err != nil {
		slog.Error("base_dir_failed")
		return 1
	}
	// Initialize structured logging before any startup work so CloseLogger runs on every exit path.
	utils.InitLogger(config.LogsDir(baseDir), utils.ReadBuildMetadata(config.BuildMode()))
	defer utils.CloseLogger()

	// Catch unhandled panics on the main goroutine before flushing the log file.
	defer func() {
		if r := recover(); r != nil {
			slog.Error("unhandled_panic",
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())),
			)
			exitCode = 1
		}
	}()

	cfg, err := config.Load(baseDir)
	if err != nil {
		slog.Error("config_load_failed", slog.Any("error", err))
		return 1
	}
	utils.SetLogSecrets(cfg.TMDBAPIKey, cfg.GeminiAPIKey, cfg.GroqAPIKey, cfg.MistralAPIKey)
	app := NewApp()
	app.cfg = cfg
	app.prepareStartup()
	utils.SetLogLevel(app.cfg.LogLevel)

	err = wails.Run(&options.App{
		Title:     "MovieList " + version.Current,
		Width:     1100,
		Height:    650,
		MinWidth:  860,
		MinHeight: 540,
		Frameless: true,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 30, G: 31, B: 34, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: singleInstanceUniqueID,
			OnSecondInstanceLaunch: func(_ options.SecondInstanceData) {
				app.focusWindow()
			},
		},
		Bind: []interface{}{
			app,
		},
	})

	if err != nil {
		slog.Error("CRITICAL_WAILS_ERROR", slog.Any("error", err))
		return 1
	}
	return 0
}
