package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/version"
)

type mistralTestTransport struct {
	serverURL string
}

func (t *mistralTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	newReq, err := http.NewRequestWithContext(req.Context(), req.Method, t.serverURL, req.Body)
	if err != nil {
		return nil, err
	}
	newReq.Header = req.Header
	return http.DefaultTransport.RoundTrip(newReq)
}

func TestMistralTextFiltering(t *testing.T) {
	for _, name := range []string{
		"mistral-large-latest", "mistral-large-2411", "mistral-medium-latest",
		"mistral-small-latest", "ministral-8b-latest", "open-mistral-nemo",
		"magistral-medium-latest", "pixtral-large-latest",
	} {
		if !IsMistralTextModel(name) {
			t.Errorf("rejected valid Mistral text model %q", name)
		}
	}
	for _, name := range []string{
		"mistral-embed", "mistral-moderation-latest", "mistral-ocr-latest",
		"codestral-latest", "devstral-small-latest", "voxtral-mini-latest",
		"mathstral-7b-v0.1", "mistral-code-latest", "mistral-vibe-cli-latest",
		"mistral-vibe-cli-fast", "unknown-provider-model",
	} {
		if IsMistralTextModel(name) {
			t.Errorf("accepted non-chat Mistral model %q", name)
		}
	}
}

func TestMistralCascadeRetriesInvalidJSONAndReportsSuccessfulModel(t *testing.T) {
	var models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req mistralChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		models = append(models, req.Model)
		content := "invalid JSON"
		if req.Model == "mistral-small-latest" {
			content = `[{"request_id":"recognition-0","action":"propose","search_title":"Enemy","media_type":"movie"}]`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"content": content}}},
		})
	}))
	defer server.Close()

	client := &Client{
		cfg:               &config.Config{MistralAPIKey: "test"},
		mistralHTTPClient: &http.Client{Transport: &mistralTestTransport{serverURL: server.URL}},
	}
	client.SetMistralModels([]string{"mistral-large-latest", "mistral-small-latest"})

	result, err := client.RecognizeBulk(context.Background(), []FileRecognitionContext{{}})
	if err != nil || len(result) != 1 || result[0].Provider != "mistral" || result[0].Model != "mistral-small-latest" || len(models) != 2 {
		t.Fatalf("result=%+v requests=%v err=%v", result, models, err)
	}
	if client.CallMetrics().Mistral != 2 {
		t.Fatalf("expected Mistral call count=2, got %d", client.CallMetrics().Mistral)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.mistralTranslateFallback(ctx, "prompt"); err != context.Canceled || len(models) != 2 {
		t.Fatalf("cancellation made request: %v", err)
	}
}

func TestModelSelectionSnapshotSurvivesSubsequentChanges(t *testing.T) {
	client := NewClient(&config.Config{
		GeminiModels:  []string{"gemini-2.5-flash"},
		GroqModels:    []string{"openai/gpt-oss-120b"},
		MistralModels: []string{"mistral-large-latest"},
	})
	gemini := []string{"gemini-2.5-pro"}
	groq := []string{"openai/gpt-oss-120b"}
	mistral := []string{"mistral-large-latest", "mistral-small-latest"}
	ctx := WithModelSelection(context.Background(), gemini, groq, mistral)
	gemini[0], groq[0], mistral[0] = "changed", "changed", "changed"
	client.SetModels([]string{"gemini-flash-lite-latest"})
	client.SetMistralModels([]string{"mistral-medium-latest"})

	if got := client.modelsForContext(ctx); len(got) != 1 || got[0] != "gemini-2.5-pro" {
		t.Fatalf("Gemini snapshot=%v", got)
	}
	if got := client.groqModelsForContext(ctx); len(got) != 1 || got[0] != "openai/gpt-oss-120b" {
		t.Fatalf("Groq snapshot=%v", got)
	}
	if got := client.mistralModelsForContext(ctx); len(got) != 2 || got[0] != "mistral-large-latest" {
		t.Fatalf("Mistral snapshot=%v", got)
	}
}

func TestCallMistral_HappyPath(t *testing.T) {
	var gotURL, gotAuth, gotUserAgent string
	var gotReq mistralChatRequest
	client := &Client{
		cfg: &config.Config{MistralAPIKey: "mistral-test-key"},
		mistralHTTPClient: &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
			gotURL = r.URL.String()
			gotAuth = r.Header.Get("Authorization")
			gotUserAgent = r.Header.Get("User-Agent")
			if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
				t.Error(err)
			}
			body := `{
				"usage": {"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20},
				"choices": [{
					"message": {
						"content": "[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Enemy\",\"media_type\":\"movie\"}]"
					}
				}]
			}`
			return httpResp(http.StatusOK, body), nil
		})},
	}

	raw, err := client.callMistral(context.Background(), "test prompt", "mistral-large-latest")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	client.Close()

	if gotURL != mistralChatURL {
		t.Errorf("URL = %q, want %q", gotURL, mistralChatURL)
	}
	if gotAuth != "Bearer mistral-test-key" {
		t.Errorf("Authorization = %q, want Bearer mistral-test-key", gotAuth)
	}
	if gotUserAgent != "MovieList/"+version.Current {
		t.Errorf("User-Agent = %q, want %q", gotUserAgent, "MovieList/"+version.Current)
	}
	if gotReq.Model != "mistral-large-latest" || gotReq.MaxTokens != 4096 || gotReq.Temperature != 0.1 {
		t.Errorf("unexpected request payload: %+v", gotReq)
	}

	var results []RecognizedTitle
	if err := json.Unmarshal([]byte(raw), &results); err != nil {
		t.Fatalf("returned content is not valid JSON: %v", err)
	}
	if len(results) != 1 || results[0].SearchTitle != "Enemy" {
		t.Fatalf("unexpected results: %+v", results)
	}
	if client.CallMetrics().Mistral != 1 {
		t.Errorf("CallMetrics().Mistral = %d, want 1", client.CallMetrics().Mistral)
	}
}

func TestCallMistral_Non200ErrorAndRetryAfter(t *testing.T) {
	client := &Client{
		cfg: &config.Config{MistralAPIKey: "mistral-secret-key"},
		mistralHTTPClient: &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
			return httpResp(
				http.StatusTooManyRequests,
				`{"message":"rate limit exceeded for mistral-secret-key"}`,
				"Retry-After", "45",
			), nil
		})},
	}

	_, err := client.callMistral(context.Background(), "test prompt", "mistral-large-latest")
	if err == nil {
		t.Fatal("expected error for HTTP 429, got nil")
	}
	var httpErr *providerHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("expected *providerHTTPError, got %T: %v", err, err)
	}
	if httpErr.provider != "mistral" || httpErr.status != http.StatusTooManyRequests || httpErr.retryAfter != "45" {
		t.Fatalf("unexpected providerHTTPError: %+v", httpErr)
	}
	if strings.Contains(err.Error(), "mistral-secret-key") || strings.Contains(err.Error(), "rate limit exceeded") {
		t.Errorf("error leaked raw provider message: %v", err)
	}
}

func TestCallMistral_NetworkTimeout(t *testing.T) {
	client := &Client{
		cfg: &config.Config{MistralAPIKey: "mistral-test-key"},
		mistralHTTPClient: &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
			return nil, timeoutNetError{}
		})},
	}

	_, err := client.callMistral(context.Background(), "test prompt", "mistral-large-latest")
	var timeoutErr *providerTimeoutError
	if !errors.As(err, &timeoutErr) || timeoutErr.provider != "mistral" {
		t.Fatalf("expected *providerTimeoutError for mistral, got %T: %v", err, err)
	}
}

func TestCallMistral_EmptyAPIKey(t *testing.T) {
	client := &Client{
		cfg:               &config.Config{MistralAPIKey: ""},
		mistralHTTPClient: &http.Client{},
	}
	_, err := client.callMistral(context.Background(), "test", "mistral-large-latest")
	if err == nil || !strings.Contains(err.Error(), "API key not configured") {
		t.Fatalf("expected missing key error, got: %v", err)
	}
}

func TestCallMistral_CancelledContext(t *testing.T) {
	reached := false
	client := &Client{
		cfg: &config.Config{MistralAPIKey: "test-key"},
		mistralHTTPClient: &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
			reached = true
			return httpResp(http.StatusOK, `{}`), nil
		})},
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := client.callMistral(ctx, "test", "mistral-large-latest"); !errors.Is(err, context.Canceled) || reached {
		t.Fatalf("expected context.Canceled without transport call, err=%v reached=%t", err, reached)
	}
}

func TestThreeProviderCascadeGeminiToGroqToMistral(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})).With("log_schema_version", 2))
	t.Cleanup(func() { slog.SetDefault(prev) })

	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	c, _ := newFakeClockClient(&config.Config{
		GeminiAPIKey:  "k-gemini",
		GeminiModels:  []string{"gemini-2.5-flash"},
		GroqAPIKey:    "k-groq",
		GroqModels:    []string{"openai/gpt-oss-120b"},
		MistralAPIKey: "k-mistral",
		MistralModels: []string{"mistral-large-latest"},
	}, start)

	var order []string
	c.httpClient = &http.Client{Transport: geminiTestTransport(func(*http.Request) (*http.Response, error) {
		order = append(order, "gemini")
		return httpResp(http.StatusServiceUnavailable, `{"error":{"code":503}}`), nil
	})}
	c.groqHTTPClient = &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
		order = append(order, "groq")
		return httpResp(http.StatusTooManyRequests, `{"error":"rate_limit"}`, "Retry-After", "60"), nil
	})}
	c.mistralHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		order = append(order, "mistral")
		var req mistralChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Messages[0].Content, "Localize metadata") {
			return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"filename\":\"a.mkv\",\"title\":\"Сигнал\",\"plot\":\"Опис\"}]"}}]}`), nil
		}
		return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Signal\"}]"}}]}`), nil
	})}

	// 1. Recognition falls through Gemini -> Groq -> Mistral.
	rows, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}})
	if err != nil || len(rows) != 1 || rows[0].Provider != "mistral" || rows[0].Model != "mistral-large-latest" {
		t.Fatalf("recognition failed: rows=%+v err=%v", rows, err)
	}
	if !slices.Equal(order, []string{"gemini", "groq", "mistral"}) {
		t.Fatalf("recognition provider order = %v, want [gemini groq mistral]", order)
	}

	// 2. Subsequent localization skips cooled-down Gemini and Groq and hits Mistral directly.
	order = nil
	items, err := c.TranslateBulk(context.Background(), []BulkTranslateItem{{Filename: "a.mkv", Title: "Signal", Plot: "Plot"}})
	if err != nil || len(items) != 1 || items[0].Title != "Сигнал" {
		t.Fatalf("localization failed: items=%+v err=%v", items, err)
	}
	if !slices.Equal(order, []string{"mistral"}) {
		t.Fatalf("expected localization to jump directly to Mistral while Gemini & Groq cool down, got %v", order)
	}
	if metrics := c.CallMetrics(); metrics.GeminiGenerate != 1 || metrics.Groq != 1 || metrics.Mistral != 2 {
		t.Fatalf("unexpected call metrics: %+v", metrics)
	}

	// 3. Verify structured logs include mistral provider and gemini->groq->mistral fallbacks.
	var sawMistralGen, sawGeminiToGroq, sawGroqToMistral bool
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["msg"] == "api_request_completed" && entry["provider"] == "mistral" {
			sawMistralGen = true
		}
		if entry["msg"] == "ai_fallback" {
			if entry["from_provider"] == "gemini" && entry["to_provider"] == "groq" {
				sawGeminiToGroq = true
			}
			if entry["from_provider"] == "groq" && entry["to_provider"] == "mistral" {
				sawGroqToMistral = true
			}
		}
	}
	if !sawMistralGen || !sawGeminiToGroq || !sawGroqToMistral {
		t.Fatalf("missing structured events: mistralGen=%t gemini->groq=%t groq->mistral=%t", sawMistralGen, sawGeminiToGroq, sawGroqToMistral)
	}
}

func TestCallMistral_ContentPartsArrayWithThinking(t *testing.T) {
	body := `{
		"usage": {"prompt_tokens": 25, "completion_tokens": 40, "total_tokens": 65},
		"choices": [{
			"finish_reason": "stop",
			"message": {
				"role": "assistant",
				"content": [
					{
						"type": "thinking",
						"thinking": [{"type": "text", "text": "Matching candidate movie:42 against filename."}],
						"closed": true
					},
					{
						"type": "text",
						"text": "[{\"request_id\":\"r0\",\"action\":\"select\",\"candidate\":\"movie:42\"}]"
					}
				]
			}
		}]
	}`
	client := &Client{
		cfg: &config.Config{MistralAPIKey: "mistral-test-key", MistralModels: []string{"mistral-large-latest"}},
		mistralHTTPClient: &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
			return httpResp(http.StatusOK, body), nil
		})},
	}

	inputs := []FileRecognitionContext{
		{RequestID: "r0", RecognitionEvidence: tmdb.RecognitionEvidence{Candidates: []tmdb.RecognitionOption{{Identity: "movie:42"}}}},
	}
	rows, err := client.RecognizeBulk(context.Background(), inputs)
	if err != nil || len(rows) != 1 || rows[0] == nil || rows[0].Action != "select" || rows[0].Candidate != "movie:42" || rows[0].Provider != "mistral" {
		t.Fatalf("expected structured content-part array to parse cleanly, rows=%+v err=%v", rows, err)
	}
}

func TestCallMistral_HTTP200InvalidAndEmptyDiagnostics(t *testing.T) {
	cases := []struct {
		name           string
		body           string
		wantParseError string
		wantFinish     string
		wantShape      string
	}{
		{
			name:           "invalid_json_with_secret",
			body:           `{"error":"unexpected HTML mistral-secret-key Bearer tok123`,
			wantParseError: "json_syntax_error@",
		},
		{
			name:           "empty_choices",
			body:           `{"id":"cmpl-1","choices":[]}`,
			wantParseError: "empty_choices",
		},
		{
			name:           "thinking_only_content_array",
			body:           `{"choices":[{"finish_reason":"length","message":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"still reasoning mistral-secret-key"}]}]}}]}`,
			wantParseError: "empty_content",
			wantFinish:     "length",
			wantShape:      "array",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(prev) })

			client := &Client{
				cfg: &config.Config{MistralAPIKey: "mistral-secret-key"},
				mistralHTTPClient: &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
					return httpResp(http.StatusOK, tc.body), nil
				})},
			}

			_, err := client.callMistral(context.Background(), "prompt", "mistral-large-latest")
			if err == nil {
				t.Fatal("expected error for invalid/empty HTTP 200 response")
			}
			if strings.Contains(err.Error(), "mistral-secret-key") {
				t.Fatalf("error leaked secret: %v", err)
			}
			logText := logs.String()
			if strings.Contains(logText, "mistral-secret-key") || strings.Contains(logText, "tok123") {
				t.Fatalf("logs leaked secret: %s", logText)
			}

			var apiEvent, diagEvent map[string]any
			for line := range strings.SplitSeq(strings.TrimSpace(logText), "\n") {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatal(err)
				}
				switch entry["msg"] {
				case "api_request_completed":
					apiEvent = entry
				case "ai_provider_response_diagnostic":
					diagEvent = entry
				}
			}
			if apiEvent == nil || diagEvent == nil {
				t.Fatalf("missing expected log events: api=%v diag=%v", apiEvent, diagEvent)
			}
			gotParseErr, _ := apiEvent["parse_error"].(string)
			if !strings.HasPrefix(gotParseErr, tc.wantParseError) {
				t.Fatalf("parse_error = %q, want prefix %q (event=%v)", gotParseErr, tc.wantParseError, apiEvent)
			}
			if tc.wantFinish != "" && apiEvent["finish_reason"] != tc.wantFinish {
				t.Fatalf("finish_reason = %v, want %q", apiEvent["finish_reason"], tc.wantFinish)
			}
			if tc.wantShape != "" && apiEvent["content_shape"] != tc.wantShape {
				t.Fatalf("content_shape = %v, want %q", apiEvent["content_shape"], tc.wantShape)
			}
		})
	}
}

func TestMistralTechnicalSlotsFallbackTimeoutBudget(t *testing.T) {
	var mistralBudget time.Duration
	client := &Client{
		cfg: &config.Config{
			GroqAPIKey:    "k-groq",
			GroqModels:    []string{"openai/gpt-oss-120b"},
			MistralAPIKey: "k-mistral",
			MistralModels: []string{"mistral-large-latest"},
		},
		groqHTTPClient: &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
			// Deliver r0 cleanly and omit r1 so technical_slots fallback triggers for N=1.
			return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"request_id\":\"r0\",\"action\":\"abstain\"}]"}}]}`), nil
		})},
		mistralHTTPClient: &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
			if deadline, ok := r.Context().Deadline(); ok {
				mistralBudget = time.Until(deadline)
			}
			return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"request_id\":\"r1\",\"action\":\"propose\",\"search_title\":\"Signal\"}]"}}]}`), nil
		})},
	}

	rows, err := client.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "r0"}, {RequestID: "r1"}})
	if err != nil || len(rows) != 2 || rows[0] == nil || rows[1] == nil || rows[1].Provider != "mistral" {
		t.Fatalf("technical_slots fallback failed: rows=%+v err=%v", rows, err)
	}
	want := computeAttemptTimeout("technical_slots", 1)
	if mistralBudget < want-2*time.Second || mistralBudget > want+time.Second {
		t.Fatalf("technical_slots Mistral budget = %v, want around %v", mistralBudget, want)
	}
}
