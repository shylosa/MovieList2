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

func main() {
	baseDir, err := config.BaseDir()
	if err != nil {
		slog.Error("base_dir_failed")
		os.Exit(1)
	}
	// Ініціалізуємо логування при старті
	utils.InitLogger(config.LogsDir(baseDir), utils.ReadBuildMetadata(config.BuildMode()))
	defer utils.CloseLogger()

	// 2. 🛡️ ГЛОБАЛЬНИЙ ПЕРЕХОПЛЮВАЧ КРАХІВ (ПАНІК)
	defer func() {
		if r := recover(); r != nil {
			// Якщо програма жорстко падає, ми записуємо це у наш лог-файл
			slog.Error("unhandled_panic",
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())),
			)
			os.Exit(1)
		}
	}()

	cfg, err := config.Load(baseDir)
	if err != nil {
		slog.Error("config_load_failed", slog.Any("error", err))
		os.Exit(1)
	}
	utils.SetLogSecrets(cfg.TMDBAPIKey, cfg.GeminiAPIKey, cfg.GroqAPIKey, cfg.GrokAPIKey)
	app := NewApp()
	app.cfg = cfg
	utils.SetLogLevel(app.cfg.LogLevel)

	err = wails.Run(&options.App{
		Title:     "MovieList " + version.Current,
		Width:     1100,
		Height:    650,
		MinWidth:  860,
		MinHeight: 540,
		Frameless: true, // ⬅️ ОСЬ ГОЛОВНА МАГІЯ
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 30, G: 31, B: 34, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind: []interface{}{
			app,
		},
	})

	if err != nil {
		// Якщо крах стався на рівні самого ядра Wails
		slog.Error("CRITICAL_WAILS_ERROR", slog.Any("error", err))
		os.Exit(1)
	}
}
