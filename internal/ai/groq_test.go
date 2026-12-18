package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/tmdb"
)

type groqTransport func(*http.Request) (*http.Response, error)

func (f groqTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGroqFallbackUsesSnapshotAndSupportedRequest(t *testing.T) {
	var requests []string
	client := &Client{cfg: &config.Config{GroqAPIKey: "gsk_test"}}
	client.groqHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != groqChatURL || r.Header.Get("Authorization") != "Bearer gsk_test" {
			t.Fatal("incorrect endpoint or authorization")
		}
		var payload groqChatRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.ReasoningEffort != "low" {
			t.Fatalf("unsupported reasoning effort: %s", payload.ReasoningEffort)
		}
		if payload.MaxCompletionTokens != 4096 {
			t.Fatal("output token reservation must be bounded")
		}
		if !strings.Contains(payload.Messages[0].Content, "one exact typed identity") {
			t.Fatal("recognition output contract missing")
		}
		requests = append(requests, payload.Model)
		content := "invalid JSON"
		if len(requests) == 2 {
			content = `[{"request_id":"recognition-0","action":"propose","search_title":"Enemy","media_type":"movie"}]`
		}
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	models := []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"}
	ctx := WithGroqModelSelection(WithModelSelection(context.Background(), nil, nil, nil), models)
	models[0] = "changed"
	result, err := client.RecognizeBulk(ctx, []FileRecognitionContext{{}})
	if err != nil || len(result) != 1 || result[0].Provider != "groq" || result[0].Model != "openai/gpt-oss-20b" || requests[0] != "openai/gpt-oss-120b" {
		t.Fatalf("result=%v requests=%v err=%v", result, requests, err)
	}
	if client.CallMetrics().Groq != 2 || client.CallMetrics().Mistral != 0 {
		t.Fatal("incorrect provider metrics")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := client.reserveTranslateFallback(cancelled, "prompt"); err != context.Canceled || len(requests) != 2 {
		t.Fatal("cancelled request reached provider")
	}
}

func TestGroqTextFiltering(t *testing.T) {
	for _, name := range []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b", "llama-3.3-70b-versatile"} {
		if !IsGroqTextModel(name) {
			t.Errorf("rejected %s", name)
		}
	}
	for _, name := range []string{"whisper-large-v3", "groq/compound", "openai/gpt-oss-safeguard-20b", "meta-llama/llama-guard-4-12b", "canopylabs/orpheus-v1-english"} {
		if IsGroqTextModel(name) {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestGroqTranslationFallsBackAndKeepsRemoteErrorsPrivate(t *testing.T) {
	client := &Client{cfg: &config.Config{GroqAPIKey: "gsk_private"}}
	calls := 0
	client.groqHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("gsk_private"))}, nil
		}
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": `[{"id":"1","plot":"Опис українською"}]`}}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	ctx := WithGroqModelSelection(context.Background(), []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"})
	items, err := client.reserveTranslateFallback(ctx, "prompt")
	if err != nil || calls != 2 || len(items) != 1 || items[0].Plot != "Опис українською" {
		t.Fatalf("items=%v calls=%d err=%v", items, calls, err)
	}
	client.groqHTTPClient.Transport = groqTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("gsk_private"))}, nil
	})
	_, err = client.callGroq(ctx, "prompt", "openai/gpt-oss-120b")
	if err == nil || strings.Contains(err.Error(), "gsk_private") {
		t.Fatal("unsafe provider error")
	}
}

func TestGroqStructuredOutputsSchemaAndUnwrap(t *testing.T) {
	var captured groqChatRequest
	client := &Client{cfg: &config.Config{GroqAPIKey: "gsk_test"}}
	client.groqHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			t.Fatal(err)
		}
		wrapped := `{"results":[{"request_id":"r0","action":"select","candidate":"movie:42","search_title":null,"year":null},{"request_id":"r1","action":"propose","candidate":null,"search_title":"Enemy","year":2013}]}`
		data, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": wrapped}}},
		})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}

	ctx := WithGroqModelSelection(WithModelSelection(context.Background(), nil, nil, nil), []string{"openai/gpt-oss-120b"})
	inputs := []FileRecognitionContext{
		{RequestID: "r0", RecognitionEvidence: tmdb.RecognitionEvidence{Candidates: []tmdb.RecognitionOption{{Identity: "movie:42"}}}},
		{RequestID: "r1"},
	}
	results, err := client.RecognizeBulk(ctx, inputs)
	if err != nil {
		t.Fatalf("RecognizeBulk failed: %v", err)
	}
	if captured.ResponseFormat == nil || captured.ResponseFormat.Type != "json_schema" || captured.ResponseFormat.JSONSchema == nil {
		t.Fatalf("expected json_schema response_format, got %+v", captured.ResponseFormat)
	}
	if !captured.ResponseFormat.JSONSchema.Strict || captured.ResponseFormat.JSONSchema.Schema["type"] != "object" {
		t.Fatalf("expected strict object root schema, got %+v", captured.ResponseFormat.JSONSchema)
	}
	if len(results) != 2 || results[0] == nil || results[0].Action != "select" || results[0].Candidate != "movie:42" ||
		results[1] == nil || results[1].Action != "propose" || results[1].SearchTitle != "Enemy" || results[1].Year == nil || *results[1].Year != 2013 {
		t.Fatalf("unexpected recognition results: %+v", results)
	}
}

func TestGroqStructuredOutputsHTTP400FallbackAndDriftNormalization(t *testing.T) {
	var seenFormats []*groqResponseFormat
	client := &Client{cfg: &config.Config{GroqAPIKey: "gsk_test"}}
	client.groqHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		var payload groqChatRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		seenFormats = append(seenFormats, payload.ResponseFormat)
		if len(seenFormats) == 1 {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"json_schema not supported","code":"invalid_request_error"}}`)),
			}, nil
		}
		// Simulate drifted Groq payload returned after falling back from json_schema.
		drifted := `[{"request_id":"r0","action":"select","identity":"movie:42"},{"request_id":"r1","propose":{"search_title":"Enemy","year":2013}}]`
		data, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": drifted}}},
		})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}

	ctx := WithGroqModelSelection(WithModelSelection(context.Background(), nil, nil, nil), []string{"openai/gpt-oss-120b"})
	inputs := []FileRecognitionContext{
		{RequestID: "r0", RecognitionEvidence: tmdb.RecognitionEvidence{Candidates: []tmdb.RecognitionOption{{Identity: "movie:42"}}}},
		{RequestID: "r1"},
	}
	results, err := client.RecognizeBulk(ctx, inputs)
	if err != nil {
		t.Fatalf("RecognizeBulk fallback failed: %v", err)
	}
	if len(seenFormats) != 2 || seenFormats[0] == nil || seenFormats[1] != nil {
		t.Fatalf("expected first request with json_schema and retry without, got %+v", seenFormats)
	}
	if len(results) != 2 || results[0] == nil || results[0].Action != "select" || results[0].Candidate != "movie:42" ||
		results[1] == nil || results[1].Action != "propose" || results[1].SearchTitle != "Enemy" || results[1].Year == nil || *results[1].Year != 2013 {
		t.Fatalf("unexpected fallback results: %+v", results)
	}
}

func TestGroqUnsupportedModelSkipsJSONSchema(t *testing.T) {
	var seenFormat *groqResponseFormat
	client := &Client{cfg: &config.Config{GroqAPIKey: "gsk_test"}}
	client.groqHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		var payload groqChatRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		seenFormat = payload.ResponseFormat
		data, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": `[{"request_id":"r0","action":"abstain"}]`}}},
		})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}

	ctx := WithGroqModelSelection(WithModelSelection(context.Background(), nil, nil, nil), []string{"llama-3.3-70b-versatile"})
	results, err := client.RecognizeBulk(ctx, []FileRecognitionContext{{RequestID: "r0"}})
	if err != nil || len(results) != 1 || results[0] == nil || results[0].Action != "abstain" {
		t.Fatalf("unexpected result: results=%+v err=%v", results, err)
	}
	if seenFormat != nil {
		t.Fatalf("expected llama-3.3-70b-versatile to skip json_schema, got %+v", seenFormat)
	}
}

func TestGroqStructuredOutputsHTTP400FreshRequestIDAndSessionCache(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	type recordedCall struct {
		model     string
		hasSchema bool
	}
	var calls []recordedCall
	client := &Client{cfg: &config.Config{GroqAPIKey: "gsk_test"}}
	client.groqHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		var payload groqChatRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, recordedCall{model: payload.Model, hasSchema: payload.ResponseFormat != nil})
		if payload.Model == "openai/gpt-oss-120b" && payload.ResponseFormat != nil {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"json_schema unsupported"}}`)),
			}, nil
		}
		content := `[{"request_id":"r0","action":"propose","search_title":"The Women","year":2008}]`
		if payload.ResponseFormat != nil {
			content = `{"results":[{"request_id":"r0","action":"propose","candidate":null,"search_title":"The Women","year":2008}]}`
		}
		data, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
		})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}

	// First batch: openai/gpt-oss-120b rejects json_schema with HTTP 400 and retries without response_format.
	ctx1 := WithGroqModelSelection(WithModelSelection(context.Background(), nil, nil, nil), []string{"openai/gpt-oss-120b"})
	res1, err := client.RecognizeBulk(ctx1, []FileRecognitionContext{{RequestID: "r0"}})
	if err != nil || len(res1) != 1 || res1[0] == nil || res1[0].SearchTitle != "The Women" {
		t.Fatalf("first RecognizeBulk failed: res=%+v err=%v", res1, err)
	}
	if len(calls) != 2 || !calls[0].hasSchema || calls[1].hasSchema {
		t.Fatalf("first batch calls = %+v, want [schema=true, schema=false]", calls)
	}

	// Verify logs: two api_request_completed events with distinct api_request_ids.
	var requestIDs []string
	var fallbackRetryID string
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("invalid json log line: %v", err)
		}
		switch event["msg"] {
		case "api_request_completed":
			if event["provider"] == "groq" {
				id, _ := event["api_request_id"].(string)
				requestIDs = append(requestIDs, id)
			}
		case "groq_structured_output_fallback":
			fallbackRetryID, _ = event["retry_api_request_id"].(string)
		}
	}
	if len(requestIDs) != 2 || requestIDs[0] == "" || requestIDs[1] == "" || requestIDs[0] == requestIDs[1] {
		t.Fatalf("expected 2 distinct non-empty api_request_ids, got %v", requestIDs)
	}
	if fallbackRetryID != requestIDs[1] {
		t.Fatalf("groq_structured_output_fallback retry_api_request_id=%q, want %q", fallbackRetryID, requestIDs[1])
	}

	// Second batch on the same model must skip json_schema immediately (1 HTTP call, no HTTP 400).
	res2, err := client.RecognizeBulk(ctx1, []FileRecognitionContext{{RequestID: "r0"}})
	if err != nil || len(res2) != 1 || res2[0] == nil || res2[0].SearchTitle != "The Women" {
		t.Fatalf("second RecognizeBulk failed: res=%+v err=%v", res2, err)
	}
	if len(calls) != 3 || calls[2].model != "openai/gpt-oss-120b" || calls[2].hasSchema {
		t.Fatalf("second batch calls = %+v, want single call without json_schema", calls)
	}

	// Another supported model on the same client should still use json_schema (cache is per-model).
	ctxOther := WithGroqModelSelection(WithModelSelection(context.Background(), nil, nil, nil), []string{"openai/gpt-oss-20b"})
	res3, err := client.RecognizeBulk(ctxOther, []FileRecognitionContext{{RequestID: "r0"}})
	if err != nil || len(res3) != 1 || res3[0] == nil || res3[0].SearchTitle != "The Women" {
		t.Fatalf("other model RecognizeBulk failed: res=%+v err=%v", res3, err)
	}
	if len(calls) != 4 || calls[3].model != "openai/gpt-oss-20b" || !calls[3].hasSchema {
		t.Fatalf("other model calls = %+v, want json_schema enabled", calls)
	}
}
