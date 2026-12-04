package utils

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

type contextKey string

const traceIDKey contextKey = "trace_id"

// safeWriter обгортає io.Writer і глушить помилки запису.
// Завжди повертає len(p), nil, щоб io.MultiWriter не переривав обхід і продовжував
// записувати в решту writers. Це критично для production-білдів Wails (-H windowsgui),
// де os.Stdout є недійсним handle і будь-який Write на нього повертає помилку.
type safeWriter struct {
	w io.Writer
}

func (sw safeWriter) Write(p []byte) (int, error) {
	sw.w.Write(p)      //nolint:errcheck — помилки ігноруємо навмисно
	return len(p), nil // Завжди репортуємо повний запис, щоб MultiWriter не обривався
}

var (
	logFile     *os.File
	syncStop    chan struct{} // закриття зупиняє фонову горутину periodicSync
	loggerLevel slog.LevelVar
	logSecrets  atomic.Pointer[[]string]
)

// InitLogger ініціалізує структуроване логування (slog) з виводом у консоль та файл.
func InitLogger(logsDir string, build BuildMetadata) {
	if err := os.MkdirAll(logsDir, 0755); err != nil {
		slog.Error("failed_to_create_logs_dir", slog.String("reason_code", "mkdir_failed"))
	}

	// Відкриваємо файл. Якщо не вдалося — просто не використовуємо його, але програма працює
	var err error
	logFile, err = os.OpenFile(filepath.Join(logsDir, "app.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)

	var writer io.Writer = os.Stdout
	if err == nil {
		// Огортаємо обидва writer-и в safeWriter.
		// os.Stdout у production Wails-білді (-H windowsgui) є недійсним handle —
		// без safeWriter MultiWriter обривається на ньому і логи не доходять до файлу.
		writer = io.MultiWriter(safeWriter{w: os.Stdout}, safeWriter{w: logFile})

		// Запускаємо фоновий Sync щоб NTFS оновлював метадані директорії в реальному часі.
		// Без цього Windows Explorer показує розмір файлу 0 кб поки програма працює,
		// бо $FILE_NAME атрибут оновлюється лише при FlushFileBuffers або CloseHandle.
		syncStop = make(chan struct{})
		go periodicSync(logFile, 3*time.Second, syncStop)
	}

	opts := &slog.HandlerOptions{
		Level:       &loggerLevel,
		ReplaceAttr: safeLogAttr,
	}

	handler := slog.NewJSONHandler(writer, opts)
	slog.SetDefault(slog.New(handler).With("log_schema_version", 2, "session_id", NewLogID(),
		"build_mode", build.Mode, "git_commit", build.Commit,
		"build_dirty", build.Dirty))
	log.SetOutput(standardLogBridge{logger: slog.Default()})
}

// SetLogSecrets protects configured credentials even if a provider echoes one
// inside a normally safe structured field such as a title.
func SetLogSecrets(values ...string) {
	secrets := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	logSecrets.Store(&secrets)
}

func safeLogAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Key {
	case slog.TimeKey:
		return slog.Time(a.Key, a.Value.Time().UTC())
	case "file", "filename", "original_file", "path", "dir", "folder", "parent", "parent_dir", "media_root", "root":
		if a.Value.Kind() == slog.KindString && a.Value.String() != "" {
			return slog.String(a.Key, FileKey(a.Value.String()))
		}
	case "url", "stack", "panic", "entry", "body", "response", "prompt":
		return slog.Attr{}
	case "error":
		if err, ok := a.Value.Any().(error); ok {
			switch {
			case errors.Is(err, context.Canceled):
				return slog.String(a.Key, "cancelled")
			case errors.Is(err, context.DeadlineExceeded):
				return slog.String(a.Key, "deadline_exceeded")
			}
		}
		return slog.String(a.Key, "omitted")
	}
	if a.Value.Kind() == slog.KindString && a.Key != slog.MessageKey {
		return slog.String(a.Key, safeLogText(a.Value.String()))
	}
	if values, ok := a.Value.Any().([]string); ok {
		clean := make([]string, len(values))
		for i, value := range values {
			clean[i] = safeLogText(value)
		}
		return slog.Any(a.Key, clean)
	}
	return a
}

// DiagnosticText is for allowlisted fields from model output and search inputs.
func DiagnosticText(value string) string {
	if strings.ContainsAny(value, "/\\") {
		return "[redacted]"
	}
	value = safeLogText(value)
	const limit = 240
	if len(value) > limit {
		runes := []rune(value)
		if len(runes) > limit {
			return string(runes[:limit])
		}
	}
	return value
}

func safeLogText(value string) string {
	lower := strings.ToLower(value)
	if strings.Contains(value, "://") || strings.Contains(value, ":\\") || strings.Contains(value, "\\\\") ||
		strings.HasPrefix(value, "/") || strings.Contains(lower, "api_key=") ||
		strings.Contains(lower, "authorization:") || strings.Contains(lower, "bearer ") {
		return "[redacted]"
	}
	if secrets := logSecrets.Load(); secrets != nil {
		for _, secret := range *secrets {
			if strings.Contains(value, secret) {
				return "[redacted]"
			}
		}
	}
	return value
}

// SetLogLevel applies the selected config after dotenv loading. Unknown values
// fall back to INFO without echoing configuration contents into the log.
func SetLogLevel(value string) {
	level, valid := configuredLogLevel(value)
	loggerLevel.Set(level)
	if !valid {
		slog.Warn("invalid_log_level_using_info")
	}
	slog.Info("log_level_configured", slog.String("log_level", level.String()))
}

func configuredLogLevel(value string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "info":
		return slog.LevelInfo, true
	case "debug":
		return slog.LevelDebug, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}

// net/http reports unexpected bytes on idle connections through log.Printf.
// Do not persist the raw response: it has no request context and may contain
// remote content. An idle close is not an active API request failure.
type standardLogBridge struct{ logger *slog.Logger }

func (w standardLogBridge) Write(p []byte) (int, error) {
	message := strings.TrimSpace(string(p))
	if strings.Contains(message, "Unsolicited response received on idle HTTP channel") {
		status := 0
		if strings.Contains(message, "HTTP/1.1 400 ") {
			status = 400
		}
		w.logger.Info("http_idle_unsolicited_response", slog.String("component", "net/http"),
			slog.String("connection_state", "idle"), slog.String("provider", "unknown"), slog.Int("response_status", status))
	} else {
		w.logger.Debug("standard_log_omitted")
	}
	return len(p), nil
}

// ContextWithTrace додає trace_id до контексту
func ContextWithTrace(ctx context.Context, traceID string) context.Context {
	return context.WithValue(ctx, traceIDKey, traceID)
}

// EnsureTrace checks if context contains trace_id. If not, generates one.
func EnsureTrace(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if v, ok := ctx.Value(traceIDKey).(string); ok && v != "" {
		return ctx
	}
	return context.WithValue(ctx, traceIDKey, uuid.New().String()[:8])
}

// LoggerWithTrace дістає trace_id з контексту і додає його до логера
func LoggerWithTrace(ctx context.Context) *slog.Logger {
	if ctx == nil {
		ctx = context.Background()
	}
	traceID, ok := ctx.Value(traceIDKey).(string)
	if !ok || traceID == "" {
		traceID = "unknown"
	}
	scope, _ := ctx.Value(logScopeKey{}).(logScope)
	return slog.New(slog.Default().With(slog.String("trace_id", traceID)).Handler().WithAttrs(scope.attrs))
}

// periodicSync викликає file.Sync() кожні interval секунд.
// Змушує NTFS оновлювати $FILE_NAME атрибут, тому Explorer показує актуальний розмір файлу.
func periodicSync(f *os.File, interval time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			f.Sync()
		case <-stop:
			return
		}
	}
}

// CloseLogger зупиняє фонову синхронізацію, синхронізує та закриває файл логів.
// app_closed логується в app.shutdown() — реальному Wails OnShutdown хуку.
func CloseLogger() {
	if syncStop != nil {
		close(syncStop)
		syncStop = nil
	}
	if logFile != nil {
		logFile.Sync()
		logFile.Close()
	}
}
