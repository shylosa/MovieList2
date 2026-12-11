package utils

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	logMu       sync.Mutex
	logFile     *os.File
	syncStop    chan struct{} // closing stops the periodicSync background goroutine
	syncDone    chan struct{} // closed when periodicSync exits
	loggerLevel slog.LevelVar
	logSecrets  atomic.Pointer[[]string]
)

// InitLogger initializes structured logging (slog) to stdout and app.jsonl.
func InitLogger(logsDir string, build BuildMetadata) {
	initLoggerWithInterval(logsDir, build, 3*time.Second)
}

func initLoggerWithInterval(logsDir string, build BuildMetadata, syncInterval time.Duration) {
	// Ensure any previously opened log file and sync goroutine are cleanly closed first.
	CloseLogger()

	if err := os.MkdirAll(logsDir, 0755); err != nil {
		slog.Error("failed_to_create_logs_dir", slog.String("reason_code", "mkdir_failed"))
	}

	// Open the log file; if unavailable, fall back to stdout so the app still runs.
	f, err := os.OpenFile(filepath.Join(logsDir, "app.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)

	var writer io.Writer = os.Stdout
	if err == nil {
		// Wrap both writers in safeWriter: os.Stdout in production Wails builds
		// (-H windowsgui) is an invalid handle and would otherwise abort MultiWriter.
		writer = io.MultiWriter(safeWriter{w: os.Stdout}, safeWriter{w: f})

		// Run periodic Sync so NTFS updates directory metadata in real time.
		stop := make(chan struct{})
		done := make(chan struct{})
		logMu.Lock()
		logFile = f
		syncStop = stop
		syncDone = done
		logMu.Unlock()
		go periodicSync(f, syncInterval, stop, done)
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
	case "url", "entry", "body", "response", "prompt":
		return slog.Attr{}
	case "panic":
		sanitized := sanitizePanicAttr(a.Value)
		if sanitized == "" {
			return slog.Attr{}
		}
		return slog.String(a.Key, sanitized)
	case "stack":
		if a.Value.Kind() != slog.KindString {
			return slog.Attr{}
		}
		frames := sanitizeStackFrames(a.Value.String())
		if len(frames) == 0 {
			return slog.Attr{}
		}
		return slog.Any(a.Key, frames)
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

func sanitizePanicAttr(v slog.Value) string {
	val := v.Any()
	if val == nil {
		return ""
	}
	typeName := fmt.Sprintf("%T", val)
	var msg string
	switch x := val.(type) {
	case error:
		msg = x.Error()
	case string:
		msg = x
	default:
		msg = fmt.Sprint(x)
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return typeName
	}
	clean := safeLogText(msg)
	if clean != "[redacted]" && containsFilesystemPath(clean) {
		clean = "[redacted]"
	}
	const limit = 240
	if runes := []rune(clean); len(runes) > limit {
		clean = string(runes[:limit])
	}
	if typeName == "string" {
		return clean
	}
	return typeName + ": " + clean
}

func containsFilesystemPath(value string) bool {
	if strings.Contains(value, ":/") || strings.Contains(value, "\\") {
		return true
	}
	for idx := strings.Index(value, "/"); idx >= 0; {
		if idx == 0 || value[idx-1] == ' ' || value[idx-1] == '\t' || value[idx-1] == '"' || value[idx-1] == '\'' || value[idx-1] == '(' {
			rest := value[idx+1:]
			if len(rest) > 0 && rest[0] != '/' && rest[0] != ' ' {
				return true
			}
		}
		next := strings.Index(value[idx+1:], "/")
		if next < 0 {
			break
		}
		idx += 1 + next
	}
	return false
}

func sanitizeStackFrames(raw string) []string {
	const maxFrames = 24
	frames := make([]string, 0, 8)
	for _, line := range strings.Split(raw, "\n") {
		if len(frames) >= maxFrames {
			break
		}
		if line == "" || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, " ") {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "goroutine ") {
			continue
		}
		if strings.HasPrefix(trimmed, "created by ") {
			if idx := strings.Index(trimmed, " in goroutine "); idx >= 0 {
				trimmed = strings.TrimSpace(trimmed[:idx])
			}
		} else if strings.HasSuffix(trimmed, ")") {
			depth := 0
			for i := len(trimmed) - 1; i >= 0; i-- {
				switch trimmed[i] {
				case ')':
					depth++
				case '(':
					depth--
					if depth == 0 {
						trimmed = strings.TrimSpace(trimmed[:i])
						i = 0
					}
				}
			}
		}
		if trimmed == "" {
			continue
		}
		clean := safeLogText(trimmed)
		if clean != "[redacted]" && (strings.Contains(clean, ":/") || strings.Contains(clean, "\\")) {
			clean = "[redacted]"
		}
		frames = append(frames, clean)
	}
	return frames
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
	switch {
	case strings.Contains(message, "Unsolicited response received on idle HTTP channel"):
		status := 0
		if strings.Contains(message, "HTTP/1.1 400 ") {
			status = 400
		}
		w.logger.Info("http_idle_unsolicited_response", slog.String("component", "net/http"),
			slog.String("connection_state", "idle"), slog.String("provider", "unknown"), slog.Int("response_status", status))
	case strings.Contains(message, "[WebView2] Environment creation failed"):
		w.logger.Error("webview2_environment_failed", slog.String("component", "webview2"))
	case strings.Contains(message, "[WebView2] Environment created successfully"):
		w.logger.Debug("webview2_environment_ready", slog.String("component", "webview2"))
	default:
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

// periodicSync flushes the log file every interval so NTFS updates directory metadata.
func periodicSync(f *os.File, interval time.Duration, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			_ = f.Sync()
		case <-stop:
			return
		}
	}
}

// CloseLogger stops background syncing, waits for periodicSync to exit, and flushes/closes the log file.
// app_closed is logged in app.shutdown() — the actual Wails OnShutdown hook.
func CloseLogger() {
	logMu.Lock()
	stop := syncStop
	done := syncDone
	f := logFile
	syncStop = nil
	syncDone = nil
	logFile = nil
	logMu.Unlock()

	if stop != nil {
		close(stop)
	}
	if done != nil {
		<-done
	}
	if f != nil {
		_ = f.Sync()
		_ = f.Close()
	}
}
