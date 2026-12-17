package ai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"movielist-app/internal/config"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

func TestObservabilityAIUsageAndMissingSubset(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c := &Client{cfg: &config.Config{GroqAPIKey: "fixture", GroqModels: []string{"openai/gpt-oss-120b"}}}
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
		content := fmt.Sprintf(`[{"request_id":%q,"action":"abstain"}]`, id)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]%s}`, content, usage)))}, nil
	})}
	ctx := WithRecognitionMembers(WithGroqModelSelection(utils.WithOperation(t.Context(), "fixture"), []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"}), map[string]RecognitionLogMember{
		"first":  {Filename: "source:one/first.mkv", RecognitionID: "one"},
		"second": {Filename: "source:two/second.mkv", RecognitionID: "two"},
	})
	first, second := FileRecognitionContextFromPath("first.mkv"), FileRecognitionContextFromPath("second.mkv")
	first.RequestID, second.RequestID = "first", "second"
	results, err := c.RecognizeBulk(ctx, []FileRecognitionContext{
		first, second,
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
		if event["msg"] == "ai_missing_slots_fallback" {
			retryMembers++
			if event["undelivered_count"] != float64(1) {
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
	if initial == nil || retry == nil || retryMembers != 1 || initial["batch_id"] != retry["batch_id"] || initial["api_request_id"] == retry["api_request_id"] {
		t.Fatalf("batch request association: %v %v", initial, retry)
	}
	usage, _ := initial["usage"].(map[string]any)
	if initial["provider"] != "groq" || usage["total_tokens"] != float64(31) ||
		usage["cached_input_tokens"] != float64(0) || usage["reasoning_tokens"] != float64(4) ||
		retry["usage"] != nil {
		t.Fatalf("provider usage: %v; retry: %v", usage, retry)
	}
}

func TestObservabilityChatUsage(t *testing.T) {
	response := chatResponse{Usage: json.RawMessage(`{"prompt_tokens":9,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":4}}`)}
	var request aiRequest
	request.chatResponse(response)
	if total, known := request.usage["total_tokens"]; known || total != 0 ||
		request.usage["input_tokens"] != 9 || request.usage["cached_input_tokens"] != 4 {
		t.Fatalf("chat usage recorded a missing total or missed known fields: %v", request.usage)
	}
}

func TestObservabilityRateLimitReason(t *testing.T) {
	if reason := aiFailureReason(errors.New("groq: HTTP 429"), http.StatusTooManyRequests); reason != "rate_limited" {
		t.Fatalf("provider HTTP 429 recorded as %q", reason)
	}
}

func TestRecognitionPartialRecoveryProductionJSONL(t *testing.T) {
	previous := slog.Default()
	logDir := t.TempDir()
	utils.InitLogger(logDir, utils.BuildMetadata{Mode: "test"})
	utils.SetLogLevel("DEBUG")
	utils.SetLogSecrets("fixture-private-token")
	t.Cleanup(func() {
		utils.CloseLogger()
		utils.SetLogSecrets()
		utils.SetLogLevel("INFO")
		slog.SetDefault(previous)
	})
	c := &Client{cfg: &config.Config{GroqAPIKey: "fixture"}}
	var calls int
	c.groqHTTPClient = &http.Client{Transport: groqTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		payload := `[
			{"request_id":"r0","action":"select","candidate":"movie:42","year":null},
			{"request_id":"r1","action":"select","candidate":"movie:7","search_title":"C:\\Private\\name.mkv","year":"fixture-private-token"},
			{"request_id":"r2","action":"abstain","candidate":""},
			{"request_id":"r3","action":"reject_all","note":"fixture-private-token"},
			{"request_id":"r4","action":"abstain"},
			{"request_id":"r5","action":"abstain"},
			{"request_id":"r6","action":"abstain"},
			{"request_id":"r7","action":"abstain"},
			{"request_id":"r8","action":"abstain"},
			{"request_id":"intruder","action":"select","candidate":"movie:42"}
		]`
		if calls > 1 {
			var wire groqChatRequest
			if err := json.NewDecoder(req.Body).Decode(&wire); err != nil || len(wire.Messages) != 1 {
				t.Fatalf("fallback prompt envelope: %v", err)
			}
			content := strings.TrimPrefix(wire.Messages[0].Content, recognitionPrompt)
			var subset []FileRecognitionContext
			if err := json.Unmarshal([]byte(content), &subset); err != nil || calls != 2 ||
				len(subset) != 2 || subset[0].RequestID != "r1" || subset[1].RequestID != "r9" {
				t.Fatalf("unexpected recovery request %d: %+v %v", calls, subset, err)
			}
			payload = `[{"request_id":"r1","action":"select","candidate":"movie:42"},{"request_id":"r9","action":"guess"}]`
		}
		data := fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]}`, payload)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	var inputs []FileRecognitionContext
	members := make(map[string]RecognitionLogMember)
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("r%d", i)
		input := FileRecognitionContext{RequestID: id, RecognitionEvidence: tmdb.RecognitionEvidence{
			OriginalFile: "fixture.mkv", CleanTitle: "Signal", Candidates: []tmdb.RecognitionOption{{Identity: "movie:42"}},
		}}
		inputs = append(inputs, input)
		members[id] = RecognitionLogMember{Filename: "source:fixture/" + id + ".mkv", RecognitionID: "unit-" + id}
	}
	ctx := WithRecognitionMembers(WithGroqModelSelection(t.Context(),
		[]string{"openai/gpt-oss-120b", "openai/gpt-oss-20b", "llama-3.3-70b-versatile"}), members)
	results, err := c.RecognizeBulk(ctx, inputs)
	if err != nil || calls != 2 || len(results) != 10 || results[0] == nil || results[1] == nil ||
		results[2].Action != "abstain" || results[3].Action != "reject_all" || results[9] != nil {
		t.Fatalf("calls=%d results=%+v error=%v", calls, results, err)
	}
	utils.CloseLogger()
	raw, err := os.ReadFile(filepath.Join(logDir, "app.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	for _, forbidden := range []string{"fixture-private-token", "Private", "source:fixture/", recognitionPrompt} {
		if strings.Contains(log, forbidden) {
			t.Fatalf("unsafe log field")
		}
	}
	var invalid, neutral, terminal map[string]any
	var requestIDs []any
	for line := range strings.SplitSeq(strings.TrimSpace(log), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		switch event["msg"] {
		case "api_request_completed":
			requestIDs = append(requestIDs, event["api_request_id"])
		case "ai_recognition_object_fields":
			if event["request_id"] == "r1" && event["validation"] == "invalid" {
				invalid = event
			}
			if event["request_id"] == "r0" {
				neutral = event
			}
		case "ai_batch_completed":
			terminal = event
		}
	}
	if len(requestIDs) != 2 || invalid == nil || invalid["api_request_id"] != requestIDs[0] ||
		invalid["member_file_key"] != utils.FileKey(members["r1"].Filename) || invalid["search_title"] != "[redacted]" {
		t.Fatalf("invalid correlation/redaction: %+v request IDs: %v", invalid, requestIDs)
	}
	for _, reason := range []string{"invalid_field_type", "contradictory_action_fields", "candidate_not_in_whitelist"} {
		if !slices.Contains(invalid["reason_codes"].([]any), any(reason)) {
			t.Errorf("missing %s in %v", reason, invalid)
		}
	}
	for _, field := range []string{"year:null:null", "search_title:absent:absent", "candidate:string:nonempty"} {
		if !slices.Contains(neutral["field_states"].([]any), any(field)) {
			t.Errorf("missing %s in %v", field, neutral)
		}
	}
	if terminal["valid_count"] != float64(9) || terminal["invalid_terminal_count"] != float64(1) ||
		terminal["missing_terminal_count"] != float64(0) || terminal["undelivered_terminal_count"] != float64(0) ||
		terminal["recovered_count"] != float64(1) {
		t.Fatalf("terminal reconciliation: %+v", terminal)
	}
}
