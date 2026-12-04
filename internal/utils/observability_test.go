package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestObservabilityBuildMetadata(t *testing.T) {
	const revision = "d0ee4c734d46aff07769a7a23ff9557e9dc592b6"
	oldRevision, oldDirty := linkedRevision, linkedDirty
	t.Cleanup(func() { linkedRevision, linkedDirty = oldRevision, oldDirty })
	for _, modified := range []string{"false", "true"} {
		linkedRevision, linkedDirty = revision, modified
		got := ReadBuildMetadata("production")
		if got.Mode != "production" || got.Commit != revision || got.Dirty == nil || *got.Dirty != (modified == "true") {
			t.Fatalf("linked metadata (%s): %+v", modified, got)
		}
	}
	info := &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: revision},
		{Key: "vcs.modified", Value: "false"},
	}}
	got := stampedBuildMetadata("dev", info)
	if got.Mode != "dev" || got.Commit != revision || got.Dirty == nil || *got.Dirty {
		t.Fatalf("Go VCS metadata: %+v", got)
	}
	for _, missing := range []*debug.BuildInfo{nil, {}, {Settings: info.Settings[:1]}} {
		got := stampedBuildMetadata("dev", missing)
		if got.Mode != "dev" || got.Commit != "unknown" || got.Dirty != nil {
			t.Fatalf("missing Go VCS metadata: %+v", got)
		}
	}
	linkedRevision, linkedDirty = revision, "invalid"
	builtin, _ := debug.ReadBuildInfo()
	got, want := ReadBuildMetadata("dev"), stampedBuildMetadata("dev", builtin)
	if got.Commit != want.Commit || (got.Dirty == nil) != (want.Dirty == nil) ||
		(got.Dirty != nil && *got.Dirty != *want.Dirty) {
		t.Fatalf("fallback: got %+v, want %+v", got, want)
	}
}

func TestObservabilityParallelScopes(t *testing.T) {
	var scan, unit, manual RequestCounts
	scanCtx := LogScope(t.Context(), &scan, "scan_id", "s")
	unitCtx := LogScope(scanCtx, &unit, "recognition_id", "f")
	manualCtx := LogScope(t.Context(), &manual, "operation_id", "manual")
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { CountRequest(unitCtx, "tmdb.search") })
		wg.Go(func() { CountRequest(manualCtx, "tmdb.details") })
	}
	wg.Wait()
	if counts := scan.Snapshot(); len(counts) != 1 || counts["tmdb.search"] != 20 {
		t.Fatalf("scan counts %v", counts)
	}
	if counts := unit.Snapshot(); len(counts) != 1 || counts["tmdb.search"] != 20 {
		t.Fatalf("file counts %v", counts)
	}
	if counts := manual.Snapshot(); len(counts) != 1 || counts["tmdb.details"] != 20 {
		t.Fatalf("manual counts %v", counts)
	}
}

func TestObservabilityJSONRedactsPrivateValues(t *testing.T) {
	SetLogSecrets("RAW_SECRET")
	t.Cleanup(func() { SetLogSecrets() })
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{ReplaceAttr: safeLogAttr}))
	logger.Warn("request_failed", "error", errors.New("body RAW_SECRET at C:\\Private\\Actor.mkv"),
		"url", "https://local.test?api_key=URL_SECRET", "file", "C:\\Private\\Actor.mkv",
		"title", "echo RAW_SECRET", "alternatives", []string{"ordinary title", "Bearer HEADER_SECRET"},
		"response", "BODY", "prompt", "PROMPT", "context_error", "Authorization: DIRECT_HEADER")
	for _, secret := range []string{"RAW_SECRET", "URL_SECRET", "HEADER_SECRET", "DIRECT_HEADER", "BODY", "PROMPT", "Private", "Actor.mkv"} {
		if strings.Contains(output.String(), secret) {
			t.Fatalf("unredacted private value %q", secret)
		}
	}
	var event map[string]any
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["file"] != FileKey("C:/Private/Actor.mkv") || !strings.HasSuffix(event["time"].(string), "Z") {
		t.Fatalf("file key or timestamp: %v", event)
	}
	logger.Info("cancelled", "error", context.Canceled)
	if !strings.Contains(output.String(), `"error":"cancelled"`) {
		t.Fatal("lost cancellation category")
	}
}

func TestObservabilityNestedOperationWritesUniqueScopeFields(t *testing.T) {
	var output bytes.Buffer
	var counts RequestCounts
	savedLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(savedLogger) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{ReplaceAttr: safeLogAttr})))
	parent := WithOperation(LogScope(t.Context(), &counts, "file_key", "parent"), "parent_operation")
	child := WithOperation(parent, "child_operation", "file_key", "child")
	LogRequest(child, "tmdb", "search", time.Now(), 200, nil,
		"forms", []string{"ordinary title", DiagnosticText("C:/Private/title")})
	for _, key := range []string{"operation", "operation_id", "file_key"} {
		if strings.Count(output.String(), `"`+key+`":`) != 1 {
			t.Fatalf("duplicate or missing %s in %s", key, output.String())
		}
	}
	var event map[string]any
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["operation"] != "child_operation" || event["file_key"] != "child" ||
		strings.Contains(output.String(), "Private") || counts.Snapshot()["tmdb.search"] != 1 {
		t.Fatalf("unexpected scope or redaction: %v", event)
	}
}
