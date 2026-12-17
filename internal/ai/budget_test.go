package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"movielist-app/internal/config"
)

func budgetGeminiClient(transport groqTransport) *Client {
	c := NewClient(&config.Config{GeminiAPIKey: "fixture", GeminiModels: []string{"gemini-3.5-flash", "gemini-2.5-flash"}})
	c.limiter = rate.NewLimiter(rate.Inf, 1)
	c.groqLimiter = rate.NewLimiter(rate.Inf, 1)
	c.mistralLimiter = rate.NewLimiter(rate.Inf, 1)
	c.httpClient = &http.Client{Transport: transport}
	return c
}

func geminiBudgetResponse(payload string) *http.Response {
	body := fmt.Sprintf(`{"candidates":[{"content":{"parts":[{"text":%q}]}}]}`, payload)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestStage261ModelTimeoutAllowsSequentialFallback(t *testing.T) {
	calls := 0
	firstExited := false
	ctx, cancel := WithStageBudget(t.Context(), 600*time.Millisecond)
	defer cancel()
	c := budgetGeminiClient(func(r *http.Request) (*http.Response, error) {
		calls++
		var body struct {
			Config struct {
				Thinking map[string]any `json:"thinkingConfig"`
			} `json:"generationConfig"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if calls == 1 {
			if body.Config.Thinking["thinkingLevel"] != "MINIMAL" {
				t.Fatalf("first model config: %+v", body.Config)
			}
			<-r.Context().Done()
			firstExited = true
			// A late successful transport result must be discarded.
			return geminiBudgetResponse(`[{"request_id":"recognition-0","action":"propose","media_type":"movie","search_title":"Late"}]`), nil
		}
		if calls != 2 || !firstExited || body.Config.Thinking["thinkingBudget"] != float64(0) {
			t.Fatalf("fallback: calls=%d firstExited=%t config=%+v", calls, firstExited, body.Config)
		}
		return geminiBudgetResponse(`[{"request_id":"recognition-0","action":"propose","media_type":"movie","search_title":"On time"}]`), nil
	})
	c.modelTimeout = 40 * time.Millisecond
	rows, err := c.RecognizeBulk(ctx, []FileRecognitionContext{{}})
	if err != nil || len(rows) != 1 || rows[0] == nil || rows[0].SearchTitle != "On time" || calls != 2 {
		t.Fatalf("rows=%+v calls=%d err=%v", rows, calls, err)
	}
}

func TestStage261BatchDeadlineRetainsDeliveredSlots(t *testing.T) {
	ctx, cancel := context.WithTimeoutCause(t.Context(), 120*time.Millisecond, errBatchDeadline)
	defer cancel()
	deadline, _ := ctx.Deadline()
	ctx = context.WithValue(ctx, budgetKey{}, budgetDeadlines{batch: deadline})
	calls := 0
	c := budgetGeminiClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if d, _ := r.Context().Deadline(); !d.Equal(deadline) {
			t.Fatalf("attempt %d reset the batch deadline: %v vs %v", calls, d, deadline)
		}
		if calls == 1 {
			return geminiBudgetResponse(`[{"request_id":"recognition-1","action":"propose","media_type":"movie","search_title":"Delivered"}]`), nil
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	rows, err := c.RecognizeBulk(ctx, []FileRecognitionContext{{}, {}, {}})
	if !errors.Is(err, context.DeadlineExceeded) || BudgetReason(ctx) != "batch_deadline" || calls != 2 ||
		len(rows) != 3 || rows[0] != nil || rows[1] == nil || rows[1].SearchTitle != "Delivered" || rows[2] != nil {
		t.Fatalf("rows=%+v calls=%d reason=%q err=%v", rows, calls, BudgetReason(ctx), err)
	}
}

func TestStage261LocalizationAndStop(t *testing.T) {
	for _, provider := range []string{"gemini", "groq", "mistral"} {
		for _, stop := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stop=%t", provider, stop), func(t *testing.T) {
				parent, stopNow := context.WithCancel(t.Context())
				defer stopNow()
				ctx, cancel := WithStageBudget(parent, 90*time.Millisecond)
				defer cancel()
				calls, inFlight := 0, 0
				transport := groqTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					inFlight++
					defer func() { inFlight-- }()
					if stop {
						stopNow()
					}
					<-r.Context().Done()
					return nil, r.Context().Err()
				})
				c := budgetGeminiClient(transport)
				switch provider {
				case "groq":
					c.cfg.GroqAPIKey, c.cfg.GroqModels = "fixture", []string{"openai/gpt-oss-20b"}
					c.groqHTTPClient = &http.Client{Transport: transport}
				case "mistral":
					c.cfg.MistralAPIKey, c.cfg.MistralModels = "fixture", []string{"mistral-large-latest"}
					c.mistralHTTPClient = &http.Client{Transport: transport}
				}
				c.quotaLocked.Store(provider != "gemini")
				rows, err := c.TranslateBulk(ctx, []BulkTranslateItem{{Filename: "fixture", Title: "Example"}})
				want := context.DeadlineExceeded
				if stop {
					want = context.Canceled
				}
				if !errors.Is(err, want) || calls != 1 || inFlight != 0 || len(rows) != 0 {
					t.Fatalf("rows=%v calls=%d inFlight=%d err=%v", rows, calls, inFlight, err)
				}
			})
		}
	}
}
