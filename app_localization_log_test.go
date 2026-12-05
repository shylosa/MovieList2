package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"movielist-app/internal/ai"
	"movielist-app/internal/storage"
	"movielist-app/internal/utils"
)

func TestLocalizationResultProductionJSONL(t *testing.T) {
	dir := t.TempDir()
	previous := slog.Default()
	utils.InitLogger(dir, utils.BuildMetadata{Mode: "offline_test"})
	utils.SetLogSecrets("mock-secret")
	t.Cleanup(func() {
		utils.SetLogSecrets()
		utils.CloseLogger()
		slog.SetDefault(previous)
	})
	movie := storage.Movie{Filename: "Private/film.mkv", TmdbID: 42, MediaType: "tv", TitleUA: "Coven Academy", TitleEN: "Coven Academy", Plot: "Source plot"}
	item := localizationInput(movie, localizationSources{})
	result := ai.BulkTranslateItem{Title: "Coven Academy", Plot: "Український опис."}
	ctx := utils.WithOperation(context.Background(), "metadata_repair", "file_key", utils.FileKey(movie.Filename))
	request := ai.LocalizationRequest{BatchID: "fixture", Provider: "gemini", Model: "fixture-model"}
	update := prepareLocalizationUpdate(movie, item, result, "")
	logLocalizationResult(ctx, update, item, result, localizationSources{title: "tmdb_en-US"}, request, "committed")

	result.Title = "mock-secret"
	logLocalizationResult(ctx, update, item, result, localizationSources{}, request, "stale_snapshot")
	data, err := os.ReadFile(filepath.Join(dir, "app.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("Private")) || bytes.Contains(data, []byte("mock-secret")) || bytes.Contains(data, []byte("Source plot")) {
		t.Fatal("private or unbounded fields appeared in JSONL")
	}
	rows := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want two", len(rows))
	}
	for i, row := range rows {
		decoder := json.NewDecoder(bytes.NewReader(row))
		if token, err := decoder.Token(); token != json.Delim('{') || err != nil {
			t.Fatalf("invalid JSONL: %v %v", token, err)
		}
		event := map[string]any{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				t.Fatal(err)
			}
			name := key.(string)
			if _, duplicate := event[name]; duplicate {
				t.Fatalf("duplicate JSON key %q", name)
			}
			var value any
			if err := decoder.Decode(&value); err != nil {
				t.Fatal(err)
			}
			event[name] = value
		}
		if event["msg"] != "localization_result" || event["file_key"] != utils.FileKey(movie.Filename) ||
			event["batch_id"] != request.BatchID || event["model"] != request.Model || event["provider"] != request.Provider ||
			event["title_outcome"] != "untranslated" || event["plot_outcome"] != "applied" || event["localization_complete"] != false {
			t.Fatalf("incorrect localization audit: %v", event)
		}
		if i == 0 && (event["saved_title"] != movie.TitleUA || event["reason_code"] != "untranslated") {
			t.Fatalf("saved partial result missing: %v", event)
		}
		if i == 1 && (event["saved_title"] != nil || !strings.Contains(event["returned_title"].(string), "redacted")) {
			t.Fatalf("stale result or redaction incorrectly reported: %v", event)
		}
	}
}
