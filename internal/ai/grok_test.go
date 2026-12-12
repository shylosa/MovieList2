package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/version"
)

func TestGrokCascadeRetriesInvalidJSONAndReportsSuccessfulModel(t *testing.T) {
	var models []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req grokRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		models = append(models, req.Model)
		content := "invalid JSON"
		if req.Model == "second" {
			content = `[{"request_id":"recognition-0","action":"propose","search_title":"Enemy","media_type":"movie"}]`
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}}}})
	}))
	defer server.Close()
	client := &Client{cfg: &config.Config{GrokAPIKey: "test"}, grokHTTPClient: &http.Client{Transport: &grokTestTransport{serverURL: server.URL}}}
	client.SetGrokModels([]string{"first", "second"})
	result, err := client.RecognizeBulk(context.Background(), []FileRecognitionContext{{}})
	if err != nil || len(result) != 1 || result[0].Model != "second" || len(models) != 2 {
		t.Fatalf("result=%+v requests=%v err=%v", result, models, err)
	}
	if client.CallMetrics().Grok != 2 {
		t.Fatal("request count incorrect")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.grokTranslateFallback(ctx, "prompt"); err != context.Canceled || len(models) != 2 {
		t.Fatalf("cancellation made request: %v", err)
	}
}

func TestModelSelectionSnapshotSurvivesSubsequentChanges(t *testing.T) {
	client := NewClient(&config.Config{GeminiModels: []string{"gemini-2.5-flash"}, GrokModel: "grok-default"})
	gemini, grok := []string{"gemini-2.5-pro"}, []string{"grok-first", "grok-second"}
	ctx := WithModelSelection(context.Background(), gemini, grok)
	gemini[0], grok[0] = "changed", "changed"
	client.SetModels([]string{"gemini-flash-lite-latest"})
	client.SetGrokModels([]string{"grok-new"})
	if got := client.modelsForContext(ctx); len(got) != 1 || got[0] != "gemini-2.5-pro" {
		t.Fatalf("Gemini snapshot=%v", got)
	}
	if got := client.grokModelsForContext(ctx); len(got) != 2 || got[0] != "grok-first" {
		t.Fatalf("Grok snapshot=%v", got)
	}
}

// TestCallGrok_HappyPath verifies that callGrok returns valid content
// when the server responds with a well-formed OpenAI-compatible JSON.
func TestCallGrok_HappyPath(t *testing.T) {
	var gotUserAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUserAgent = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"choices": [{
				"message": {
					"content": "[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Enemy\",\"media_type\":\"movie\"}]"
				}
			}]
		}`))
	}))
	defer server.Close()

	client := &Client{
		cfg:            &config.Config{GrokAPIKey: "test-key"},
		grokHTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: &grokTestTransport{serverURL: server.URL}},
	}

	raw, err := client.callGrok(context.Background(), "test prompt")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	client.Close()
	if gotUserAgent != "MovieList/"+version.Current {
		t.Errorf("User-Agent = %q, want %q", gotUserAgent, "MovieList/"+version.Current)
	}

	// Verify the raw content is valid JSON array
	var results []RecognizedTitle
	if err := json.Unmarshal([]byte(raw), &results); err != nil {
		t.Fatalf("returned content is not valid JSON: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].SearchTitle != "Enemy" {
		t.Errorf("expected search_title 'Enemy', got '%s'", results[0].SearchTitle)
	}
}

func TestCallGrok_ReasoningEffortLow(t *testing.T) {
	var capturedBody []byte

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// safe to ignore: test request body read errors produce an empty body and fail assertions.
		body, _ := io.ReadAll(r.Body)
		capturedBody = body

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"choices": [{
				"message": {
					"content": "[{\"id\":1,\"original_file\":\"test.mkv\",\"en_title\":\"Test\",\"media_type\":\"movie\",\"confidence\":0.9}]"
				}
			}]
		}`))
	}))
	defer server.Close()

	client := &Client{
		cfg:            &config.Config{GrokAPIKey: "test-key"},
		grokHTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: &grokTestTransport{serverURL: server.URL}},
	}

	_, err := client.callGrok(context.Background(), "test prompt")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Verify the request body contains reasoning_effort:"low"
	var reqBody grokRequest
	if err := json.Unmarshal(capturedBody, &reqBody); err != nil {
		t.Fatalf("failed to parse captured request body: %v", err)
	}
	if reqBody.ReasoningEffort != "low" {
		t.Errorf("expected reasoning_effort='low', got '%s'", reqBody.ReasoningEffort)
	}
}

func TestCallGrok_ReasoningEffortMatchesDiscoveredCapabilities(t *testing.T) {
	var captured []grokRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req grokRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		captured = append(captured, req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"[]"}}]}`))
	}))
	defer server.Close()

	client := &Client{
		cfg:            &config.Config{GrokAPIKey: "test-key"},
		grokHTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: &grokTestTransport{serverURL: server.URL}},
	}
	client.SetGrokReasoningEfforts(map[string]string{
		"grok-4-fast": "none",
		"grok-3-mini": "low",
	})

	if _, err := client.callGrokModel(context.Background(), "prompt", "grok-4-fast"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.callGrokModel(context.Background(), "prompt", "grok-3-mini-fast"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.callGrokModel(context.Background(), "prompt", "grok-text"); err != nil {
		t.Fatal(err)
	}

	if len(captured) != 3 {
		t.Fatalf("captured=%d, want 3", len(captured))
	}
	if captured[0].ReasoningEffort != "none" || captured[1].ReasoningEffort != "low" || captured[2].ReasoningEffort != "" {
		t.Fatalf("efforts = [%q, %q, %q], want [\"none\", \"low\", \"\"]",
			captured[0].ReasoningEffort, captured[1].ReasoningEffort, captured[2].ReasoningEffort)
	}
}

// TestCallGrok_Non200Error verifies that callGrok correctly parses error
// responses from the Grok API (e.g., HTTP 429 rate limit).
func TestCallGrok_Non200Error(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"message":"rate limit exceeded","code":"rate_limit_exceeded"}}`))
	}))
	defer server.Close()

	client := &Client{
		cfg:            &config.Config{GrokAPIKey: "test-key"},
		grokHTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: &grokTestTransport{serverURL: server.URL}},
	}

	_, err := client.callGrok(context.Background(), "test prompt")
	if err == nil {
		t.Fatal("expected error for HTTP 429, got nil")
	}
	if !strings.Contains(err.Error(), "rate_limited (429)") || !strings.Contains(err.Error(), "rate_limit_exceeded") {
		t.Errorf("error should classify 429 with code, got: %v", err)
	}
	if strings.Contains(err.Error(), "rate limit exceeded") {
		t.Errorf("error should not leak raw xAI message, got: %v", err)
	}
}

// TestCallGrok_EmptyAPIKey verifies that callGrok returns an error
// when the Grok API key is not configured (empty string).
func TestCallGrok_EmptyAPIKey(t *testing.T) {
	client := &Client{
		cfg:            &config.Config{GrokAPIKey: ""},
		grokHTTPClient: &http.Client{},
	}
	_, err := client.callGrok(context.Background(), "test")
	if err == nil {
		t.Fatal("expected error for empty API key, got nil")
	}
	if !strings.Contains(err.Error(), "API key not configured") {
		t.Errorf("unexpected error message: %v", err)
	}
}

// TestCallGrok_CancelledContext verifies that callGrok returns an error
// when the context is already cancelled before the call.
func TestCallGrok_CancelledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Server that hangs — should never be reached if ctx is pre-cancelled
		time.Sleep(5 * time.Second)
	}))
	defer server.Close()

	client := &Client{
		cfg: &config.Config{GrokAPIKey: "test-key"},
		grokHTTPClient: &http.Client{Timeout: 5 * time.Second,
			Transport: &grokTestTransport{serverURL: server.URL}},
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately before the call

	_, err := client.callGrok(ctx, "test")
	if err == nil {
		t.Fatal("expected error for cancelled context, got nil")
	}
}

// grokTestTransport redirects requests to the local test server.
type grokTestTransport struct {
	serverURL string
}

func (t *grokTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Replace the target URL with the test server URL, preserving headers and body
	newReq, err := http.NewRequestWithContext(req.Context(), req.Method, t.serverURL, req.Body)
	if err != nil {
		return nil, err
	}
	newReq.Header = req.Header
	return http.DefaultTransport.RoundTrip(newReq)
}
