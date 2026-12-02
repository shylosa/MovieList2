package ai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/utils"
)

func TestObservabilityAIUsageAndSingleton(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c := &Client{cfg: &config.Config{GroqAPIKey: "fixture", GroqModel: "openai/gpt-oss-120b"}}
	c.quotaLocked.Store(true)
	calls := 0
	c.groqHTTPClient = &http.Client{Transport: groqTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		raw, _ := io.ReadAll(req.Body)
		id, usage := "first", `,"usage":{"prompt_tokens":11,"completion_tokens":5,"total_tokens":31,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":4}}`
		if calls == 2 {
			id, usage = "second", ""
			if strings.Contains(string(raw), `first.mkv`) {
				t.Fatal("missing-response retry included a matched item")
			}
		}
		content := fmt.Sprintf(`[{"request_id":%q,"en_title":"Example","confidence":0.8}]`, id)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]%s}`, content, usage)))}, nil
	})}
	ctx := WithRecognitionMembers(utils.WithOperation(t.Context(), "fixture"), map[string]RecognitionLogMember{
		"first":  {Filename: "source:one/first.mkv", RecognitionID: "one"},
		"second": {Filename: "source:two/second.mkv", RecognitionID: "two"},
	})
	results, err := c.RecognizeBulk(ctx, []FileRecognitionContext{
		{ID: 1, RequestID: "first", OriginalFile: "first.mkv"},
		{ID: 2, RequestID: "second", OriginalFile: "second.mkv"},
	})
	if err != nil || len(results) != 2 || results[0] == nil || results[1] == nil || calls != 2 {
		t.Fatalf("recognition failed or changed request count: %v %v %d", results, err, calls)
	}
	var initial, retry map[string]any
	var retryMembers int
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["msg"] == "ai_batch_member" && event["ai_operation"] == "missing_response_retry" {
			retryMembers++
			if event["member_recognition_id"] != "two" || event["member_file_key"] != utils.FileKey("source:two/second.mkv") {
				t.Fatalf("singleton member: %v", event)
			}
		}
		if event["msg"] != "api_request_completed" {
			continue
		}
		if initial == nil {
			initial = event
		} else {
			retry = event
		}
	}
	if initial == nil || retry == nil || retryMembers != 1 || initial["batch_id"] == retry["batch_id"] ||
		retry["parent_batch_id"] != initial["batch_id"] || initial["api_request_id"] == retry["api_request_id"] {
		t.Fatalf("batch request association: %v %v", initial, retry)
	}
	usage, _ := initial["usage"].(map[string]any)
	if initial["provider"] != "groq" || usage["total_tokens"] != float64(31) ||
		usage["cached_input_tokens"] != float64(0) || usage["reasoning_tokens"] != float64(4) ||
		retry["usage"] != nil {
		t.Fatalf("provider usage: %v; retry: %v", usage, retry)
	}
}

func TestObservabilityGrokUsage(t *testing.T) {
	response := grokResponse{Usage: json.RawMessage(`{"prompt_tokens":9,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":4}}`)}
	var request aiRequest
	request.chatResponse(response)
	if total, known := request.usage["total_tokens"]; known || total != 0 ||
		request.usage["input_tokens"] != 9 || request.usage["cached_input_tokens"] != 4 {
		t.Fatalf("Grok usage recorded a missing total or missed known fields: %v", request.usage)
	}
}

func TestObservabilityRateLimitReason(t *testing.T) {
	if reason := aiFailureReason(errors.New("groq: HTTP 429"), http.StatusTooManyRequests); reason != "rate_limited" {
		t.Fatalf("provider HTTP 429 recorded as %q", reason)
	}
}
