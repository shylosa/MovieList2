package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joho/godotenv"
	"movielist-app/internal/ai"
	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

// --- app_getaimodels_test.go ---

type rewriteTransport struct {
	base   http.RoundTripper
	scheme string
	host   string
}

func TestMistralCatalogExplainsInvalidKeyWithoutExposingResponse(t *testing.T) {
	app := NewApp()
	app.ctx = context.Background()
	app.cfg = &config.Config{MistralAPIKey: "private-key", MistralModels: []string{"mistral-large-latest"}}
	app.discoveredMistralModels = []string{"mistral-large-latest"}
	app.aiModelsHTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"message":"Unauthorized: private-key"}`))}, nil
	})}
	catalog, err := app.GetMistralModelCatalog()
	if err == nil || !strings.Contains(err.Error(), "MISTRAL_API_KEY") || !strings.Contains(err.Error(), "перезапустіть") {
		t.Fatalf("missing actionable error: %v", err)
	}
	if strings.Contains(err.Error(), "private-key") || strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("remote response exposed: %v", err)
	}
	if len(catalog.Current) != 1 || catalog.Current[0] != "mistral-large-latest" || len(app.discoveredMistralModels) != 1 {
		t.Fatal("failed catalog changed model selections")
	}
}

func TestModelSelectionsLocalAndCatalogFailurePreservesSelection(t *testing.T) {
	dir := t.TempDir()
	db, err := storage.New(filepath.Join(dir, "models.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx, app.db = ctx, db
	app.cfg = &config.Config{BaseDir: dir, SettingsPath: config.SettingsFilePath(dir), GeminiAPIKey: "fake", MistralAPIKey: "secret", MistralModels: []string{"mistral-large-latest"}, GeminiModels: []string{"gemini-2.5-flash", "gemini-2.5-pro"}}
	var calls atomic.Int32
	app.aiModelsHTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.URL.String() != "https://api.mistral.ai/v1/models" || req.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected catalog request: %s auth=%s", req.URL.String(), req.Header.Get("Authorization"))
		}
		return &http.Response{
			StatusCode: 200,
			Body: io.NopCloser(strings.NewReader(`{"data":[
				{"id":"mistral-large-latest","capabilities":{"completion_chat":true}},
				{"id":"mistral-medium-latest","capabilities":{"completion_chat":true}},
				{"id":"mistral-small-latest","capabilities":{"completion_chat":true}},
				{"id":"mistral-embed","capabilities":{"completion_chat":false}},
				{"id":"mistral-ocr-latest","capabilities":{"completion_chat":true}},
				{"id":"codestral-latest","capabilities":{"completion_chat":true}}
			]}`)),
			Header: make(http.Header),
		}, nil
	})}
	if len(app.GetModelSelections()["gemini"].Current) != 2 || calls.Load() != 0 {
		t.Fatal("opening settings called API")
	}
	if err := app.SetAIModels([]string{"gemini-2.5-pro", "gemini-2.5-flash"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("save called API")
	}
	catalog, err := app.GetMistralModelCatalog()
	if err != nil || len(catalog.Available) != 3 || !slices.Contains(catalog.Available, "mistral-large-latest") {
		t.Fatalf("catalog=%+v err=%v", catalog, err)
	}
	if err := app.SetProviderModels("mistral", []string{"mistral-medium-latest", "mistral-large-latest"}); err != nil {
		t.Fatal(err)
	}
	if err := app.SetProviderModels("mistral", []string{"mistral-embed"}); err == nil {
		t.Fatal("accepted embedding model")
	}
	if err := app.SetProviderModels("mistral", nil); err == nil {
		t.Fatal("accepted empty cascade")
	}
	app.aiModelsHTTPClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("secret")), Header: make(http.Header)}, nil
	})
	_, err = app.GetMistralModelCatalog()
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsafe error=%v", err)
	}
	if got := app.configuredMistralModels(); len(got) != 2 || got[0] != "mistral-medium-latest" {
		t.Fatalf("selection lost: %v", got)
	}
	// An unavailable configured model can still be retained or reordered.
	app.discoveredMistralModels = nil
	if err := app.SetProviderModels("mistral", []string{"mistral-large-latest", "mistral-medium-latest"}); err != nil {
		t.Fatal(err)
	}
	cfg2, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg2.MistralAPIKey = "secret"
	app2 := NewApp()
	app2.ctx, app2.db, app2.cfg = ctx, db, cfg2
	if got := app2.GetModelSelections()["mistral"].Current; len(got) != 2 || got[0] != "mistral-large-latest" {
		t.Fatalf("restart selection=%v", got)
	}
}

func TestAIModelCatalogSeparatesAndPersistsSelection(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-embedding-001","supportedGenerationMethods":["embedContent"]}]}`)
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	dir := t.TempDir()
	db, err := storage.New(filepath.Join(dir, "models.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx, app.db = context.Background(), db
	app.cfg = &config.Config{BaseDir: dir, SettingsPath: config.SettingsFilePath(dir), GeminiAPIKey: "fake", GeminiModels: []string{"gemini-2.5-flash"}}
	app.aiModelsHTTPClient = &http.Client{Transport: &rewriteTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host}}
	catalog, err := app.GetAIModelCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Current) != 1 || catalog.Current[0] != "gemini-2.5-flash" || len(catalog.Available) != 2 {
		t.Fatalf("catalog=%+v", catalog)
	}
	if err := app.SetAIModels([]string{"gemini-2.5-pro"}); err != nil {
		t.Fatal(err)
	}
	if got := app.configuredGeminiModels(); len(got) != 1 || got[0] != "gemini-2.5-pro" {
		t.Fatalf("persisted=%v", got)
	}
}

func TestAIModelCatalogSeparatesCurrentAndAvailableAndPersistsSelection(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-embedding-001","supportedGenerationMethods":["embedContent"]}]}`)
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	dir := t.TempDir()
	db, err := storage.New(filepath.Join(dir, "models.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx, app.db = ctx, db
	app.cfg = &config.Config{BaseDir: dir, SettingsPath: config.SettingsFilePath(dir), GeminiAPIKey: "fake", GeminiModels: []string{"gemini-2.5-flash"}}
	app.aiModelsHTTPClient = &http.Client{Transport: &rewriteTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host}}
	catalog, err := app.GetAIModelCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Current) != 1 || catalog.Current[0] != "gemini-2.5-flash" || len(catalog.Available) != 2 {
		t.Fatalf("catalog=%+v", catalog)
	}
	if err := app.SetAIModels([]string{"gemini-2.5-pro"}); err != nil {
		t.Fatal(err)
	}
	if got := app.configuredGeminiModels(); len(got) != 1 || got[0] != "gemini-2.5-pro" {
		t.Fatalf("persisted=%v", got)
	}
}

func (r *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	newReq := req.Clone(req.Context())
	newReq.URL.Scheme = r.scheme
	newReq.URL.Host = r.host
	return r.base.RoundTrip(newReq)
}

func TestGetAIModels_ReturnsGeminiModels(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent"]},{"name":"models/other","supportedGenerationMethods":["generateContent"]}]}`)
	})

	srv := httptest.NewServer(handler)
	defer srv.Close()

	// safe to ignore: httptest.Server always provides a valid URL.
	u, _ := url.Parse(srv.URL)

	app := NewApp()
	app.cfg = &config.Config{GeminiAPIKey: "fake-key"}
	app.aiModelsHTTPClient = &http.Client{Transport: &rewriteTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host}}

	names, err := app.GetAIModels()
	if err != nil {
		t.Fatalf("GetAIModels error: %v", err)
	}

	found := false
	for _, n := range names {
		if n == "gemini-2.5-flash" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected gemini model in names: %v", names)
	}
}

func TestGeminiModelDiscoveryFilteringAndConfiguredOrder(t *testing.T) {
	discovered := map[string]bool{"gemini-flash-lite-latest": true, "gemini-2.5-flash": true}
	got := selectConfiguredGeminiModels([]string{"missing", "gemini-2.5-flash", "gemini-flash-lite-latest"}, discovered)
	want := []string{"gemini-2.5-flash", "gemini-flash-lite-latest"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("selected models = %v; want %v", got, want)
	}
	for _, tc := range []struct {
		name    string
		methods []string
		want    bool
	}{
		{"gemini-2.5-flash", []string{"generateContent"}, true},
		{"gemini-2.5-pro", []string{"generateContent"}, true},
		{"gemini-3.1-pro-preview", []string{"generateContent"}, false},
		{"gemini-2.5-flash-preview-tts", []string{"generateContent"}, false},
		{"gemini-3.5-transcribe", []string{"generateContent"}, false},
		{"gemini-embedding-001", []string{"embedContent"}, false},
		{"gemini-2.5-flash", []string{"countTokens"}, false},
	} {
		if got := isUsableGeminiModel(tc.name, tc.methods); got != tc.want {
			t.Errorf("isUsableGeminiModel(%q) = %v; want %v", tc.name, got, tc.want)
		}
	}
}

func TestGeminiDiscoveryMatchesPrefixedConfiguredID(t *testing.T) {
	configured := []string{"models/gemini-4-neon", "gemini-2.5-flash"}
	discovered := map[string]bool{"gemini-2.5-flash": true, "gemini-4-neon": true}
	if got := selectConfiguredGeminiModels(configured, discovered); !slices.Equal(got, configured) {
		t.Fatalf("selected models = %v; want %v", got, configured)
	}
}

func TestGetAIModels_MistralOnlyMode(t *testing.T) {
	app := NewApp()
	app.cfg = &config.Config{
		GeminiAPIKey:  "",
		MistralAPIKey: "test-mistral-key",
	}

	names, err := app.GetAIModels()
	if err != nil {
		t.Fatalf("expected no error in Mistral-only mode, got: %v", err)
	}
	if !slices.Equal(names, config.DefaultMistralModels()) {
		t.Errorf("expected %v, got: %v", config.DefaultMistralModels(), names)
	}
}

func TestGetAIModels_NoKeysConfigured(t *testing.T) {
	app := NewApp()
	app.cfg = &config.Config{
		GeminiAPIKey:  "",
		GroqAPIKey:    "",
		MistralAPIKey: "",
	}

	_, err := app.GetAIModels()
	if err == nil {
		t.Fatal("expected error when no AI keys configured, got nil")
	}
}

func TestGetAIModelsDiscoveryFailureUsesConfiguredFallback(t *testing.T) {
	app := NewApp()
	app.cfg = &config.Config{GeminiAPIKey: "fake", GeminiModels: []string{"gemini-2.5-pro", "gemini-2.5-flash"}}
	app.aiModelsHTTPClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	})}
	names, err := app.GetAIModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "gemini-2.5-pro" || names[1] != "gemini-2.5-flash" {
		t.Fatalf("fallback models = %v", names)
	}
}

func TestGeminiDiscoveryCompatibility(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.New(filepath.Join(dir, "models.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.ctx, app.db = ctx, db
	app.cfg = &config.Config{BaseDir: dir, SettingsPath: config.SettingsFilePath(dir), GeminiAPIKey: "fixture", GeminiModels: []string{"gemini-2.5-flash"}}
	const fixture = `{"models":[
		{"name":"models/gemini-4-neon","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-4-carbon","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-4-hydrogen","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-flash-lite-latest","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-fixture-future","supportedGenerationMethods":["countTokens","generateContent"]},
		{"name":"models/gemini-flash-embedding","supportedGenerationMethods":["embedContent"]},
		{"name":"models/gemini-flash-tts","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-flash-image","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-fixture-video","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-flash-live","supportedGenerationMethods":["bidiGenerateContent"]},
		{"name":"models/gemini-flash-robotics","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-flash-computer-use","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-fixture-count-only","supportedGenerationMethods":["countTokens"]},
		{"name":"models/gemini-flash-preview","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-flash-exp","supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-flash-missing"},
		{"name":"models/gemini-flash-empty","supportedGenerationMethods":[]},
		{"name":"models/other-flash","supportedGenerationMethods":["generateContent"]}
	]}`
	requests := 0
	offline := false
	app.aiModelsHTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.Method != http.MethodGet || req.URL.Path != "/v1beta/models" {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		if offline {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fixture)), Header: make(http.Header)}, nil
	})}
	catalog, err := app.GetAIModelCatalog()
	if err != nil {
		t.Fatal(err)
	}
	wantAvailable := []string{"gemini-2.5-flash", "gemini-2.5-pro", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon", "gemini-fixture-future", "gemini-flash-exp", "gemini-flash-lite-latest"}
	t.Logf("catalog=%v discovery_http=%d", catalog.Available, requests)
	if !slices.Equal(catalog.Available, wantAvailable) {
		t.Errorf("catalog=%v, want %v", catalog.Available, wantAvailable)
	}
	if !slices.Equal(catalog.Current, app.cfg.GeminiModels) || requests != 1 {
		t.Fatalf("current=%v discovery_http=%d", catalog.Current, requests)
	}
	wantSelected := []string{"gemini-4-neon", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-fixture-future", "gemini-2.5-flash"}
	if err := app.SetProviderModels("gemini", wantSelected); err != nil {
		t.Fatal(err)
	}
	reopenedCfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopenedCfg.GeminiAPIKey = "fixture"
	reopened := NewApp()
	reopened.ctx, reopened.db, reopened.cfg = ctx, db, reopenedCfg
	offline = true
	reopened.aiModelsHTTPClient = app.aiModelsHTTPClient
	if got := reopened.GetModelSelections()["gemini"].Current; !slices.Equal(got, wantSelected) || requests != 1 {
		t.Fatalf("stored=%v requests=%d", got, requests)
	}
	names, err := reopened.GetAIModels()
	t.Logf("selected=%v discovery_failure_fallback=%v total_discovery_http=%d", wantSelected, names, requests)
	if err != nil || !slices.Equal(names, wantSelected) || requests != 2 {
		t.Fatalf("fallback=%v err=%v requests=%d", names, err, requests)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestModelCatalogDebugLogging(t *testing.T) {
	newTestApp := func() *App {
		a := NewApp()
		a.ctx = context.Background()
		a.cfg = &config.Config{
			GeminiAPIKey:  "k-gemini",
			GroqAPIKey:    "k-groq",
			MistralAPIKey: "k-mistral",
		}
		a.aiModelsHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Path, "/v1beta/models"):
				return &http.Response{
					StatusCode: 200,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{"models":[
						{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent"]},
						{"name":"models/gemini-embedding-001","supportedGenerationMethods":["embedContent"]}
					]}`)),
				}, nil
			case strings.Contains(r.URL.Host, "groq.com"):
				return &http.Response{
					StatusCode: 200,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{"data":[
						{"id":"openai/gpt-oss-120b","active":true},
						{"id":"whisper-large-v3","active":true}
					]}`)),
				}, nil
			default:
				return &http.Response{
					StatusCode: 200,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{"data":[
						{"id":"mistral-large-latest","capabilities":{"completion_chat":true}},
						{"id":"mistral-small-latest","capabilities":{"completion_chat":true}},
						{"id":"mistral-embed","capabilities":{"completion_chat":false}},
						{"id":"codestral-latest","capabilities":{"completion_chat":true}}
					]}`)),
				}, nil
			}
		})}
		return a
	}

	parseCatalogEvents := func(raw string) map[string]map[string]any {
		events := make(map[string]map[string]any)
		for line := range strings.SplitSeq(strings.TrimSpace(raw), "\n") {
			if line == "" {
				continue
			}
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatal(err)
			}
			if entry["msg"] == "ai_model_catalog_fetched" {
				provider, _ := entry["provider"].(string)
				events[provider] = entry
			}
		}
		return events
	}

	toStrings := func(v any) []string {
		raw, _ := v.([]any)
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			s, _ := item.(string)
			out = append(out, s)
		}
		return out
	}

	// 1. DEBUG level logs structured catalog details for all 3 providers.
	var debugBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&debugBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	app := newTestApp()
	if _, err := app.GetAIModelCatalog(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.GetGroqModelCatalog(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.GetMistralModelCatalog(); err != nil {
		t.Fatal(err)
	}

	events := parseCatalogEvents(debugBuf.String())
	if len(events) != 3 {
		t.Fatalf("expected 3 ai_model_catalog_fetched events, got %d: %v", len(events), events)
	}
	for _, tc := range []struct {
		provider    string
		total       float64
		available   []string
		filteredOut []string
	}{
		{"gemini", 2, []string{"gemini-2.5-flash"}, []string{"gemini-embedding-001"}},
		{"groq", 2, []string{"openai/gpt-oss-120b"}, []string{"whisper-large-v3"}},
		{"mistral", 4, []string{"mistral-large-latest", "mistral-small-latest"}, []string{"codestral-latest", "mistral-embed"}},
	} {
		ev, ok := events[tc.provider]
		if !ok {
			t.Fatalf("missing debug event for %s", tc.provider)
		}
		if ev["total_count"] != tc.total ||
			ev["available_count"] != float64(len(tc.available)) ||
			ev["filtered_out_count"] != float64(len(tc.filteredOut)) ||
			!slices.Equal(toStrings(ev["available"]), tc.available) ||
			!slices.Equal(toStrings(ev["filtered_out"]), tc.filteredOut) {
			t.Errorf("%s catalog debug event mismatch: %+v", tc.provider, ev)
		}
	}

	// 2. INFO level omits ai_model_catalog_fetched.
	var infoBuf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&infoBuf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	appInfo := newTestApp()
	if _, err := appInfo.GetMistralModelCatalog(); err != nil {
		t.Fatal(err)
	}
	if got := parseCatalogEvents(infoBuf.String()); len(got) != 0 {
		t.Fatalf("expected no ai_model_catalog_fetched at INFO level, got %+v", got)
	}
}

// --- app_groq_models_test.go ---

func TestGroqCatalogUsesModelsDataAndKeepsSelectionOnFailure(t *testing.T) {
	a := NewApp()
	a.ctx = context.Background()
	a.cfg = &config.Config{GroqAPIKey: "gsk_fake", GroqModels: []string{"openai/gpt-oss-120b"}}
	a.aiModelsHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.groq.com/openai/v1/models" || r.Header.Get("Authorization") != "Bearer gsk_fake" || !strings.HasPrefix(r.Header.Get("User-Agent"), "MovieList/") {
			t.Fatal("incorrect catalog request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"openai/gpt-oss-120b","active":true},{"id":"openai/gpt-oss-20b","active":true},{"id":"whisper-large-v3","active":true},{"id":"llama-old","active":false}]}`))}, nil
	})}
	if got := a.GetModelSelections()["groq"]; len(got.Current) != 1 || !got.Configured {
		t.Fatal("local Groq selections missing")
	}
	catalog, err := a.GetGroqModelCatalog()
	if err != nil || len(catalog.Available) != 2 || catalog.Available[0] != "openai/gpt-oss-120b" {
		t.Fatalf("catalog=%+v err=%v", catalog, err)
	}
	a.aiModelsHTTPClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("gsk_fake"))}, nil
	})
	catalog, err = a.GetGroqModelCatalog()
	if err == nil || strings.Contains(err.Error(), "gsk_fake") || len(catalog.Current) != 1 || len(a.discoveredGroqModels) != 2 {
		t.Fatalf("unsafe failure=%v catalog=%v", err, catalog)
	}
}

func TestLiveGroqModelCatalog(t *testing.T) {
	if os.Getenv("MOVIELIST_LIVE_GROQ") != "1" {
		t.Skip("opt-in read-only Groq catalog")
	}
	env, err := godotenv.Read(".env")
	if err != nil {
		t.Fatal("cannot read local config")
	}
	key := env["GROQ_API_KEY"]
	if key == "" {
		t.Fatal("GROQ_API_KEY not configured")
	}
	a := NewApp()
	a.ctx = context.Background()
	a.cfg = &config.Config{GroqAPIKey: key, GroqModels: []string{"openai/gpt-oss-120b"}}
	catalog, err := a.GetGroqModelCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Available) == 0 {
		t.Fatal("no text models available")
	}
	t.Logf("available text models: %v", catalog.Available)
}

// --- app_ai_correlation_test.go ---

func newRecognitionFixture(t *testing.T, inference http.HandlerFunc) (*App, string) {
	t.Helper()
	a, dir := newTestAppDB(t, nil)
	a.ctx = t.Context()
	a.cfg.MediaFolderPath, a.cfg.PostersDir = dir, t.TempDir()
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
	a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
	a.tmdbClient, a.aiClient = tmdb.NewClient(a.cfg), ai.NewClient(a.cfg)
	server := httptest.NewServer(inference)
	t.Cleanup(server.Close)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	return a, dir
}

func fakeInference(w http.ResponseWriter, response any) {
	payload, _ := json.Marshal(response)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, payload)
}

func readRecognitionInput(t *testing.T, r *http.Request) []ai.FileRecognitionContext {
	t.Helper()
	var envelope struct {
		Contents []struct{ Parts []struct{ Text string } }
	}
	if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil || len(envelope.Contents) != 1 || len(envelope.Contents[0].Parts) != 1 {
		t.Errorf("recognition request envelope: %v", err)
		return nil
	}
	_, payload, ok := strings.Cut(envelope.Contents[0].Parts[0].Text, "Input JSON:\n")
	var input []ai.FileRecognitionContext
	if !ok || json.Unmarshal([]byte(payload), &input) != nil {
		t.Errorf("recognition request input missing")
	}
	return input
}

func fixtureResponse(body string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestRecognitionActionsUseIndependentEvidenceAndReuseDetails(t *testing.T) {
	names := []string{"Signal.2024.mkv", "Beacon.2024.mkv", "Unknown.2024.mkv", "Wrong.2024.mkv", "Abstain.2024.mkv"}
	aiCalls, selectedDetails, proposalSearch, proposalFiltered := 0, 0, 0, 0
	a, dir := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
		aiCalls++
		var output []ai.RecognizedTitle
		for _, slot := range readRecognitionInput(t, r) {
			record := ai.RecognizedTitle{RequestID: slot.RequestID}
			switch slot.OriginalFile {
			case names[0]:
				if len(slot.Candidates) != 1 || slot.Candidates[0].Identity != "movie:42" || !slot.Candidates[0].Verified {
					t.Errorf("selected candidate evidence = %+v", slot.Candidates)
				}
				record.Action, record.Candidate = "select", "movie:42"
			case names[1], names[2]:
				record.Action, record.SearchTitle, record.MediaType = "propose", "Harbor", "movie"
			case names[3]:
				record.Action, record.Candidate = "select", "movie:42"
			case names[4]:
				record.Action = "abstain"
			default:
				t.Errorf("unexpected file %q", slot.OriginalFile)
			}
			output = append([]ai.RecognizedTitle{record}, output...)
		}
		fakeInference(w, output)
	})
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/3/search/movie":
			switch r.URL.Query().Get("query") {
			case "Signal":
				return fixtureResponse(`{"results":[{"id":42,"title":"Unknown Work","release_date":"2024-01-01"}]}`)
			case "Harbor":
				proposalSearch++
				if r.URL.Query().Get("year") == "2024" {
					proposalFiltered++
				}
				return fixtureResponse(`{"results":[{"id":43,"title":"Harbor","release_date":"2024-01-01"}]}`)
			case "Unknown Work":
				t.Error("select repeated Search")
			}
		case "/3/movie/42":
			selectedDetails++
			return fixtureResponse(`{"id":42,"title":"Unknown Work","original_title":"Unknown Work","runtime":90,"release_date":"2024-01-01","alternative_titles":{"titles":[]},"translations":{"translations":[]}}`)
		case "/3/movie/43":
			return fixtureResponse(`{"id":43,"title":"Harbor","original_title":"Harbor","runtime":90,"release_date":"2024-01-01","overview":"??????????? ???? ?????.","alternative_titles":{"titles":[{"title":"Beacon"}]},"translations":{"translations":[]},"credits":{"cast":[]}}`)
		case "/3/movie/43/credits":
			return fixtureResponse(`{"id":43,"cast":[]}`)
		}
		return fixtureResponse(`{"results":[]}`)
	}))
	var paths []string
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	result := a.recognizeAutomaticScan(t.Context(), paths)
	// Both Beacon and Unknown resolve from the year-filtered Harbor page.
	if result.aiAccepted != 2 || result.unresolved != 3 || aiCalls != 1 || selectedDetails != 1 || proposalSearch != 2 || proposalFiltered != 2 {
		t.Fatalf("scan=%+v AI=%d selected details=%d proposed search=%d with year=%d", result, aiCalls, selectedDetails, proposalSearch, proposalFiltered)
	}
	for i, name := range names {
		movie, hint, err := a.db.GetMovieAndReviewCandidate(t.Context(), name)
		wantID, wantHint, wantReview, wantReason := 0, 0, false, ""
		switch i {
		case 0:
			wantHint = 42
			wantReview, wantReason = true, "unresolved"
		case 1:
			wantID = 43
		case 2:
			wantID = 43
			wantReview, wantReason = true, "filename_title_unverified"
		case 3, 4:
			wantReview, wantReason = true, "unresolved"
		}
		if err != nil || movie == nil || movie.TmdbID != wantID || hint.TMDBID != wantHint ||
			movie.NeedsReview != wantReview || movie.ReviewReason != wantReason {
			t.Fatalf("%s movie=%+v hint=%+v err=%v", name, movie, hint, err)
		}
	}
}

func TestIndividualAndBulkSelectWithReview(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprintf("bulk=%t", bulk), func(t *testing.T) {
			const filename = "Signal.2024.mkv"
			calls := 0
			a, _ := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				input := readRecognitionInput(t, r)
				if len(input) != 1 || len(input[0].Candidates) != 2 || !input[0].Candidates[0].Verified {
					t.Errorf("missing typed alternatives: %+v", input)
				}
				fakeInference(w, []map[string]any{{"request_id": "recognition-0", "action": "select",
					"candidate": "movie:42", "year": nil}})
			})
			a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/3/search/movie":
					if r.URL.Query().Get("query") == "Signal" {
						return fixtureResponse(`{"results":[
							{"id":42,"title":"Signal","release_date":"2024-01-01"},
							{"id":43,"title":"Signal","release_date":"2024-01-01"}]}`)
					}
				case "/3/movie/42", "/3/movie/43":
					id := filepath.Base(r.URL.Path)
					return fixtureResponse(fmt.Sprintf(`{"id":%s,"title":"Сигнал","original_title":"Signal","runtime":90,
						"release_date":"2024-01-01","overview":"Достатній український опис.","credits":{"cast":[]},
						"alternative_titles":{"titles":[]},"translations":{"translations":[]}}`, id))
				default:
					if !strings.HasPrefix(r.URL.Path, "/3/search/") {
						t.Errorf("unexpected GET: %s", r.URL.Path)
					}
				}
				return fixtureResponse(`{"results":[]}`)
			}))
			if err := a.db.SaveMovie(t.Context(), storage.Movie{Filename: filename, NeedsReview: true}); err != nil {
				t.Fatal(err)
			}
			if bulk {
				a.FixSelected([]FixRequest{{Filename: filename}})
			} else {
				result := a.FixIndividual(FixRequest{Filename: filename})
				if result.Outcome != "accepted_with_review" || result.Movie == nil || !result.Movie.NeedsReview {
					t.Fatalf("individual outcome: %+v", result)
				}
			}
			movie, hint, err := a.db.GetMovieAndReviewCandidate(t.Context(), filename)
			if err != nil || movie == nil || movie.TmdbID != 42 || !movie.NeedsReview ||
				movie.ReviewReason != "ai_selected_ambiguous" || hint.Valid() || calls != 1 {
				t.Fatalf("committed result: %+v hint=%+v AI=%d err=%v", movie, hint, calls, err)
			}
		})
	}
}

// --- app_recognition_budget_test.go ---

func TestStage261StageDeadlinePersistsOnlyVerifiedResults(t *testing.T) {
	a, dir := newTestAppDB(t, nil)
	a.cfg.MediaFolderPath = dir
	a.cfg.TMDBAPIKey, a.cfg.GeminiAPIKey = "fixture", "fixture"
	a.cfg.GeminiModels = []string{"gemini-3.5-flash", "gemini-2.5-flash"}
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(a.tmdbClient.Close)
	const good, late, confirmed, hinted = "Signal.2024.mkv", "Late.2024.mkv", "Confirmed.2024.mkv", "Hinted.2024.mkv"
	prior := storage.ReviewCandidate{TMDBID: 47, MediaType: "movie", Title: "Earlier verified suggestion", Year: 2024}
	ctx, recognition := startRecognitionLog(t.Context())
	if err := a.db.SaveMoviesBatch(ctx, []storage.Movie{{Filename: confirmed, TmdbID: 43, MediaType: "movie", TitleEN: "Confirmed"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.SaveUnconfirmedRecognition(ctx, []storage.Movie{buildUnresolvedMovie(hinted, hinted)}, nil,
		map[string]storage.ReviewCandidate{hinted: prior}); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(dir, good), filepath.Join(dir, late), filepath.Join(dir, confirmed), filepath.Join(dir, hinted)}
	for i := len(paths); i < 11; i++ {
		paths = append(paths, filepath.Join(dir, fmt.Sprintf("Unstarted %d.mkv", i)))
	}
	var aiCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aiCalls.Add(1)
		results := make([]ai.RecognizedTitle, 10)
		for i := range results {
			results[i] = ai.RecognizedTitle{RequestID: fmt.Sprintf("recognition-%d", i), Action: "abstain"}
		}
		year := 2024
		for i, title := range []string{"Verified Signal", "Late Proposal"} {
			results[i].SearchTitle, results[i].MediaType, results[i].Year = title, "movie", &year
			results[i].Action = "propose"
		}
		body, _ := json.Marshal(results)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, body)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	a.aiClient = ai.NewClient(a.cfg)
	a.tmdbClient.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"results":[]}`
		switch req.URL.Path {
		case "/3/search/movie":
			title := req.URL.Query().Get("query")
			if title != "Verified Signal" && title != "Late Proposal" {
				break
			}
			id := 41
			if title == "Late Proposal" {
				<-req.Context().Done()
				id = 42
			}
			body = fmt.Sprintf(`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"2024-01-01"}]}`, id, title, title)
		case "/3/movie/41":
			body = `{"id":41,"title":"Сигнал","original_title":"Verified Signal","alternative_titles":{"titles":[{"title":"Signal"}]},"translations":{"translations":[]},"release_date":"2024-01-01","overview":"Український опис подій.","credits":{"cast":[]}}`
		case "/3/movie/41/alternative_titles":
			body = `{"id":41,"titles":[]}`
		case "/3/search/tv", "/3/movie/41/credits":
		default:
			t.Errorf("unexpected TMDB request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	stage, cancel := ai.WithStageBudget(ctx, 1700*time.Millisecond)
	defer cancel()
	accepted := a.processAIQueue(ctx, stage, paths, a.aiClient)
	recognition.finish(ctx)
	if aiCalls.Load() != 1 || len(accepted) != 1 || accepted[0] != good || ai.BudgetReason(stage) != "stage_deadline" {
		t.Fatalf("accepted=%v calls=%d budget=%s", accepted, aiCalls.Load(), ai.BudgetReason(stage))
	}
	for key, expected := range map[string]int{good: 41, late: 0, confirmed: 43, hinted: 0} {
		movie, hint, err := a.db.GetMovieAndReviewCandidate(ctx, key)
		if err != nil || movie == nil || movie.TmdbID != expected || (expected == 0 && !movie.NeedsReview) {
			t.Fatalf("%s movie=%+v hint=%+v err=%v", key, movie, hint, err)
		}
		if key == hinted && hint != prior {
			t.Fatalf("B1 hint lost: %+v", hint)
		}
		if expected == 0 && recognitionUnitFor(ctx, key).reason != "stage_deadline" {
			t.Fatalf("%s did not record stage deadline", key)
		}
	}
}

// --- app_r10a_semantic_retry_test.go ---

func TestRecognitionBatchesOfTenAndNoSemanticRetry(t *testing.T) {
	var inputs []int
	a, dir := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
		batch := readRecognitionInput(t, r)
		inputs = append(inputs, len(batch))
		response := make([]ai.RecognizedTitle, len(batch))
		for i, slot := range batch {
			response[i] = ai.RecognizedTitle{RequestID: slot.RequestID, Action: "abstain"}
		}
		fakeInference(w, response)
	})
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return fixtureResponse(`{"results":[]}`)
	}))
	var files []string
	for i := range 11 {
		files = append(files, filepath.Join(dir, fmt.Sprintf("Fixture%02d.2024.mkv", i)))
	}
	result := a.recognizeAutomaticScan(t.Context(), files)
	if !slices.Equal(inputs, []int{10, 1}) || result.unresolved != 11 || result.aiAccepted != 0 {
		t.Fatalf("inputs=%v result=%+v", inputs, result)
	}
}

// --- app_r6_l2_test.go ---

// R6: ai_resolutions — історична таблиця. Фікстури сідають й перевіряються
// сирим SQL, щоб цей файл компілювався і проти бази R5 (A, overlay), і проти R6 (B).

func seedHistoricalL2(t *testing.T, dir, filename, title string, year int, mediaType string, confidence float64, pipelineVersion int) {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.ExecContext(t.Context(), `INSERT INTO ai_resolutions (original_filename, resolved_title, year, media_type, confidence, pipeline_version, provider, model, updated_at) VALUES (?, ?, ?, ?, ?, ?, 'gemini', 'gemini-2.5-flash', '2026-01-01T00:00:00Z')`,
		filename, title, year, mediaType, confidence, pipelineVersion)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
}

func countAIResolutions(t *testing.T, dir string) int {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var n int
	if err := raw.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM ai_resolutions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func deleteMovieRow(t *testing.T, dir, filename string) {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "movies.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(t.Context(), "DELETE FROM movies WHERE filename = ?", filename); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
}

// r6WireFixture — синтетичний TMDB: search за query → body, details за path → body.
type r6WireFixture struct {
	mu      sync.Mutex
	wire    map[string]int
	search  map[string]string // query → results body
	details map[string]string // path → body
	fail500 map[string]bool   // query → HTTP 500
}

func newR6Wire() *r6WireFixture {
	return &r6WireFixture{wire: map[string]int{}, search: map[string]string{}, details: map[string]string{}, fail500: map[string]bool{}}
}

func (f *r6WireFixture) roundTrip(r *http.Request) (*http.Response, error) {
	path, query := r.URL.Path, r.URL.Query().Get("query")
	key := path + " query=" + query
	f.mu.Lock()
	f.wire[key]++
	f.mu.Unlock()
	if f.fail500[query] {
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("fixture outage"))}, nil
	}
	if body, ok := f.details[path]; ok {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	body, ok := f.search[query]
	if !ok {
		body = `{"results":[]}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *r6WireFixture) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wire[key]
}

// r6AIProvider — синтетичний Gemini: на кожен файл у тілі повертає hypothesis із per-mode картою.
type r6AIProvider struct {
	mu     sync.Mutex
	inputs [][]string
	byFile map[string]string // basename → en_title
}

func (p *r6AIProvider) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ":generateContent") {
			t.Errorf("unexpected AI endpoint %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var submitted []string
		var response []map[string]any
		for file, title := range p.byFile {
			if strings.Contains(string(body), file) {
				i := len(submitted)
				submitted = append(submitted, file)
				response = append(response, map[string]any{
					"request_id": fmt.Sprintf("recognition-%d", i), "action": "propose", "search_title": title, "year": 2024, "media_type": "movie",
				})
			}
		}
		// детермінований порядок: за порядком входу byFile не гарантується, тому сортуємо submitted
		slices.Sort(submitted)
		slices.SortFunc(response, func(a, b map[string]any) int {
			return strings.Compare(fmt.Sprint(a["request_id"]), fmt.Sprint(b["request_id"]))
		})
		p.mu.Lock()
		p.inputs = append(p.inputs, submitted)
		p.mu.Unlock()
		reply, _ := json.Marshal(response)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, reply)
	}
}

func setupR6App(t *testing.T, seed []storage.Movie, wire *r6WireFixture, aiProv *r6AIProvider) (*App, string, context.CancelFunc) {
	t.Helper()
	_, cancel := context.WithCancel(t.Context())
	a, dir := newTestAppDB(t, seed)
	a.cfg.MediaFolderPath = dir
	a.cfg.PostersDir = t.TempDir()
	a.cfg.TMDBAPIKey = "fixture"
	a.cfg.GeminiAPIKey = "fixture"
	a.cfg.GeminiModels = []string{"gemini-2.5-flash"}
	a.tmdbClient = tmdb.NewClient(a.cfg)
	t.Cleanup(func() { a.tmdbClient.Close() })
	a.tmdbClient.SetTransport(roundTripFunc(wire.roundTrip))
	a.aiClient = ai.NewClient(a.cfg)
	a.aiModelsCache = a.cfg.GeminiModels
	server := httptest.NewServer(aiProv.handler(t))
	t.Cleanup(server.Close)
	t.Setenv("GOOGLE_GEMINI_BASE_URL", server.URL)
	return a, dir, cancel
}

// TestR6AutomaticScanWithoutL2 — R6-A: автоматичний шлях A/B.
// B-очікування: NO_MATCH → AI → TMDB-верифікація → commit; ai_resolutions не читається й не пишеться.
func TestR6AutomaticScanWithoutL2(t *testing.T) {
	const alphaFile, charlieFile = "Alpha.2024.mkv", "Charlie.2024.mkv"

	for _, mode := range []string{
		"fresh_no_l2", "l2_hit_divergent_ai", "l2_hit_same_as_ai", "l2_stale_pipeline",
		"l2_low_confidence", "l2_wrong_year", "l2_wrong_type", "confirmed_protected",
		"tmdb_outage", "stop_before_ai", "commit_rollback",
	} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			wire := newR6Wire()
			// Базовий filename-пошук завжди чистий промах, крім окремих режимів.
			wire.search["Alpha Hypothesis"] = `{"results":[{"id":201,"title":"Alpha Hypothesis","original_title":"Alpha Hypothesis","release_date":"2024-01-01"}]}`
			wire.details["/3/movie/201"] = `{"id":201,"title":"Українська назва","original_title":"Alpha Hypothesis","alternative_titles":{"titles":[{"title":"Alpha"}]},"translations":{"translations":[]},"credits":{"cast":[]},"release_date":"2024-01-01","overview":"Український опис."}`
			wire.search["Cached Film"] = `{"results":[{"id":555,"title":"Cached Film","original_title":"Cached Film","release_date":"2024-01-01"}]}`
			wire.details["/3/movie/555"] = `{"id":555,"title":"Кешована назва","original_title":"Cached Film","alternative_titles":{"titles":[{"title":"Alpha"}]},"translations":{"translations":[]},"credits":{"cast":[]},"release_date":"2024-01-01","overview":"Кешований опис."}`
			wire.search["Cached Show"] = `{"results":[{"id":777,"name":"Cached Show","original_name":"Cached Show","first_air_date":"2024-01-01"}]}`
			wire.details["/3/tv/777"] = `{"id":777,"name":"Серіал","original_name":"Cached Show","first_air_date":"2024-01-01","overview":"Опис серіалу."}`

			aiProv := &r6AIProvider{byFile: map[string]string{alphaFile: "Alpha Hypothesis", charlieFile: "Charlie Hypothesis"}}

			var seed []storage.Movie
			file := alphaFile
			l2Seed := ""
			l2Year := 2024
			l2Type := "movie"
			l2Conf := 0.99
			l2PV := 25
			switch mode {
			case "l2_hit_divergent_ai":
				l2Seed = "Cached Film"
				aiProv.byFile[alphaFile] = "Fresh Hypothesis" // TMDB такого не знає → unresolved у B
			case "l2_hit_same_as_ai":
				l2Seed = "Cached Film"
				aiProv.byFile[alphaFile] = "Cached Film"
			case "l2_stale_pipeline":
				l2Seed, l2PV = "Cached Film", 24
			case "l2_low_confidence":
				l2Seed, l2Conf = "Cached Film", 0.10
			case "l2_wrong_year":
				l2Seed, l2Year = "Cached Film", 1999
			case "l2_wrong_type":
				l2Seed, l2Type = "Cached Show", "tv"
			case "confirmed_protected":
				file = charlieFile
				l2Seed = "Cached Film"
				seed = []storage.Movie{{Filename: charlieFile, TmdbID: 900, MediaType: "movie",
					TitleUA: "Підтверджена назва", TitleEN: "Confirmed", Plot: "Підтверджений опис.",
					RecognitionSource: "manual_id", NeedsReview: true, ReviewReason: "fixture", VoteCount: 1}}
				wire.fail500["Charlie"] = true
			case "tmdb_outage":
				l2Seed = "Cached Film"
				wire.fail500["Alpha"] = true
			case "commit_rollback":
				l2Seed = "Cached Film"
			}

			a, dir, cancel2 := setupR6App(t, seed, wire, aiProv)
			defer cancel2()
			if l2Seed != "" {
				seedHistoricalL2(t, dir, file, l2Seed, l2Year, l2Type, l2Conf, l2PV)
			}
			if mode == "commit_rollback" {
				raw, err := sql.Open("sqlite", filepath.Join(dir, "movies.db"))
				if err != nil {
					t.Fatal(err)
				}
				_, err = raw.ExecContext(ctx, `
					CREATE TABLE r6_parent(id INTEGER PRIMARY KEY);
					CREATE TABLE r6_guard(id INTEGER REFERENCES r6_parent(id) DEFERRABLE INITIALLY DEFERRED);
					CREATE TRIGGER r6_abort AFTER INSERT ON movies WHEN NEW.filename = 'Alpha.2024.mkv'
						BEGIN INSERT INTO r6_guard VALUES (1); END;`)
				if err != nil {
					t.Fatal(err)
				}
				if err := raw.Close(); err != nil {
					t.Fatal(err)
				}
			}
			l2Before := countAIResolutions(t, dir)

			path := filepath.Join(dir, file)
			movies, queue, _ := a.processScanResults(ctx, a.runTMDBScan(ctx, []string{path}))
			saveErr := a.saveRecognitionBatch(ctx, movies, "tmdb_scan")
			if mode == "stop_before_ai" {
				cancel()
			}
			accepted := a.processGeminiQueue(ctx, queue, a.aiClient)

			rows, err := a.db.GetAllMovies(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			stored := make(map[string]storage.Movie)
			for _, m := range rows {
				stored[m.Filename] = m
			}
			aiMetrics := a.aiClient.CallMetrics()
			tmdbMetrics := a.tmdbClient.RequestMetrics()
			l2After := countAIResolutions(t, dir)
			cachedSearched := wire.count("/3/search/movie query=Cached Film") + wire.count("/3/search/tv query=Cached Show")
			t.Logf("R6A %s stored=%v queue=%v accepted=%v saveErr=%v aiBatches=%d aiInputs=%v searchHTTP=%d detailsHTTP=%d l2 %d→%d cachedTitleSearched=%d",
				mode, map[string]int{file: stored[file].TmdbID}, queue, accepted, saveErr != nil,
				aiMetrics.RecognitionBatch, aiProv.inputs, tmdbMetrics.SearchCalls, tmdbMetrics.DetailsCalls, l2Before, l2After, cachedSearched)

			// R6 інваріанти B: жодних читань/записів L2 у робочій логіці.
			// (Якщо свіжа AI-гіпотеза випадково збігається з L2-назвою, пошук цієї назви —
			// це верифікація нової гіпотези, а не читання кешу; тому режим із збігом звільнено.)
			if cachedSearched != 0 && aiProv.byFile[file] != l2Seed {
				t.Errorf("R6: історична L2-назва пішла в TMDB-пошук (%d разів)", cachedSearched)
			}
			if l2After != l2Before {
				t.Errorf("R6: ai_resolutions змінено робочою логікою: %d → %d", l2Before, l2After)
			}

			// Очікування B per mode.
			switch mode {
			case "fresh_no_l2":
				if stored[file].TmdbID != 201 || aiMetrics.RecognitionBatch != 1 || len(accepted) != 1 {
					t.Errorf("fresh: stored=%d ai=%d accepted=%v", stored[file].TmdbID, aiMetrics.RecognitionBatch, accepted)
				}
			case "l2_hit_divergent_ai":
				// B: свіжа AI-гіпотеза не верифікується → unresolved, але AI витрачено.
				if stored[file].TmdbID != 0 || aiMetrics.RecognitionBatch != 1 || len(queue) != 1 {
					t.Errorf("divergent: stored=%d ai=%d queue=%v", stored[file].TmdbID, aiMetrics.RecognitionBatch, queue)
				}
			case "l2_hit_same_as_ai":
				// Та сама identity, що й L2 у A, але ціною одного AI inference у B.
				if stored[file].TmdbID != 555 || aiMetrics.RecognitionBatch != 1 {
					t.Errorf("same_as_ai: stored=%d ai=%d", stored[file].TmdbID, aiMetrics.RecognitionBatch)
				}
			case "l2_stale_pipeline", "l2_low_confidence", "l2_wrong_year":
				if stored[file].TmdbID != 201 || aiMetrics.RecognitionBatch != 1 {
					t.Errorf("%s: stored=%d ai=%d", mode, stored[file].TmdbID, aiMetrics.RecognitionBatch)
				}
			case "l2_wrong_type":
				// B: AI-гіпотеза movie верифікується як movie:201; історичний tv-хвіст ігнорується.
				if stored[file].TmdbID != 201 || stored[file].MediaType != "movie" || aiMetrics.RecognitionBatch != 1 {
					t.Errorf("wrong_type: stored=%+v ai=%d", stored[file], aiMetrics.RecognitionBatch)
				}
			case "confirmed_protected":
				m := stored[file]
				if m.TmdbID != 900 || m.TitleUA != "Підтверджена назва" || m.Plot != "Підтверджений опис." ||
					!m.NeedsReview || m.ReviewReason != "fixture" || m.RecognitionSource != "manual_id" {
					t.Errorf("confirmed row damaged: %+v", m)
				}
				if aiMetrics.RecognitionBatch != 0 || len(queue) != 0 {
					t.Errorf("outage path must not reach AI: ai=%d queue=%v", aiMetrics.RecognitionBatch, queue)
				}
			case "tmdb_outage":
				if stored[file].TmdbID != 0 || aiMetrics.RecognitionBatch != 0 || len(queue) != 0 {
					t.Errorf("outage: stored=%d ai=%d queue=%v", stored[file].TmdbID, aiMetrics.RecognitionBatch, queue)
				}
			case "stop_before_ai":
				if len(queue) != 1 || aiMetrics.RecognitionBatch != 0 || len(accepted) != 0 {
					t.Errorf("stop: queue=%v ai=%d accepted=%v", queue, aiMetrics.RecognitionBatch, accepted)
				}
				if ctx.Err() != context.Canceled {
					t.Error("cancellation barrier did not fire")
				}
			case "commit_rollback":
				if _, ok := stored[file]; ok {
					t.Errorf("rolled-back row must not be committed: %+v", stored[file])
				}
				if len(accepted) != 0 {
					t.Errorf("uncommitted AI identity reported accepted: %v", accepted)
				}
			}
		})
	}
}

// TestR6RescanReplaySameDB — №18: повторний scan тієї самої тимчасової SQLite.
// A (R5): після втрати рядка movies історичний L2 відтворює identity без AI.
// B (R6): тем самий результат через свіжу AI-гіпотезу + TMDB-верифікацію, L2 не читається.
func TestR6RescanReplaySameDB(t *testing.T) {
	ctx := context.Background()
	wire := newR6Wire()
	wire.search["Alpha Hypothesis"] = `{"results":[{"id":201,"title":"Alpha Hypothesis","original_title":"Alpha Hypothesis","release_date":"2024-01-01"}]}`
	wire.details["/3/movie/201"] = `{"id":201,"title":"Українська назва","original_title":"Alpha Hypothesis","alternative_titles":{"titles":[{"title":"Alpha"}]},"translations":{"translations":[]},"credits":{"cast":[]},"release_date":"2024-01-01","overview":"Український опис."}`
	aiProv := &r6AIProvider{byFile: map[string]string{"Alpha.2024.mkv": "Alpha Hypothesis"}}

	a, dir, cancel := setupR6App(t, nil, wire, aiProv)
	defer cancel()
	a.diskFileScanner = func(context.Context) ([]string, error) {
		return []string{filepath.Join(dir, "Alpha.2024.mkv")}, nil
	}

	a.RunScan()
	a.wg.Wait()
	first, err := a.db.GetMovieByFilename(ctx, "Alpha.2024.mkv")
	if err != nil || first == nil || first.TmdbID != 201 {
		t.Fatalf("first scan: %+v err=%v", first, err)
	}
	aiAfterFirst := a.aiClient.CallMetrics().RecognitionBatch
	l2AfterFirst := countAIResolutions(t, dir)

	// Імітуємо втрату рядка каталогу (файл повернувся на диск): L2 у A залишається.
	deleteMovieRow(t, dir, "Alpha.2024.mkv")

	a.RunScan()
	a.wg.Wait()
	second, err := a.db.GetMovieByFilename(ctx, "Alpha.2024.mkv")
	if err != nil || second == nil || second.TmdbID != 201 || second.MediaType != "movie" {
		t.Fatalf("rescan: %+v err=%v", second, err)
	}
	aiAfterSecond := a.aiClient.CallMetrics().RecognitionBatch // RunScan скидає метрики на старті
	l2AfterSecond := countAIResolutions(t, dir)
	cachedSearched := wire.count("/3/search/movie query=Cached Film")
	t.Logf("R6A rescan_replay firstID=%d aiAfterFirst=%d l2AfterFirst=%d | rescan ID=%d aiSecondRun=%d l2AfterSecond=%d cachedSearched=%d searchHTTP=%d detailsHTTP=%d",
		first.TmdbID, aiAfterFirst, l2AfterFirst, second.TmdbID, aiAfterSecond, l2AfterSecond, cachedSearched,
		a.tmdbClient.RequestMetrics().SearchCalls, a.tmdbClient.RequestMetrics().DetailsCalls)

	// R6 інваріанти B: повторний scan не читає й не пише L2; identity відновлено через AI+TMDB.
	if l2AfterFirst != 0 || l2AfterSecond != 0 {
		t.Errorf("R6: L2 written during scans: %d → %d", l2AfterFirst, l2AfterSecond)
	}
	if aiAfterSecond != 1 {
		t.Errorf("R6: rescan should spend exactly one fresh AI batch, got %d", aiAfterSecond)
	}
}

// r6CandidateFixture — опис фікстури R6-B.
type r6CandidateFixture struct {
	name        string
	current     *storage.Movie
	seedL2      string // порожній — без історичного L2
	l2PV        int
	manualTitle string
	// results — відповідь сервера за query (порожній масив, якщо немає ключа).
	results map[string]string
	// wantQueries — очікувана послідовність app-level запитів без L2 (всі виконуються, якщо сервер порожній).
	wantQueries []string
	wantIDs     []int
}

// TestR6CandidateSearchWithoutL2 — R6-B: джерела запитів редактора кандидатів.
// B: лише manual / stored_title (TitleEN, TitleUA) / filename / parent; історичний L2 не читається.
func TestR6CandidateSearchWithoutL2(t *testing.T) {
	const filename = "Dir/Name.2024.mkv"
	confirmed := &storage.Movie{Filename: filename, TmdbID: 100, MediaType: "movie", TitleEN: "Alpha", TitleUA: "Альфа", Year: "2024"}
	review := &storage.Movie{Filename: filename, TmdbID: 100, MediaType: "movie", TitleEN: "Alpha", TitleUA: "Альфа", Year: "2024", NeedsReview: true, ReviewReason: "fixture"}
	unresolved := &storage.Movie{Filename: filename, TmdbID: 0, TitleUA: "Unresolved: " + filename, TitleEN: "Unresolved: " + filename, NeedsReview: true, ReviewReason: "unresolved"}

	empty := map[string]string{}
	alphaHit := map[string]string{"Alpha": `{"results":[{"id":201,"title":"Alpha","original_title":"Alpha","release_date":"2024-01-01","popularity":10}]}`}
	manualHit := map[string]string{"Manual Title": `{"results":[{"id":202,"title":"Manual Title","original_title":"Manual Title","release_date":"2024-01-01","popularity":20}]}`}
	l2Hit := map[string]string{"Ghost Alias": `{"results":[{"id":999,"title":"Ghost Alias","original_title":"Ghost Alias","release_date":"2024-01-01"}]}`}
	fiveCap := map[string]string{"Name": `{"results":[{"id":301,"title":"Name 301","release_date":"2024-01-01","popularity":50},{"id":302,"title":"Name 302","release_date":"2024-01-01","popularity":40},{"id":303,"title":"Name 303","release_date":"2024-01-01","popularity":30},{"id":304,"title":"Name 304","release_date":"2024-01-01","popularity":20},{"id":305,"title":"Name 305","release_date":"2024-01-01","popularity":10},{"id":306,"title":"Name 306","release_date":"2024-01-01","popularity":5}]}`}

	fixtures := []r6CandidateFixture{
		{name: "l2_equals_titleEN", current: confirmed, seedL2: "Alpha", l2PV: 25, results: empty, wantQueries: []string{"Alpha", "Альфа", "Name", "Dir"}, wantIDs: nil},
		{name: "l2_equals_titleUA", current: confirmed, seedL2: "Альфа", l2PV: 25, results: empty, wantQueries: []string{"Alpha", "Альфа", "Name", "Dir"}, wantIDs: nil},
		{name: "l2_different_title", current: confirmed, seedL2: "Ghost Alias", l2PV: 25, results: empty, wantQueries: []string{"Alpha", "Альфа", "Name", "Dir"}, wantIDs: nil},
		{name: "l2_wrong_title", current: confirmed, seedL2: "Totally Wrong", l2PV: 25, results: empty, wantQueries: []string{"Alpha", "Альфа", "Name", "Dir"}, wantIDs: nil},
		{name: "l2_other_type_title", current: confirmed, seedL2: "Some Show", l2PV: 25, results: empty, wantQueries: []string{"Alpha", "Альфа", "Name", "Dir"}, wantIDs: nil},
		{name: "l2_stale_pipeline", current: confirmed, seedL2: "Ghost Alias", l2PV: 24, results: empty, wantQueries: []string{"Alpha", "Альфа", "Name", "Dir"}, wantIDs: nil},
		{name: "no_l2", current: confirmed, results: empty, wantQueries: []string{"Alpha", "Альфа", "Name", "Dir"}, wantIDs: nil},
		{name: "unresolved_no_l2", current: unresolved, results: empty, wantQueries: []string{"Name", "Dir"}, wantIDs: nil},
		{name: "unresolved_with_l2_only_source", current: unresolved, seedL2: "Ghost Alias", l2PV: 25, results: l2Hit, wantQueries: []string{"Name", "Dir"}, wantIDs: nil},
		{name: "manual_title_first", current: unresolved, seedL2: "Ghost Alias", l2PV: 25, manualTitle: "Manual Title", results: manualHit, wantQueries: []string{"Manual Title"}, wantIDs: []int{202}},
		{name: "confirmed_needs_review_current_first", current: review, seedL2: "Ghost Alias", l2PV: 25, results: alphaHit, wantQueries: []string{"Alpha"}, wantIDs: []int{100, 201}},
		{name: "five_cap_deterministic", current: nil, seedL2: "Ghost Alias", l2PV: 25, results: fiveCap, wantQueries: []string{"Name"}, wantIDs: []int{301, 302, 303, 304, 305}},
	}

	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			ctx := context.Background()
			var mu sync.Mutex
			var gotQueries []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				query := r.URL.Query().Get("query")
				mu.Lock()
				if len(gotQueries) == 0 || gotQueries[len(gotQueries)-1] != query {
					gotQueries = append(gotQueries, query)
				}
				mu.Unlock()
				// Хіти лише на movie-endpoint, щоб movie/tv не дублювали кандидата.
				if body, ok := fx.results[query]; ok && r.URL.Path == "/3/search/movie" {
					io.WriteString(w, body)
					return
				}
				io.WriteString(w, `{"results":[]}`)
			}))
			defer server.Close()
			u, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}

			dbDir := t.TempDir()
			db, err := storage.New(filepath.Join(dbDir, "movies.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.InitSchema(ctx); err != nil {
				t.Fatal(err)
			}
			if fx.current != nil {
				if err := db.SaveMoviesBatch(ctx, []storage.Movie{*fx.current}); err != nil {
					t.Fatal(err)
				}
			}
			if fx.seedL2 != "" {
				seedHistoricalL2(t, dbDir, filename, fx.seedL2, 2024, "movie", 0.99, fx.l2PV)
			}

			cfg := &config.Config{TMDBAPIKey: "test", PostersDir: t.TempDir()}
			client := tmdb.NewClient(cfg)
			defer client.Close()
			client.SetTransport(&mockTransport{base: http.DefaultTransport, scheme: u.Scheme, host: u.Host})
			app := NewApp()
			app.ctx, app.db, app.tmdbClient = ctx, db, client

			got, err := app.SearchTMDBCandidates(CandidateSearchRequest{Filename: filename, Title: fx.manualTitle, MediaType: "auto"})
			if err != nil {
				t.Fatal(err)
			}
			var ids []int
			for _, c := range got {
				ids = append(ids, c.TMDBID)
			}
			mu.Lock()
			rawQueries := append([]string(nil), gotQueries...)
			mu.Unlock()

			// Фільтруємо транспортний шум транслітерацій: залишаємо лише app-level запити з очікуваного набору.
			allowed := map[string]bool{}
			for _, q := range fx.wantQueries {
				allowed[q] = true
			}
			var queries []string
			for _, q := range rawQueries {
				if allowed[q] {
					queries = append(queries, q)
				}
			}
			t.Logf("R6B %s rawQueries=%v filtered=%v candidates=%v l2Rows=%d", fx.name, rawQueries, queries, ids, countAIResolutions(t, dbDir))

			// R6-B інваріант: L2-only назва не є запитом.
			if fx.seedL2 != "" && !allowed[fx.seedL2] {
				for _, q := range rawQueries {
					if q == fx.seedL2 {
						t.Errorf("R6-B: історична L2-назва %q пішла в пошук кандидатів: %v", q, rawQueries)
					}
				}
			}
			if !slices.Equal(queries, fx.wantQueries) {
				t.Errorf("queries=%v, want %v (raw=%v)", queries, fx.wantQueries, rawQueries)
			}
			if !slices.Equal(ids, fx.wantIDs) {
				t.Errorf("candidate ids=%v, want %v", ids, fx.wantIDs)
			}
			if len(got) > 5 {
				t.Errorf("candidate cap violated: %d", len(got))
			}
		})
	}
}

// --- app_localization_test.go ---

func TestStoredLocalizationSkipsCompletedFallbackAndRetriesFailure(t *testing.T) {
	for _, response := range []string{"stylized", "original", "missing", "invalid", "http_failure"} {
		t.Run(response, func(t *testing.T) {
			movie := storage.Movie{Filename: "original.mkv", TmdbID: 1, MediaType: "movie", TitleUA: "Original", TitleEN: "Original"}
			if response == "stylized" {
				movie.TitleUA, movie.TitleEN = "xXx", "xXx"
			}
			a, dir := newTestAppDB(t, []storage.Movie{movie})
			calls := 0
			previous := http.DefaultTransport
			http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				text := `[]`
				if response == "stylized" {
					text = `[{"filename":"original.mkv","title":"xXx","plot":""}]`
				}
				if response == "original" {
					text = `[{"filename":"original.mkv","title":"Original","plot":""}]`
				}
				if response == "invalid" {
					text = `[{"filename":"original.mkv","title":"Unrelated title","plot":""}]`
				}
				body, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]string{"text": text}}}}}})
				status := http.StatusOK
				if response == "http_failure" {
					status = http.StatusBadRequest
					body = []byte(`{"error":{"code":400,"message":"test failure","status":"INVALID_ARGUMENT"}}`)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
			})
			t.Cleanup(func() { http.DefaultTransport = previous })
			cfg := &config.Config{GeminiAPIKey: "test-key", GeminiModels: []string{"gemini-2.5-flash"}}
			a.aiClient = ai.NewClient(cfg)
			a.localizeStoredMovies(context.Background(), nil)
			if calls != 1 {
				t.Fatalf("first attempt made %d requests", calls)
			}
			if err := a.db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := storage.New(filepath.Join(dir, "movies.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			a.db = db
			a.aiClient = ai.NewClient(cfg)
			a.localizeStoredMovies(context.Background(), nil)
			want := 2
			if response == "stylized" {
				want = 1
			}
			if calls != want {
				t.Fatalf("requests after restart = %d; want %d", calls, want)
			}
			if response == "stylized" {
				// Explicit localization bypasses the automatic-scan completion filter.
				a.aiClient = ai.NewClient(cfg)
				a.processTranslationQueue(context.Background(), []string{movie.Filename}, a.aiClient, nil)
				if calls != 2 {
					t.Fatal("explicit localization did not retry")
				}
			}
		})
	}
}

func TestLocalizationCompletionRequiresUsableResult(t *testing.T) {
	for _, tc := range []struct {
		name, title, plot, returnedTitle, returnedPlot string
		want                                           bool
	}{
		{"original", "Original", "", "Original", "", false},
		{"stylized", "xXx", "", "xXx", "", true},
		{"translated", "Original", "English plot", "Офіційна назва", "Український опис.", true},
		{"missing_title", "Original", "", "", "", false},
		{"rejected_title", "Original", "", "Unrelated", "", false},
		{"missing_plot", "Original", "English plot", "Original", "", false},
		{"foreign_plot", "Original", "English plot", "Original", "English plot", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movie := storage.Movie{TmdbID: 1, TitleUA: tc.title, TitleEN: tc.title, Plot: tc.plot}
			result := ai.BulkTranslateItem{Title: tc.returnedTitle, Plot: tc.returnedPlot}
			update := prepareLocalizationUpdate(movie, localizationInput(movie, localizationSources{}), result, "")
			if got := localizationCompleted(update); got != tc.want {
				t.Fatalf("completed = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestLocalizationRejectsForeignTitlesButKeepsVerifiedIdentity(t *testing.T) {
	base := storage.Movie{Plot: "English source plot", Filename: "fish.mkv", TmdbID: 1757519, MediaType: "movie", TitleUA: "Healthy as a Fish", TitleEN: "Sano come un pesce"}
	for _, title := range []string{"Здоровый как рыба", "Unrelated English Title", base.TitleEN, "Здоровий: Untranslated Subtitle", "<think>reasoning</think>Здоровий як риба", ""} {
		update := prepareLocalizationUpdate(base, localizationInput(base, localizationSources{}), ai.BulkTranslateItem{Title: title, Plot: "Український опис фільму."}, "")
		if update.TitleChanged || update.Movie.TitleUA != base.TitleUA || !update.PlotChanged || update.Movie.TmdbID != base.TmdbID || update.Movie.MediaType != base.MediaType {
			t.Fatalf("unsafe localization accepted or valid plot lost for %q: %+v", title, update)
		}
	}
	for _, title := range []string{"Здоровий, як риба", "Здорова риба"} {
		update := prepareLocalizationUpdate(base, localizationInput(base, localizationSources{}), ai.BulkTranslateItem{Title: title}, "")
		if !update.TitleChanged || update.Movie.TitleUA != title || update.Movie.TmdbID != base.TmdbID {
			t.Fatalf("valid Ukrainian/original title rejected: %+v", update)
		}
	}
	base.TitleUA = "Здоровий, як риба"
	update := prepareLocalizationUpdate(base, localizationInput(base, localizationSources{}), ai.BulkTranslateItem{Title: base.TitleEN}, "")
	if update.TitleChanged || update.Movie.TitleUA != base.TitleUA {
		t.Fatal("trusted Ukrainian title downgraded to original")
	}
}

func TestLocalizationSuccessReportedOnlyAfterCommit(t *testing.T) {
	for _, scenario := range []string{"commit", "write_failure", "stale_identity", "stale_text", "unrelated_change"} {
		t.Run(scenario, func(t *testing.T) {
			before := storage.Movie{Filename: "fish.mkv", TmdbID: 1757519, MediaType: "movie", TitleUA: "Healthy as a Fish", TitleEN: "Sano come un pesce", Year: "2002", VoteCount: 77, NeedsReview: true, ReviewReason: "manual", RecognitionSource: "manual_id"}
			a, _ := newTestAppDB(t, []storage.Movie{before})
			ctx := context.Background()
			networkCalls, success := 0, 0
			previous := http.DefaultTransport
			http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				networkCalls++
				current := before
				switch scenario {
				case "write_failure":
					if err := a.db.Close(); err != nil {
						t.Fatal(err)
					}
				case "stale_identity":
					current.MediaType = "tv"
				case "stale_text":
					current.TitleUA = "Виправлена користувачем назва"
				case "unrelated_change":
					current.NeedsReview = false
					current.VoteCount++
				}
				if current != before {
					if err := a.db.SaveMovie(ctx, current); err != nil {
						t.Fatal(err)
					}
				}
				return localizationGeminiResponse(`[{"filename":"fish.mkv","title":"Здоровий, як риба","plot":""}]`), nil
			})
			t.Cleanup(func() { http.DefaultTransport = previous })
			a.aiClient = ai.NewClient(&config.Config{GeminiAPIKey: "test-key", GeminiModels: []string{"gemini-2.5-flash"}})
			a.eventEmitter = func(_ context.Context, event string, args ...interface{}) {
				if event != "log-message" || !strings.Contains(args[0].(string), "Назву локалізовано") {
					return
				}
				success++
				stored, err := a.db.GetMovieByFilename(ctx, before.Filename)
				if err != nil || stored == nil || stored.TitleUA != "Здоровий, як риба" {
					t.Errorf("success emitted before commit: movie=%+v err=%v", stored, err)
				}
			}
			a.processTranslationQueue(ctx, []string{before.Filename}, a.aiClient, nil)
			wantSuccess := scenario == "commit" || scenario == "unrelated_change"
			if networkCalls != 1 || (success == 1) != wantSuccess {
				t.Fatalf("network calls = %d, success messages = %d", networkCalls, success)
			}
			if scenario == "write_failure" {
				return
			}
			want := before
			switch scenario {
			case "stale_identity":
				want.MediaType = "tv"
			case "stale_text":
				want.TitleUA = "Виправлена користувачем назва"
			case "unrelated_change":
				want.NeedsReview = false
				want.VoteCount++
			}
			if wantSuccess {
				want.TitleUA = "Здоровий, як риба"
			}
			got, err := a.db.GetMovieByFilename(ctx, before.Filename)
			if err != nil || got == nil {
				t.Fatalf("fetch: %v", err)
			}
			want.ID = got.ID
			if *got != want {
				t.Fatalf("got %+v, want %+v", *got, want)
			}
		})
	}
}

func localizationGeminiResponse(text string) *http.Response {
	body, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]string{"text": text}}}}}})
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}
}
func TestOriginalTitleAndTranslatedPlotMessage(t *testing.T) {
	message := localizationSavedMessage(localizationUpdate{Movie: storage.Movie{TitleUA: "xXx", TitleEN: "xXx"}, PlotChanged: true, TitleOutcome: "original_preserved"})
	if !strings.Contains(message, "Опис перекладено") || !strings.Contains(message, "оригінальну назву збережено") || strings.Contains(message, "Назву локалізовано") {
		t.Fatalf("plot-only update described as title translation: %s", message)
	}
}

func TestLocalizationUsesMetadataProvenance(t *testing.T) {
	for _, row := range []struct {
		title, source string
		needs         bool
	}{
		{"Ghosts: The Possession of Button House", tmdb.SourceENLocale, true},
		{"Coven Academy", tmdb.SourceOriginal, true},
		{"Мастер и Маргарита", tmdb.SourceUKLocale, true},
		{"Дом у озера", tmdb.SourceRULocale, true},
		{"Подарок", tmdb.SourceRULocale, true},
		{"Аватар", tmdb.SourceUKTranslation, false},
		{"Форсаж", tmdb.SourceUKLocale, false},
		{"Драма", "catalog", false},
		{"Майстер і Маргарита", tmdb.SourceUKLocale, false},
		{"Будинок біля озера", tmdb.SourceUKLocale, false},
		{"Їжак и мышь", tmdb.SourceUKLocale, true},
	} {
		movie := storage.Movie{TitleUA: row.title, TitleEN: "Foreign original"}
		item := localizationInput(movie, localizationSources{title: row.source})
		if (item.Title != "") != row.needs {
			t.Errorf("%q from %s: requested title %q", row.title, row.source, item.Title)
		}
	}
	if got := utils.LocalizationLanguage("Подарок"); got != utils.LanguageAmbiguousCyrillic {
		t.Errorf("ambiguous Cyrillic classified as %s", got)
	}
	if got := utils.LocalizationLanguage("Їжак, мышь"); got != utils.LanguageRussian {
		t.Errorf("Russian marker after Ukrainian letter classified as %s", got)
	}
}

func TestLocalizationTitleAndPlotPolicies(t *testing.T) {
	for _, row := range []struct {
		original, localized, outcome string
	}{
		{"Ghosts: The Possession of Button House", "Привиди: Одержимість Баттон-хауса", "applied"},
		{"Coven Academy", "Академія відьом", "applied"},
		{"John Wick", "Джон Вік", "applied"},
		{"The Matrix", "Матриця", "applied"},
		{"The Good Shepherd", "Хибна спокуса", "applied"},
		{"xXx", "xXx", "original_preserved"},
		{"HBO", "HBO", "original_preserved"},
		{"iPhone", "iPhone", "original_preserved"},
		{"HBO: Dark Secrets", "HBO: Темні таємниці", "applied"},
		{"HBO: Dark Secrets", "HBO: Dark Secrets", "untranslated"},
		{"Ghosts: The Possession of Button House", "Привиди: The Possession of Button House", "subtitle_untranslated"},
		{"COVEN", "COVEN", "untranslated"},
		{"Дом у озера", "Дом у озера!", "untranslated"},
	} {
		before := storage.Movie{TitleUA: row.original, TitleEN: row.original}
		request := localizationInput(before, localizationSources{title: tmdb.SourceOriginal})
		update := prepareLocalizationUpdate(before, request, ai.BulkTranslateItem{Title: row.localized, Plot: "Вигаданий опис."}, "")
		if update.TitleOutcome != row.outcome || update.Movie.Plot != "" || update.Movie.TitleEN != row.original {
			t.Errorf("%q localization: %+v", row.original, update)
		}
	}
}

func TestLocalizationKeepsTrustedFieldsWithUnsolicitedResponse(t *testing.T) {
	before := storage.Movie{TitleUA: "Аватар", TitleEN: "Avatar", Plot: "English plot"}
	request := localizationInput(before, localizationSources{title: tmdb.SourceUKLocale})
	update := prepareLocalizationUpdate(before, request, ai.BulkTranslateItem{Title: "Інша назва", Plot: "Розповідь про мандрівника."}, "")
	if request.Title != "" || update.Movie.TitleUA != before.TitleUA || !update.PlotChanged || !localizationCompleted(update) {
		t.Fatalf("trusted title did not survive an unsolicited response: %+v, %+v", request, update)
	}
	before.Plot = "Український опис."
	before.TitleUA = "Avatar"
	request = localizationInput(before, localizationSources{})
	update = prepareLocalizationUpdate(before, request, ai.BulkTranslateItem{Title: "Аватар", Plot: "Інший вигаданий опис."}, "")
	if request.Plot != "" || update.Movie.Plot != before.Plot || !update.TitleChanged || !localizationCompleted(update) {
		t.Fatalf("trusted plot did not survive an unsolicited response: %+v, %+v", request, update)
	}
}

// --- app_localization_log_test.go ---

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

// --- app_repair_test.go ---

func TestRepairLocalizationDoesNotSaveLateResponse(t *testing.T) {
	for _, scenario := range []string{"deadline", "cancelled", "changed_identity", "changed_metadata"} {
		t.Run(scenario, func(t *testing.T) {
			before := storage.Movie{Filename: "film.mkv", TmdbID: 42, MediaType: "tv", TitleEN: "Foreign", TitleUA: "Foreign"}
			a := repairTestApp(t, before)
			if scenario == "deadline" {
				ctx, cancel := context.WithTimeout(a.ctx, 150*time.Millisecond)
				t.Cleanup(cancel)
				a.ctx = ctx
			}
			a.repairDetailsFetcher = func(_ context.Context, kind tmdb.MediaType, id int) (*tmdb.MovieInfo, error) {
				return &tmdb.MovieInfo{TMDBID: id, MediaType: kind, TitleUA: "Foreign", TitleEN: "Foreign"}, nil
			}
			want := before
			calls := 0
			a.repairTranslator = func(ctx context.Context, items []ai.BulkTranslateItem) ([]ai.BulkTranslateItem, error) {
				calls++
				switch scenario {
				case "deadline":
					<-ctx.Done()
				case "cancelled":
					a.repairCancel()
				case "changed_identity":
					want.MediaType = "movie"
				case "changed_metadata":
					want.TitleUA = "Назва від користувача"
				}
				if want != before {
					if err := a.db.SaveMovie(ctx, want); err != nil {
						t.Fatal(err)
					}
				}
				return []ai.BulkTranslateItem{{Filename: items[0].Filename, Title: "Українська назва"}}, nil
			}
			result, err := a.RepairMetadata(before.Filename)
			if calls != 1 || result != nil || err == nil {
				t.Fatalf("late result accepted: calls=%d, result=%+v err=%v", calls, result, err)
			}
			got, err := a.db.GetMovieByFilename(context.Background(), before.Filename)
			if err != nil || got == nil {
				t.Fatalf("fetch: %v", err)
			}
			want.ID = got.ID
			if *got != want {
				t.Fatalf("late result changed catalog: %+v", got)
			}
		})
	}
}

func repairTestApp(t *testing.T, movie storage.Movie) *App {
	t.Helper()
	db, err := storage.New(filepath.Join(t.TempDir(), "repair.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.InitSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMoviesBatch(context.Background(), []storage.Movie{movie}); err != nil {
		t.Fatal(err)
	}
	return &App{ctx: context.Background(), db: db}
}

func TestRepairMetadata(t *testing.T) {
	for _, mediaType := range []string{"movie", "tv"} {
		for _, scenario := range []struct {
			name, storedTitle, storedPlot, remoteTitle, remotePlot string
			wantTitle, wantPlot                                    string
			translate                                              bool
			failAI                                                 bool
		}{
			{"complete", "Український фільм", "Це український опис.", "Новий український фільм", "Новий український опис.", "Новий український фільм", "Новий український опис.", false, false},
			{"english title", "English", "Це український опис.", "English", "Це український опис.", "Український фільм", "Це український опис.", true, false},
			{"english plot", "Український фільм", "English plot", "Український фільм", "English plot", "Український фільм", "Перекладений український опис.", true, false},
			{"missing plot", "Український фільм", "", "Український фільм", "English plot", "Український фільм", "Перекладений український опис.", true, false},
			{"stored UA preferred over fallback", "Український фільм", "Це український опис.", "English", "Russian plot ы", "Український фільм", "Це український опис.", false, false},
			{"empty remote preserves existing", "Український фільм", "Це український опис.", "", "", "Український фільм", "Це український опис.", false, false},
			{"AI failure preserves values", "English", "Useful English plot", "English", "New English plot", "English", "Useful English plot", true, true},
			{"no source plot", "Український фільм", "", "Український фільм", "", "Український фільм", "", false, false},
		} {
			t.Run(mediaType+"/"+scenario.name, func(t *testing.T) {
				before := storage.Movie{Filename: "Folder/film.mkv", TmdbID: 42, MediaType: mediaType, TitleUA: scenario.storedTitle, Plot: scenario.storedPlot, Year: "2000", Cast: "Old Actor", RecognitionSource: "manual_id", RecognitionConfidence: .9, VerificationScore: .8, NeedsReview: true, ReviewReason: "test"}
				a := repairTestApp(t, before)
				a.repairDetailsFetcher = func(ctx context.Context, kind tmdb.MediaType, id int) (*tmdb.MovieInfo, error) {
					if id != 42 || string(kind) != mediaType {
						t.Fatal("identity changed")
					}
					return &tmdb.MovieInfo{TMDBID: id, MediaType: kind, TitleUA: scenario.remoteTitle, TitleEN: "Original", Plot: scenario.remotePlot, Year: "2001", Cast: "New Actor", Genres: "Бойовик і пригоди", VoteAverage: 8, VoteCount: 100}, nil
				}
				calls := 0
				a.repairTranslator = func(ctx context.Context, items []ai.BulkTranslateItem) ([]ai.BulkTranslateItem, error) {
					calls++
					if len(items) != 1 {
						t.Fatal("expected one batched translation")
					}
					item := items[0]
					if scenario.remoteTitle == "Український фільм" && item.Title != "" {
						t.Fatal("trusted title sent to AI")
					}
					if scenario.remotePlot == "Це український опис." && item.Plot != "" {
						t.Fatal("trusted plot sent to AI")
					}
					if scenario.failAI {
						return nil, errors.New("AI unavailable")
					}
					return []ai.BulkTranslateItem{{Filename: item.Filename, Title: "Український фільм", Plot: "Перекладений український опис."}}, nil
				}
				result, err := a.RepairMetadata(before.Filename)
				if err != nil {
					t.Fatal(err)
				}
				if (calls > 0) != scenario.translate {
					t.Fatalf("translation calls: %d", calls)
				}
				got, err := a.db.GetMovieByFilename(a.ctx, before.Filename)
				if err != nil {
					t.Fatal(err)
				}
				if got.TitleUA != scenario.wantTitle || got.Plot != scenario.wantPlot {
					t.Fatalf("unexpected localization: %+v", got)
				}
				if got.TmdbID != 42 || got.MediaType != mediaType || got.RecognitionSource != before.RecognitionSource || got.VerificationScore != before.VerificationScore || got.NeedsReview != before.NeedsReview || got.ReviewReason != before.ReviewReason {
					t.Fatalf("recognition changed: %+v", got)
				}
				if got.Year != "2001" || got.Cast != "New Actor" || got.VoteCount != 100 || result.Movie.FileLabel != "Folder" {
					t.Fatalf("metadata not refreshed: %+v", result)
				}
				if scenario.failAI && result.Warning == "" {
					t.Fatal("missing partial failure feedback")
				}
			})
		}
	}
}

func TestRepairMetadataFailuresAndConcurrentChange(t *testing.T) {
	for _, scenario := range []string{"missing id", "invalid type", "TMDB failure", "wrong entity", "concurrent identity", "concurrent metadata", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			before := storage.Movie{Filename: "film.mkv", TmdbID: 42, MediaType: "movie", TitleUA: "Український фільм", Plot: "Це український опис."}
			if scenario == "missing id" {
				before.TmdbID = 0
			}
			if scenario == "invalid type" {
				before.MediaType = ""
			}
			a := repairTestApp(t, before)
			calls := 0
			a.repairDetailsFetcher = func(ctx context.Context, kind tmdb.MediaType, id int) (*tmdb.MovieInfo, error) {
				calls++
				if scenario == "TMDB failure" {
					return nil, errors.New("offline")
				}
				if scenario == "concurrent identity" || scenario == "concurrent metadata" {
					current := before
					if scenario == "concurrent identity" {
						current.TmdbID = 99
					} else {
						current.Plot = "Інший український опис."
					}
					if err := a.db.SaveMoviesBatch(ctx, []storage.Movie{current}); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "cancelled" {
					a.repairCancel()
				}
				if scenario == "wrong entity" {
					id++
				}
				return &tmdb.MovieInfo{TMDBID: id, MediaType: kind, TitleUA: "Новий український фільм", Plot: "Новий український опис."}, nil
			}
			if _, err := a.RepairMetadata(before.Filename); err == nil {
				t.Fatal("expected safe failure")
			}
			if (scenario == "missing id" || scenario == "invalid type") && calls != 0 {
				t.Fatal("invalid identity made a network call")
			}
			got, _ := a.db.GetMovieByFilename(a.ctx, before.Filename)
			if scenario == "concurrent identity" {
				before.TmdbID = 99
			}
			if scenario == "concurrent metadata" {
				before.Plot = "Інший український опис."
			}
			if got.TmdbID != before.TmdbID || got.TitleUA != before.TitleUA || got.Plot != before.Plot || got.MediaType != before.MediaType {
				t.Fatalf("failed repair changed record: %+v", got)
			}
			if a.isScanning || a.repairCancel != nil {
				t.Fatal("operation guard not released")
			}
		})
	}
}

func TestRepairTranslationValidation(t *testing.T) {
	movie := storage.Movie{TitleUA: "English", TitleEN: "Original", Plot: "Keep existing plot"}
	request := ai.BulkTranslateItem{Filename: "a", Title: "English", OriginalTitle: "Original", Plot: "Source"}
	update, _ := applyRepairTranslation(movie, request, []ai.BulkTranslateItem{{Filename: "a", Title: "Український фільм", Plot: "Русский сюжет ы"}}, nil)
	if localizationCompleted(update) || update.Movie.TitleUA != "Український фільм" || update.Movie.Plot != movie.Plot {
		t.Fatalf("partial fields corrupted: %+v", update)
	}
	update, _ = applyRepairTranslation(movie, request, []ai.BulkTranslateItem{{Filename: "other", Plot: "Український опис"}}, nil)
	if localizationCompleted(update) || update.TitleOutcome != "missing_response" || update.Movie != movie {
		t.Fatalf("wrong filename accepted: %+v", update)
	}
	request.Title, request.Plot = "Original", ""
	update, _ = applyRepairTranslation(movie, request, []ai.BulkTranslateItem{{Filename: "a", Title: "Original", Plot: "Вигаданий опис"}}, nil)
	if localizationCompleted(update) || update.TitleOutcome != "untranslated" || update.Movie != movie {
		t.Fatalf("ordinary foreign title completed or unrequested plot changed: %+v", update)
	}
	request.Title, request.OriginalTitle = "xXx", "xXx"
	update, _ = applyRepairTranslation(movie, request, []ai.BulkTranslateItem{{Filename: "a", Title: "xXx", Plot: "Вигаданий опис"}}, nil)
	if !localizationCompleted(update) || update.Movie.TitleUA != "xXx" || update.Movie.Plot != movie.Plot {
		t.Fatalf("stylized original rejected or unrequested plot changed: %+v", update)
	}
	for _, text := range []string{"<think>Український опис</think>", "```Український опис```", "English", "Русский текст ы", ""} {
		update, _ = applyRepairTranslation(movie, ai.BulkTranslateItem{Filename: "a", Title: "English"}, []ai.BulkTranslateItem{{Filename: "a", Title: text}}, nil)
		if localizationCompleted(update) || update.Movie != movie {
			t.Fatalf("invalid translation accepted: %q", text)
		}
	}
}
func TestRepairDuplicateAndShutdownCancellation(t *testing.T) {
	a := repairTestApp(t, storage.Movie{Filename: "a", TmdbID: 42, MediaType: "tv"})
	started := make(chan struct{})
	a.repairDetailsFetcher = func(ctx context.Context, kind tmdb.MediaType, id int) (*tmdb.MovieInfo, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() { _, err := a.RepairMetadata("a"); done <- err }()
	<-started
	if _, err := a.RepairMetadata("a"); err == nil {
		t.Fatal("duplicate accepted")
	}
	a.shutdown(context.Background())
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown did not cancel repair: %v", err)
	}
	if _, err := a.RepairMetadata("a"); err == nil {
		t.Fatal("repair started after shutdown")
	}
}

func TestRepairMetadataEnrichesDisplayFields(t *testing.T) {
	mediaRoot := t.TempDir()
	before := storage.Movie{
		Filename:  "Folder/film.mkv",
		TmdbID:    42,
		MediaType: "movie",
		TitleUA:   "Український фільм",
		Plot:      "Це український опис.",
	}
	a := repairTestApp(t, before)
	a.cfg = &config.Config{MediaFolderPath: mediaRoot}
	a.repairDetailsFetcher = func(_ context.Context, kind tmdb.MediaType, id int) (*tmdb.MovieInfo, error) {
		return &tmdb.MovieInfo{
			TMDBID:      id,
			MediaType:   kind,
			TitleUA:     "Український фільм",
			TitleSource: tmdb.SourceUKLocale,
			Plot:        "Це український опис.",
			PlotSource:  tmdb.SourceUKLocale,
		}, nil
	}

	res, err := a.RepairMetadata(before.Filename)
	if err != nil {
		t.Fatalf("RepairMetadata failed: %v", err)
	}
	if res.Movie.FileLabel != "Folder" {
		t.Fatalf("expected FileLabel=%q, got %q", "Folder", res.Movie.FileLabel)
	}
	wantPath := filepath.Join(mediaRoot, "Folder", "film.mkv")
	if res.Movie.FilePath != wantPath {
		t.Fatalf("expected FilePath=%q, got %q", wantPath, res.Movie.FilePath)
	}
	before.ID = res.Movie.ID
	if changed := repairedFieldNames(before, res.Movie); len(changed) != 0 {
		t.Fatalf("expected file_label/file_path to be ignored in repairedFieldNames, got %v", changed)
	}
}
