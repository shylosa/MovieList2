package ai

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRecognitionReserveAfterTwoTechnicalFailures(t *testing.T) {
	var primary, reserve int
	c := budgetGeminiClient(func(r *http.Request) (*http.Response, error) {
		primary++
		status := http.StatusServiceUnavailable
		if primary == 2 {
			status = http.StatusTooManyRequests
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"temporary"}}`))}, nil
	})
	c.activeModels = []string{"gemini-2.5-flash", "gemini-2.5-pro", "gemini-3-flash-preview"}
	c.cfg.GroqAPIKey, c.cfg.GroqModels = "fixture", []string{"openai/gpt-oss-120b"}
	c.groqHTTPClient = &http.Client{Transport: groqTransport(func(r *http.Request) (*http.Response, error) {
		reserve++
		deadline, _ := r.Context().Deadline()
		want := computeAttemptTimeout("recognition", 1)
		if remaining := time.Until(deadline); remaining <= want-2*time.Second || remaining > want {
			t.Fatalf("reserve budget = %s, want within (%s, %s]", remaining, want-2*time.Second, want)
		}
		body := fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]}`, `[{"request_id":"a","action":"abstain"}]`)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	got, err := c.RecognizeBulk(t.Context(), []FileRecognitionContext{{RequestID: "a"}})
	if err != nil || len(got) != 1 || got[0] == nil || got[0].Action != "abstain" || primary != 2 || reserve != 1 {
		t.Fatalf("got=%+v err=%v primary=%d reserve=%d", got, err, primary, reserve)
	}
}
