package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"movielist-app/internal/config"
	"movielist-app/internal/tmdb"
)

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "i/o timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }

func newFakeClockClient(cfg *config.Config, start time.Time) (*Client, *time.Time) {
	now := start
	c := NewClient(cfg)
	c.now = func() time.Time { return now }
	c.limiter = rate.NewLimiter(rate.Inf, 1)
	c.groqLimiter = rate.NewLimiter(rate.Inf, 1)
	c.mistralLimiter = rate.NewLimiter(rate.Inf, 1)
	return c, &now
}

func httpResp(status int, body string, headers ...string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestCircuitBreakerTransientCooldownAndEscalation(t *testing.T) {
	tests := []struct {
		name        string
		makeFailure func(req *http.Request) (*http.Response, error)
		wantReason  string
	}{
		{
			name: "http_500",
			makeFailure: func(*http.Request) (*http.Response, error) {
				return httpResp(http.StatusInternalServerError, `{"error":{"code":500,"message":"internal"}}`), nil
			},
			wantReason: "server_error",
		},
		{
			name: "http_503",
			makeFailure: func(*http.Request) (*http.Response, error) {
				return httpResp(http.StatusServiceUnavailable, `{"error":{"code":503,"message":"unavailable"}}`), nil
			},
			wantReason: "service_unavailable",
		},
		{
			name: "http_504",
			makeFailure: func(*http.Request) (*http.Response, error) {
				return httpResp(http.StatusGatewayTimeout, `{"error":{"code":504,"message":"timeout"}}`), nil
			},
			wantReason: "gateway_timeout",
		},
		{
			name: "deadline_exceeded",
			makeFailure: func(*http.Request) (*http.Response, error) {
				return nil, context.DeadlineExceeded
			},
			wantReason: "provider_timeout",
		},
		{
			name: "network_timeout",
			makeFailure: func(*http.Request) (*http.Response, error) {
				return nil, timeoutNetError{}
			},
			wantReason: "provider_timeout",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
			c, clock := newFakeClockClient(&config.Config{
				GeminiAPIKey: "k-gemini",
				GeminiModels: []string{"gemini-4-hydrogen"},
			}, start)
			fail := true
			calls := 0
			c.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if fail {
					return tc.makeFailure(req)
				}
				return httpResp(http.StatusOK, geminiRecognitionFixture), nil
			})}

			// First failure -> 3m cooldown.
			if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err == nil {
				t.Fatal("expected first failure")
			}
			dec := c.breaker.check("gemini", "gemini-4-hydrogen", "k-gemini", *clock)
			if dec.allowed || dec.reason != tc.wantReason || dec.cooldownUntil != start.Add(3*time.Minute) {
				t.Fatalf("after 1st failure: %+v (want until %v, reason %q)", dec, start.Add(3*time.Minute), tc.wantReason)
			}

			// Probe during 3m cooldown fails -> escalates to 6m from probe time.
			*clock = start.Add(1 * time.Minute)
			if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err == nil {
				t.Fatal("expected probe failure")
			}
			dec = c.breaker.check("gemini", "gemini-4-hydrogen", "k-gemini", *clock)
			if dec.allowed || dec.cooldownUntil != clock.Add(6*time.Minute) {
				t.Fatalf("after 2nd consecutive failure: %+v (want until %v)", dec, clock.Add(6*time.Minute))
			}

			// Still cooled down at +5m59s, allowed and resets at +6m.
			*clock = clock.Add(5*time.Minute + 59*time.Second)
			if dec := c.breaker.check("gemini", "gemini-4-hydrogen", "k-gemini", *clock); dec.allowed {
				t.Fatal("expected cooldown still active before 6m")
			}
			*clock = clock.Add(1 * time.Second)
			if dec := c.breaker.check("gemini", "gemini-4-hydrogen", "k-gemini", *clock); !dec.allowed {
				t.Fatalf("expected cooldown expired at 6m: %+v", dec)
			}
			fail = false
			if rows, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err != nil || len(rows) != 1 || calls != 3 {
				t.Fatalf("recovery failed: rows=%+v err=%v calls=%d", rows, err, calls)
			}
		})
	}
}

func TestCircuitBreakerTwoDistinctModelsTriggerProviderCooldownAndJump(t *testing.T) {
	start := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c, clock := newFakeClockClient(&config.Config{
		GeminiAPIKey: "k-gemini",
		GeminiModels: []string{"gemini-4-hydrogen", "gemini-2.5-flash", "gemini-flash-lite-latest"},
		GroqAPIKey:   "k-groq",
		GroqModels:   []string{"openai/gpt-oss-120b"},
	}, start)

	var geminiRequested []string
	var groqRequested []string
	c.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
		model := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1beta/models/"), ":generateContent")
		geminiRequested = append(geminiRequested, model)
		if model == "gemini-4-hydrogen" {
			return httpResp(http.StatusServiceUnavailable, `{"error":{"code":503}}`), nil
		}
		return httpResp(http.StatusGatewayTimeout, `{"error":{"code":504}}`), nil
	})}
	c.groqHTTPClient = &http.Client{Transport: groqTransport(func(req *http.Request) (*http.Response, error) {
		var body groqChatRequest
		_ = json.NewDecoder(req.Body).Decode(&body)
		groqRequested = append(groqRequested, body.Model)
		return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Signal\"}]"}}]}`), nil
	})}

	// 2 distinct Gemini models fail consecutively with 503 + 504 -> 3rd Gemini model is skipped
	// and execution jumps immediately to Groq.
	rows, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}})
	if err != nil || len(rows) != 1 || rows[0].Provider != "groq" {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if !slices.Equal(geminiRequested, []string{"gemini-4-hydrogen", "gemini-2.5-flash"}) || !slices.Equal(groqRequested, []string{"openai/gpt-oss-120b"}) {
		t.Fatalf("unexpected requests: gemini=%v groq=%v", geminiRequested, groqRequested)
	}

	// Within 3m, even a healthy 3rd Gemini model (and localization) jumps directly to Groq.
	*clock = start.Add(2 * time.Minute)
	geminiRequested = nil
	groqRequested = nil
	c.groqHTTPClient = &http.Client{Transport: groqTransport(func(req *http.Request) (*http.Response, error) {
		var body groqChatRequest
		_ = json.NewDecoder(req.Body).Decode(&body)
		groqRequested = append(groqRequested, body.Model)
		return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"filename\":\"a.mkv\",\"title\":\"Сигнал\",\"plot\":\"Опис\"}]"}}]}`), nil
	})}
	items, err := c.TranslateBulk(context.Background(), []BulkTranslateItem{{Filename: "a.mkv", Title: "Signal", Plot: "Plot"}})
	if err != nil || len(items) != 1 || len(geminiRequested) != 0 || len(groqRequested) != 1 {
		t.Fatalf("expected immediate jump to Groq during provider cooldown: items=%+v err=%v gemini=%v groq=%v", items, err, geminiRequested, groqRequested)
	}
}

func TestCircuitBreakerRateLimitSessionDisableAndAuthReset(t *testing.T) {
	t.Run("429_default_and_bounded_retry_after", func(t *testing.T) {
		tests := []struct {
			name       string
			retryAfter string
			want       time.Duration
		}{
			{name: "missing_defaults_90s", retryAfter: "", want: 90 * time.Second},
			{name: "valid_seconds", retryAfter: "30", want: 30 * time.Second},
			{name: "oversized_clamped", retryAfter: "86400", want: maxRetryAfter},
			{name: "http_date", retryAfter: time.Date(2026, 12, 16, 10, 2, 0, 0, time.UTC).Format(http.TimeFormat), want: 2 * time.Minute},
			{name: "invalid_defaults_90s", retryAfter: "not-a-date", want: 90 * time.Second},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				start := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
				c, clock := newFakeClockClient(&config.Config{
					GroqAPIKey: "k-groq",
					GroqModels: []string{"openai/gpt-oss-120b"},
				}, start)
				c.groqHTTPClient = &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
					var hdr []string
					if tc.retryAfter != "" {
						hdr = []string{"Retry-After", tc.retryAfter}
					}
					return httpResp(http.StatusTooManyRequests, `{"error":"rate_limit"}`, hdr...), nil
				})}
				if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err == nil {
					t.Fatal("expected 429 error")
				}
				dec := c.breaker.check("groq", "openai/gpt-oss-120b", "k-groq", *clock)
				if dec.allowed || dec.cooldownUntil != start.Add(tc.want) {
					t.Fatalf("got until=%v want=%v (dec=%+v)", dec.cooldownUntil, start.Add(tc.want), dec)
				}
			})
		}
	})

	t.Run("404_disables_model_for_session", func(t *testing.T) {
		start := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
		c, clock := newFakeClockClient(&config.Config{
			GeminiAPIKey: "k-gemini",
			GeminiModels: []string{"gemini-2.0-flash", "gemini-2.5-flash"},
		}, start)
		var requested []string
		c.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
			model := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1beta/models/"), ":generateContent")
			requested = append(requested, model)
			if model == "gemini-2.0-flash" {
				return httpResp(http.StatusNotFound, `{"error":{"code":404,"message":"not found"}}`), nil
			}
			return httpResp(http.StatusOK, geminiRecognitionFixture), nil
		})}
		if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err != nil {
			t.Fatal(err)
		}
		// Even after hours pass, 404 stays disabled for the session.
		*clock = start.Add(5 * time.Hour)
		requested = nil
		if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(requested, []string{"gemini-2.5-flash"}) {
			t.Fatalf("expected 404 model permanently disabled, got %v", requested)
		}
	})

	t.Run("401_403_disables_provider_until_key_changes", func(t *testing.T) {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
				start := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
				c, clock := newFakeClockClient(&config.Config{
					GeminiAPIKey: "bad-key",
					GeminiModels: []string{"gemini-2.5-flash", "gemini-flash-lite-latest"},
					GroqAPIKey:   "good-groq",
					GroqModels:   []string{"openai/gpt-oss-120b"},
				}, start)
				geminiCalls := 0
				c.httpClient = &http.Client{Transport: geminiTestTransport(func(*http.Request) (*http.Response, error) {
					geminiCalls++
					if c.cfg.GeminiAPIKey == "bad-key" {
						return httpResp(status, `{"error":{"code":`+fmt.Sprintf("%d", status)+`,"message":"auth"}}`), nil
					}
					return httpResp(http.StatusOK, geminiRecognitionFixture), nil
				})}
				c.groqHTTPClient = &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
					return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"request_id\":\"recognition-0\",\"action\":\"abstain\"}]"}}]}`), nil
				})}

				if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err != nil {
					t.Fatal(err)
				}
				if geminiCalls != 1 {
					t.Fatalf("expected immediate stop on Gemini auth error, got %d calls", geminiCalls)
				}
				// Hours later with same key: still disabled, no half-open probe either.
				*clock = start.Add(2 * time.Hour)
				if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err != nil {
					t.Fatal(err)
				}
				if geminiCalls != 1 {
					t.Fatalf("expected Gemini to remain disabled with unchanged key, got %d calls", geminiCalls)
				}
				// Rotating API key resets provider disable.
				c.cfg.GeminiAPIKey = "new-key"
				rows, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}})
				if err != nil || len(rows) != 1 || rows[0].Provider != "gemini" || geminiCalls != 2 {
					t.Fatalf("expected provider reset on API key change: rows=%+v err=%v calls=%d", rows, err, geminiCalls)
				}
			})
		}
	})
}

func TestCircuitBreakerHalfOpenProbeAndRecoveryReset(t *testing.T) {
	start := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c, clock := newFakeClockClient(&config.Config{
		GeminiAPIKey: "k-gemini",
		GeminiModels: []string{"gemini-4-hydrogen", "gemini-2.5-flash", "gemini-2.0-dead"},
		GroqAPIKey:   "k-groq",
		GroqModels:   []string{"openai/gpt-oss-120b"},
	}, start)

	// Permanently disable gemini-2.0-dead (404), put gemini-4-hydrogen on 3m cooldown,
	// gemini-2.5-flash on 6m cooldown, and groq on 90s cooldown -> earliest temporary
	// candidate is groq (start+90s).
	c.breaker.syncProviderKey("gemini", "k-gemini")
	c.breaker.syncProviderKey("groq", "k-groq")
	c.breaker.recordFailure("gemini", "gemini-2.0-dead", failureModelUnavailable, "model_unavailable", "", start)
	c.breaker.recordFailure("gemini", "gemini-4-hydrogen", failureServerError, "server_error", "", start)
	c.breaker.recordFailure("gemini", "gemini-2.5-flash", failureServerError, "server_error", "", start)
	c.breaker.recordFailure("gemini", "gemini-2.5-flash", failureServerError, "server_error", "", start)
	c.breaker.recordFailure("groq", "openai/gpt-oss-120b", failureRateLimit, "rate_limited", "", start)

	*clock = start.Add(10 * time.Second)
	var geminiCalls int
	var groqCalls int
	c.httpClient = &http.Client{Transport: geminiTestTransport(func(*http.Request) (*http.Response, error) {
		geminiCalls++
		return httpResp(http.StatusOK, geminiRecognitionFixture), nil
	})}
	c.groqHTTPClient = &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
		groqCalls++
		return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Recovered\"}]"}}]}`), nil
	})}

	rows, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}})
	if err != nil || len(rows) != 1 || rows[0].Provider != "groq" || geminiCalls != 0 || groqCalls != 1 {
		t.Fatalf("expected single probe on earliest cooldown (groq): rows=%+v err=%v gemini=%d groq=%d", rows, err, geminiCalls, groqCalls)
	}
	// Success reset groq cooldown & provider state.
	if dec := c.breaker.check("groq", "openai/gpt-oss-120b", "k-groq", *clock); !dec.allowed {
		t.Fatalf("expected groq cooldown reset after probe recovery, got %+v", dec)
	}
	// Gemini models were not probed and remain on cooldown.
	if dec := c.breaker.check("gemini", "gemini-4-hydrogen", "k-gemini", *clock); dec.allowed {
		t.Fatalf("expected unprobed gemini model to remain on cooldown")
	}
}

func TestDynamicAttemptTimeoutCalculationAndBatchClamping(t *testing.T) {
	tests := []struct {
		name           string
		operation      string
		itemCount      int
		batchRemaining time.Duration // 0 means no batch cap
		want           time.Duration
	}{
		{name: "recognition_N1", operation: "recognition", itemCount: 1, want: 11500 * time.Millisecond},
		{name: "recognition_N5", operation: "recognition", itemCount: 5, want: 17500 * time.Millisecond},
		{name: "recognition_N20", operation: "recognition", itemCount: 20, want: 25 * time.Second},
		{name: "technical_slots_N1", operation: "technical_slots", itemCount: 1, want: 21500 * time.Millisecond},
		{name: "technical_slots_N2", operation: "technical_slots", itemCount: 2, want: 23 * time.Second},
		{name: "technical_slots_N5", operation: "technical_slots", itemCount: 5, want: 25 * time.Second},
		{name: "technical_slots_N1_clamped_by_batch", operation: "technical_slots", itemCount: 1, batchRemaining: 12 * time.Second, want: 12 * time.Second},
		{name: "localization_N1", operation: "localization", itemCount: 1, want: 9 * time.Second},
		{name: "localization_N5", operation: "localization", itemCount: 5, want: 13 * time.Second},
		{name: "localization_N20", operation: "localization", itemCount: 20, want: 20 * time.Second},
		{name: "metadata_repair_N1", operation: "metadata_repair", itemCount: 1, want: 9 * time.Second},
		{name: "recognition_N20_clamped_by_batch", operation: "recognition", itemCount: 20, batchRemaining: 7 * time.Second, want: 7 * time.Second},
		{name: "localization_N5_clamped_by_batch", operation: "localization", itemCount: 5, batchRemaining: 4 * time.Second, want: 4 * time.Second},
	}

	baseNow := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			computed := computeAttemptTimeout(tc.operation, tc.itemCount)
			var batchDeadline time.Time
			if tc.batchRemaining > 0 {
				batchDeadline = baseNow.Add(tc.batchRemaining)
			}
			got := clampTimeoutToBatch(computed, baseNow, batchDeadline)
			if got != tc.want {
				t.Fatalf("got=%v, want=%v", got, tc.want)
			}
		})
	}
}

func TestOperationSpecificCascadeOrdering(t *testing.T) {
	c := NewClient(&config.Config{
		GeminiModels: []string{"gemini-2.5-flash", "gemini-2.5-pro", "gemini-flash-lite-latest", "gemini-3.5-flash"},
	})
	recGemini := c.modelsForOperation(context.Background(), "recognition")
	wantRecGemini := []string{"gemini-2.5-pro", "gemini-3.5-flash", "gemini-2.5-flash", "gemini-flash-lite-latest"}
	if !slices.Equal(recGemini, wantRecGemini) {
		t.Fatalf("recognition gemini order = %v, want %v", recGemini, wantRecGemini)
	}
	locGemini := c.modelsForOperation(context.Background(), "localization")
	wantLocGemini := []string{"gemini-flash-lite-latest", "gemini-2.5-flash", "gemini-3.5-flash", "gemini-2.5-pro"}
	if !slices.Equal(locGemini, wantLocGemini) {
		t.Fatalf("localization gemini order = %v, want %v", locGemini, wantLocGemini)
	}

	groqCtx := WithGroqModelSelection(context.Background(), []string{"openai/gpt-oss-20b", "openai/gpt-oss-120b", "llama-3.3-70b-versatile"})
	wantGroq := []string{"openai/gpt-oss-120b", "llama-3.3-70b-versatile", "openai/gpt-oss-20b"}
	for _, op := range []string{"recognition", "localization", "metadata_repair"} {
		if got := c.groqModelsForOperation(groqCtx, op); !slices.Equal(got, wantGroq) {
			t.Fatalf("%s groq order = %v, want %v", op, got, wantGroq)
		}
	}
	wantDefaultGroq := []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"}
	for _, op := range []string{"recognition", "localization", "metadata_repair"} {
		if got := c.groqModelsForOperation(context.Background(), op); !slices.Equal(got, wantDefaultGroq) {
			t.Fatalf("%s default groq fallback = %v, want %v", op, got, wantDefaultGroq)
		}
	}

	mistralCtx := WithMistralModelSelection(context.Background(), []string{"mistral-small-latest", "mistral-large-latest", "mistral-medium-latest"})
	wantMistral := []string{"mistral-large-latest", "mistral-medium-latest", "mistral-small-latest"}
	for _, op := range []string{"recognition", "localization", "metadata_repair"} {
		if got := c.mistralModelsForOperation(mistralCtx, op); !slices.Equal(got, wantMistral) {
			t.Fatalf("%s mistral order = %v, want %v", op, got, wantMistral)
		}
	}
	wantDefaultMistral := []string{"mistral-large-latest", "mistral-medium-latest", "mistral-small-latest"}
	for _, op := range []string{"recognition", "localization", "metadata_repair"} {
		if got := c.mistralModelsForOperation(context.Background(), op); !slices.Equal(got, wantDefaultMistral) {
			t.Fatalf("%s default mistral fallback = %v, want %v", op, got, wantDefaultMistral)
		}
	}
}

func TestCircuitBreakerMistralRateLimitAuthAndHalfOpenProbe(t *testing.T) {
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	c, clock := newFakeClockClient(&config.Config{
		MistralAPIKey: "bad-mistral",
		MistralModels: []string{"mistral-large-latest"},
	}, start)
	calls := 0
	status := http.StatusTooManyRequests
	c.mistralHTTPClient = &http.Client{Transport: groqTransport(func(*http.Request) (*http.Response, error) {
		calls++
		switch status {
		case http.StatusTooManyRequests:
			return httpResp(http.StatusTooManyRequests, `{"error":"rate_limit"}`, "Retry-After", "45"), nil
		case http.StatusUnauthorized:
			return httpResp(http.StatusUnauthorized, `{"error":"unauthorized"}`), nil
		default:
			return httpResp(http.StatusOK, `{"choices":[{"message":{"content":"[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Signal\"}]"}}]}`), nil
		}
	})}

	// 429 with Retry-After: 45s applies a 45s model cooldown.
	if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err == nil {
		t.Fatal("expected 429 error")
	}
	dec := c.breaker.check("mistral", "mistral-large-latest", "bad-mistral", *clock)
	if dec.allowed || dec.cooldownUntil != start.Add(45*time.Second) {
		t.Fatalf("after 429: dec=%+v want until %v", dec, start.Add(45*time.Second))
	}

	// Half-open probe recovers when Mistral succeeds.
	*clock = start.Add(10 * time.Second)
	status = http.StatusOK
	rows, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}})
	if err != nil || len(rows) != 1 || rows[0].Provider != "mistral" {
		t.Fatalf("half-open probe recovery failed: rows=%+v err=%v", rows, err)
	}

	// 401 disables Mistral provider until API key rotates.
	status = http.StatusUnauthorized
	if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err == nil {
		t.Fatal("expected 401 error")
	}
	callsBefore := calls
	if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}}); err == nil || calls != callsBefore {
		t.Fatalf("expected disabled mistral provider to skip requests, calls=%d->%d err=%v", callsBefore, calls, err)
	}
	c.cfg.MistralAPIKey = "good-mistral"
	status = http.StatusOK
	rows, err = c.RecognizeBulk(context.Background(), []FileRecognitionContext{{RequestID: "recognition-0"}})
	if err != nil || len(rows) != 1 || rows[0].Provider != "mistral" {
		t.Fatalf("expected mistral recovery after key change: rows=%+v err=%v", rows, err)
	}
}

func TestRecognitionPromptGuardrailAndCooldownStructuredLogging(t *testing.T) {
	ev := FileRecognitionContext{
		RequestID: "recognition-0",
		RecognitionEvidence: tmdb.RecognitionEvidence{
			Reason:             "tmdb_no_match",
			OriginalFile:       "Ohrana.zvezd.2026.mkv",
			CleanTitle:         "Ohrana zvezd",
			TransliteratedHint: "Охрана звезд",
		},
	}
	prompt, err := buildPrompt([]FileRecognitionContext{ev})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`ai_reason is "tmdb_no_match"`, `"ai_reason":"tmdb_no_match"`, "do NOT echo them back as search_title"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})).With("log_schema_version", 2))
	defer slog.SetDefault(prev)

	start := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	c, _ := newFakeClockClient(&config.Config{
		GeminiAPIKey: "k-gemini",
		GeminiModels: []string{"gemini-2.5-flash", "gemini-flash-lite-latest"},
	}, start)
	c.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
		model := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1beta/models/"), ":generateContent")
		if model == "gemini-2.5-flash" {
			return httpResp(http.StatusServiceUnavailable, `{"error":{"code":503}}`), nil
		}
		return httpResp(http.StatusOK, geminiRecognitionFixture), nil
	})}
	if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{ev}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RecognizeBulk(context.Background(), []FileRecognitionContext{ev}); err != nil {
		t.Fatal(err)
	}

	var applied, skipped int
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		switch entry["msg"] {
		case "ai_cooldown_applied":
			applied++
		case "ai_cooldown_skipped":
			skipped++
		}
	}
	if applied == 0 || skipped == 0 {
		t.Fatalf("expected ai_cooldown_applied and ai_cooldown_skipped events, got applied=%d skipped=%d", applied, skipped)
	}
}

func TestClassifyFailureIgnoresCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if kind, _, _ := classifyFailure(ctx, errors.New("cancelled"), nil); kind != failureNone {
		t.Fatalf("expected failureNone when parentCtx cancelled, got %v", kind)
	}
}
