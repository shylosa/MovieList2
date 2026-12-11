package utils

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConfiguredLogLevel(t *testing.T) {
	for _, tt := range []struct {
		value string
		level slog.Level
		valid bool
	}{
		{"", slog.LevelInfo, true}, {"info", slog.LevelInfo, true},
		{" DEBUG ", slog.LevelDebug, true}, {"warn", slog.LevelWarn, true},
		{"error", slog.LevelError, true}, {"unknown-secret-value", slog.LevelInfo, false},
	} {
		level, valid := configuredLogLevel(tt.value)
		if level != tt.level || valid != tt.valid {
			t.Fatalf("configuredLogLevel(%q) = %v, %v", tt.value, level, valid)
		}
	}
}

func TestSetLogLevelUpdatesHandlerWithoutLoggingConfigValue(t *testing.T) {
	previous, previousLevel := slog.Default(), loggerLevel.Level()
	t.Cleanup(func() { slog.SetDefault(previous); loggerLevel.Set(previousLevel) })
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: &loggerLevel})))
	SetLogLevel("info")
	slog.Debug("hidden_diagnostic")
	SetLogLevel("debug")
	slog.Debug("visible_diagnostic")
	SetLogLevel("unknown-secret-value")
	slog.Debug("hidden_after_invalid")
	got := output.String()
	if !strings.Contains(got, "visible_diagnostic") || strings.Contains(got, "hidden_diagnostic") || strings.Contains(got, "hidden_after_invalid") || strings.Contains(got, "unknown-secret-value") {
		t.Fatalf("unexpected level filtering or config disclosure: %s", got)
	}
}

func TestCloseLoggerConcurrentWithPeriodicSync(t *testing.T) {
	previousLogger := slog.Default()
	previousWriter, previousFlags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		CloseLogger()
		slog.SetDefault(previousLogger)
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
	})

	dir := t.TempDir()
	initLoggerWithInterval(dir, BuildMetadata{Mode: "test", Commit: "abc1234"}, time.Millisecond)
	slog.Info("logger_sync_probe")
	time.Sleep(10 * time.Millisecond)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			CloseLogger()
		}()
	}
	wg.Wait()

	logMu.Lock()
	leftoverFile := logFile
	leftoverStop := syncStop
	leftoverDone := syncDone
	logMu.Unlock()
	if leftoverFile != nil || leftoverStop != nil || leftoverDone != nil {
		t.Fatalf("CloseLogger did not clear state: file=%v stop=%v done=%v", leftoverFile, leftoverStop, leftoverDone)
	}

	data, err := os.ReadFile(filepath.Join(dir, "app.jsonl"))
	if err != nil {
		t.Fatalf("read app.jsonl: %v", err)
	}
	if !strings.Contains(string(data), `"msg":"logger_sync_probe"`) {
		t.Fatalf("log record missing after CloseLogger: %s", string(data))
	}
}

func TestSafeLogAttrSanitizesPanicAndStack(t *testing.T) {
	SetLogSecrets("TOP_SECRET_API_KEY")
	t.Cleanup(func() { SetLogSecrets() })

	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{ReplaceAttr: safeLogAttr}))

	sampleStack := strings.Join([]string{
		"goroutine 1 [running]:",
		"runtime/debug.Stack()",
		"\tC:/Program Files/Go/src/runtime/debug/stack.go:26 +0x5e",
		"main.run.func1()",
		"\td:/movielist2/movielist-app/main.go:42 +0x45",
		"panic({0x7ff61234, 0xc0001234})",
		"\tC:/Program Files/Go/src/runtime/panic.go:785 +0x132",
		"movielist-app/internal/tmdb.(*Client).ParseFilename({0xc0001234, 0x10})",
		"\tC:\\Users\\private\\movielist\\internal\\tmdb\\parser.go:95 +0x210",
		"created by main.(*App).RunScan in goroutine 1",
		"\td:/movielist2/movielist-app/app.go:661 +0x100",
	}, "\n")

	logger.Error("unhandled_panic",
		slog.Any("panic", errors.New("runtime error: slice bounds out of range [:-1]")),
		slog.String("stack", sampleStack),
	)

	var first map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &first); err != nil {
		t.Fatalf("unmarshal first panic record: %v\n%s", err, output.String())
	}
	panicStr, _ := first["panic"].(string)
	if !strings.Contains(panicStr, "slice bounds out of range") {
		t.Fatalf("expected sanitized panic message preserved, got %q", panicStr)
	}
	rawFrames, ok := first["stack"].([]any)
	if !ok || len(rawFrames) != 5 {
		t.Fatalf("expected 5 sanitized stack frames, got %#v", first["stack"])
	}
	wantFrames := []string{
		"runtime/debug.Stack",
		"main.run.func1",
		"panic",
		"movielist-app/internal/tmdb.(*Client).ParseFilename",
		"created by main.(*App).RunScan",
	}
	for i, want := range wantFrames {
		if got, _ := rawFrames[i].(string); got != want {
			t.Fatalf("frame[%d] = %q; want %q", i, got, want)
		}
	}
	for _, forbidden := range []string{"C:/Program", `C:\Users`, "private", "d:/movielist2", "parser.go", "0xc0001234"} {
		if strings.Contains(output.String(), forbidden) {
			t.Fatalf("stack output leaked %q: %s", forbidden, output.String())
		}
	}

	output.Reset()
	logger.Error("panic_with_secret_and_path",
		slog.Any("panic", errors.New(`open C:\Users\private\.env with TOP_SECRET_API_KEY`)),
		slog.String("stack", "goroutine 2 [running]:\nleak_TOP_SECRET_API_KEY()\n\t/home/private/app.go:10\n"),
	)
	out := output.String()
	for _, forbidden := range []string{"TOP_SECRET_API_KEY", `C:\Users`, "private", "/home/"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("panic log leaked %q: %s", forbidden, out)
		}
	}
	var second map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &second); err != nil {
		t.Fatalf("unmarshal second panic record: %v", err)
	}
	if got, _ := second["panic"].(string); !strings.Contains(got, "[redacted]") || !strings.Contains(got, "*errors.errorString") {
		t.Fatalf("expected error type with redacted payload, got %q", got)
	}
}
