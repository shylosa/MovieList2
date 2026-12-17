package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
)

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
