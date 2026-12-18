package ai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"movielist-app/internal/config"

	"golang.org/x/time/rate"
	"google.golang.org/genai"
)

// 🔴 ХІРУРГІЧНЕ ВТРУЧАННЯ: Транспорт для перехоплення запитів SDK і перенаправлення на локальний мок
type mockTransport struct {
	serverURL string
}

const geminiRecognitionFixture = `{"candidates":[{"content":{"parts":[{"text":"[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Fixture Movie\",\"media_type\":\"movie\"}]"}]}}]}`

func TestGetModelsFiltersTTS(t *testing.T) {
	client := NewClient(&config.Config{})
	client.SetModels([]string{
		"gemini-2.5-flash-preview-tts",
		"gemini-2.5-pro-preview-tts",
		"gemini-2.5-flash",
		"gemini-embedding-exp",
	})

	models := client.getModels()
	if len(models) != 1 || models[0] != "gemini-2.5-flash" {
		t.Fatalf("expected only gemini-2.5-flash, got %#v", models)
	}
}

func TestGeminiConfiguredCompatibility(t *testing.T) {
	ctx := context.Background()
	selected := []string{"gemini-4-neon", "models/gemini-4-hydrogen", "gemini-4-carbon", "gemini-fixture-future", "gemini-2.5-flash"}
	input := append(slices.Clone(selected), "gemini-flash-live", "gemini-fixture-video", "gemini-flash-preview", "gemini-flash-image", "gemini-flash-tts")
	fallback := config.DefaultGeminiModels()
	client := NewClient(&config.Config{GeminiModels: input})
	snapshot := WithModelSelection(ctx, input, nil, nil)
	if got := client.modelsForContext(ctx); !slices.Equal(got, selected) {
		t.Errorf("config=%v; want %v", got, selected)
	}
	client.SetModels(fallback)
	if got := client.modelsForContext(snapshot); !slices.Equal(got, selected) {
		t.Errorf("snapshot=%v; want %v", got, selected)
	}
	for _, c := range []*Client{client, NewClient(&config.Config{})} {
		if got := c.modelsForContext(ctx); !slices.Equal(got, fallback) {
			t.Errorf("fallback=%v; want %v", got, fallback)
		}
	}
}

func TestGeminiSnapshotCompatibilityOnWire(t *testing.T) {
	var paths []string
	client := NewClient(&config.Config{
		GeminiAPIKey: "fixture",
		GeminiModels: []string{"gemini-2.5-flash"},
	})
	client.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, ":generateContent") {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(geminiRecognitionFixture)), Header: make(http.Header)}, nil
	})}
	ctx := WithModelSelection(context.Background(), []string{"models/gemini-4-hydrogen", "gemini-2.5-flash"}, nil, nil)
	client.SetModels([]string{"gemini-2.5-pro"})
	rows, err := client.RecognizeBulk(ctx, []FileRecognitionContext{FileRecognitionContextFromPath("Fixture.Movie.mkv")})
	metrics := client.CallMetrics()
	t.Logf("wire=%v metrics=%+v", paths, metrics)
	if err != nil || len(rows) != 1 || rows[0] == nil || rows[0].Model != "models/gemini-4-hydrogen" ||
		metrics != (CallMetrics{RecognitionBatch: 1, GeminiGenerate: 1}) ||
		!slices.Equal(paths, []string{"/v1beta/models/gemini-4-hydrogen:generateContent"}) {
		t.Fatalf("rows=%+v err=%v paths=%v", rows, err, paths)
	}
}

func TestGeminiModelAvailabilityAcrossOperations(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			const first = "gemini-4-hydrogen"
			const reserve = "gemini-flash-lite-latest"
			var requested []string
			var recovered bool
			now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
			client := NewClient(&config.Config{GeminiAPIKey: "fixture", GeminiModels: []string{first, reserve}})
			client.now = func() time.Time { return now }
			client.limiter = rate.NewLimiter(rate.Inf, 1)
			client.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
				model := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1beta/models/"), ":generateContent")
				requested = append(requested, model)
				code, body := http.StatusOK, geminiRecognitionFixture
				if model == first && !recovered {
					code = status
					body = `{"error":{"code":` + strconv.Itoa(status) + `,"message":"fixture failure"}}`
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})}
			recognize := func(wantModel string, wantRequests ...string) {
				t.Helper()
				requested = nil
				rows, err := client.RecognizeBulk(context.Background(), []FileRecognitionContext{FileRecognitionContextFromPath("Fixture.Movie.mkv")})
				if err != nil || len(rows) != 1 || rows[0] == nil || rows[0].Model != wantModel || !slices.Equal(requested, wantRequests) {
					t.Fatalf("rows=%+v err=%v requests=%v; want model=%s requests=%v", rows, err, requested, wantModel, wantRequests)
				}
			}
			recognize(reserve, first, reserve)
			recognize(reserve, reserve)
			if status == http.StatusNotFound {
				client.RefreshModelAvailability()
			} else {
				now = now.Add(3 * time.Minute)
			}
			recovered = true
			recognize(first, first)
		})
	}
}

type geminiTestTransport func(*http.Request) (*http.Response, error)

func (f geminiTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRecognitionContextIncludesBoundedTransliterationHint(t *testing.T) {
	translit := FileRecognitionContextFromPath("Tretyi_lishnyi_2012_BDRip.avi")
	if translit.TransliteratedHint != "Третий лишний" {
		t.Fatalf("hint=%q", translit.TransliteratedHint)
	}
	english := FileRecognitionContextFromPath("Inception.2010.BDRip.mkv")
	if english.TransliteratedHint != "" {
		t.Fatalf("English title hint=%q", english.TransliteratedHint)
	}
	prompt, err := buildPrompt([]FileRecognitionContext{translit})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"transliterated_hint", "Третий лишний", "original filename", "no live TMDB access"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
}

func TestModelUnavailableErrorClassification(t *testing.T) {
	for _, message := range []string{"Error 404: model missing", "Status: NOT_FOUND", "model is no longer available"} {
		if !isModelUnavailableError(errors.New(message)) {
			t.Errorf("permanent model error not classified: %q", message)
		}
	}
	if isModelUnavailableError(errors.New("Error 503: high demand")) {
		t.Fatal("temporary 503 was classified as permanent")
	}
}

func (m *mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// safe to ignore: tests pass a valid httptest server URL.
	clonedURL, _ := url.Parse(m.serverURL)
	reqClone := req.Clone(req.Context())
	reqClone.URL.Scheme = clonedURL.Scheme
	reqClone.URL.Host = clonedURL.Host
	return http.DefaultTransport.RoundTrip(reqClone)
}

// Цей тест перевіряє РЕГРЕСІЮ: чи перемикається каскад на іншу модель
// при отриманні помилки від першої.
func TestGeminiCascadeFallback(t *testing.T) {
	// 1. Створюємо мок-сервер, який імітує API Google
	reqCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount++
		if reqCount == 1 {
			// Перша модель падає (наприклад, перевищено ліміти 429)
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error": {"message": "Quota exceeded"}}`))
			return
		}

		// Друга модель відповідає успішно
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// Валідна відповідь GenAI SDK
		w.Write([]byte(`{
			"candidates": [{
				"content": {
					"parts": [{"text": "[{\"request_id\":\"recognition-0\",\"action\":\"propose\",\"search_title\":\"Success Movie\",\"media_type\":\"movie\"}]"}]
				}
			}]
		}`))
	}))
	defer server.Close()

	// 2. Налаштовуємо клієнта
	cfg := &config.Config{
		GeminiAPIKey: "fake-key",
	}
	client := &Client{
		cfg:          cfg,
		limiter:      rate.NewLimiter(rate.Every(1*time.Millisecond), 1),
		activeModels: []string{"gemini-fail-flash-model", "gemini-success-flash-model"},
		// 🔴 ВИПРАВЛЕННЯ: Використовуємо наш кастомний транспорт
		httpClient: &http.Client{Transport: &mockTransport{serverURL: server.URL}},
	}
	client.quotaLocked.Store(false)

	// 3. Запускаємо запит
	ctx := context.Background()
	results, err := client.RecognizeBulk(ctx, []FileRecognitionContext{
		FileRecognitionContextFromPath("test.mkv"),
	})

	// 4. Перевірки
	if err != nil {
		t.Fatalf("Регресія: Каскад впав з помилкою замість перемикання: %v", err)
	}

	if len(results) == 0 || results[0].SearchTitle != "Success Movie" || results[0].Provider != "gemini" || results[0].Model != "gemini-success-flash-model" {
		t.Errorf("Отримано неправильний результат від резервної моделі")
	}

	if reqCount != 2 {
		t.Errorf("Очікувалось 2 HTTP запити (1 фейл, 1 успіх), але було %d", reqCount)
	}
}

func TestTranslateBulk_GeminiQuotaLockedFallsBackToMistral(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"choices": [{
				"message": {
					"content": "[{\"filename\":\"test.mkv\",\"title\":\"Офіційна назва\",\"plot\":\"Опис\"}]"
				}
			}]
		}`))
	}))
	defer server.Close()

	client := &Client{
		cfg:               &config.Config{MistralAPIKey: "test-key"},
		mistralHTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: &mistralTestTransport{serverURL: server.URL}},
	}
	client.quotaLocked.Store(true)

	results, err := client.TranslateBulk(context.Background(), []BulkTranslateItem{{Filename: "test.mkv", Title: "", OriginalTitle: "Original", Plot: "Plot"}})
	if err != nil {
		t.Fatalf("expected TranslateBulk to fall back to Mistral, got: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Filename != "test.mkv" || results[0].Title != "Офіційна назва" {
		t.Errorf("unexpected translated result: %#v", results[0])
	}
}

func TestTranslateBulk_Gemini429FallsBackToMistral(t *testing.T) {
	geminiCalls := 0
	mistralCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, ":generateContent") {
			geminiCalls++
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"code":429,"message":"Rate limit reached"}}`))
			return
		}
		mistralCalls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"choices": [{
				"message": {
					"content": "[{\"filename\":\"test.mkv\",\"title\":\"Офіційна назва\",\"plot\":\"Опис\"}]"
				}
			}]
		}`))
	}))
	defer server.Close()

	client := &Client{
		cfg: &config.Config{
			GeminiAPIKey:  "fake-key",
			MistralAPIKey: "test-key",
		},
		limiter:      rate.NewLimiter(rate.Every(1*time.Millisecond), 1),
		activeModels: []string{"gemini-2.5-flash", "gemini-flash-lite-latest"},
		httpClient:   &http.Client{Transport: &mockTransport{serverURL: server.URL}},
		mistralHTTPClient: &http.Client{Timeout: 5 * time.Second,
			Transport: &mistralTestTransport{serverURL: server.URL}},
	}
	client.quotaLocked.Store(false)

	results, err := client.TranslateBulk(context.Background(), []BulkTranslateItem{{Filename: "test.mkv", Title: "", OriginalTitle: "Original", Plot: "Plot"}})
	if err != nil {
		t.Fatalf("expected TranslateBulk to fall back to Mistral after 429, got: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Filename != "test.mkv" || results[0].Title != "Офіційна назва" {
		t.Errorf("unexpected translated result: %#v", results[0])
	}
	if geminiCalls != 2 || mistralCalls != 1 {
		t.Errorf("expected per-model 429 cooldown to try both Gemini models then reserve (2 Gemini + 1 Mistral), got gemini=%d mistral=%d", geminiCalls, mistralCalls)
	}
	// Immediate subsequent call skips both cooled-down Gemini models and goes directly to Mistral.
	if _, err := client.TranslateBulk(context.Background(), []BulkTranslateItem{{Filename: "test.mkv", Title: "", OriginalTitle: "Original", Plot: "Plot"}}); err != nil {
		t.Fatalf("second TranslateBulk failed: %v", err)
	}
	if geminiCalls != 2 || mistralCalls != 2 {
		t.Errorf("expected cooled-down Gemini models to be skipped on second call, got gemini=%d mistral=%d", geminiCalls, mistralCalls)
	}
}

func TestRecognizeBulk_GeminiQuotaLockedFallsBackToMistral(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		cfg:               &config.Config{MistralAPIKey: "test-key", MistralModels: []string{"mistral-large-latest"}},
		mistralHTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: &mistralTestTransport{serverURL: server.URL}},
	}
	client.quotaLocked.Store(true)

	contexts := []FileRecognitionContext{FileRecognitionContextFromPath("Enemy.2013.mkv")}
	results, err := client.RecognizeBulk(context.Background(), contexts)
	if err != nil {
		t.Fatalf("expected RecognizeBulk to fall back to Mistral when quota locked, got: %v", err)
	}
	if len(results) != 1 || results[0].SearchTitle != "Enemy" || results[0].Provider != "mistral" || results[0].Model != "mistral-large-latest" {
		t.Errorf("unexpected result: %+v", results)
	}
}

func TestRecognizeBulk_QuotaLockedNoReserve(t *testing.T) {
	client := &Client{
		cfg: &config.Config{},
	}
	client.quotaLocked.Store(true)

	_, err := client.RecognizeBulk(context.Background(), []FileRecognitionContext{
		FileRecognitionContextFromPath("test.mkv"),
	})
	if err == nil {
		t.Fatal("expected error when quota locked and no reserve key, got nil")
	}
	if !strings.Contains(err.Error(), "no recognition model available") {
		t.Errorf("expected 'no recognition model available' in error message, got: %v", err)
	}
}

func TestResetQuotaLock(t *testing.T) {
	c := &Client{cfg: &config.Config{}}
	c.quotaLocked.Store(true)
	c.ResetQuotaLock()

	if c.quotaLocked.Load() {
		t.Error("expected quota lock to be reset to false after ResetQuotaLock()")
	}
}

func TestRecognizeBulkRetriesOneMissingItem(t *testing.T) {
	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")
		payload := `[{"request_id":"recognition-0","action":"propose","search_title":"A","media_type":"movie"}]`
		if requestCount == 2 {
			payload = `[{"request_id":"recognition-1","action":"propose","search_title":"B","media_type":"movie"}]`
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":` + strconv.Quote(payload) + `}]}}]}`))
	}))
	defer server.Close()

	client := &Client{
		cfg:          &config.Config{GeminiAPIKey: "fake-key"},
		limiter:      rate.NewLimiter(rate.Inf, 1),
		activeModels: []string{"gemini-test-flash", "gemini-test-pro"},
		httpClient:   &http.Client{Transport: &mockTransport{serverURL: server.URL}},
	}
	results, err := client.RecognizeBulk(context.Background(), []FileRecognitionContext{
		FileRecognitionContextFromPath("a.mkv"),
		FileRecognitionContextFromPath("b.mkv"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if requestCount != 2 || len(results) != 2 || results[1].SearchTitle != "B" {
		t.Fatalf("requests=%d results=%+v", requestCount, results)
	}
	metrics := client.CallMetrics()
	if metrics.RecognitionBatch != 1 || metrics.GeminiGenerate != 2 {
		t.Fatalf("unexpected metrics: %+v", metrics)
	}
}

func TestCleanJSONHardening(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "think_with_brackets_before_fenced_json",
			input: "<think>Parsing [2xUkr,Eng] and {tmdb-272}...</think>\n```json\n[{\"request_id\":\"recognition-0\",\"action\":\"abstain\"}]\n```",
			want:  `[{"request_id":"recognition-0","action":"abstain"}]`,
		},
		{
			name:  "preamble_with_brackets_before_fenced_json",
			input: "File [2xUkr,Eng] analysis:\n```json\n[{\"filename\":\"a.mkv\",\"title\":\"Назва\",\"plot\":\"Опис\"}]\n```\nDone.",
			want:  `[{"filename":"a.mkv","title":"Назва","plot":"Опис"}]`,
		},
		{
			name:  "array_with_trailing_text",
			input: `[{"request_id":"recognition-0","action":"abstain"}] trailing explanation`,
			want:  `[{"request_id":"recognition-0","action":"abstain"}]`,
		},
		{
			name:  "array_with_trailing_brackets",
			input: `[{"request_id":"recognition-0","action":"abstain"}] note [extra]`,
			want:  `[{"request_id":"recognition-0","action":"abstain"}]`,
		},
		{
			name:  "already_valid_json",
			input: `[{"request_id":"recognition-0","action":"abstain"}]`,
			want:  `[{"request_id":"recognition-0","action":"abstain"}]`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanJSON(tc.input); got != tc.want {
				t.Fatalf("cleanJSON() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestQuotaErrorDetectionViaGenAIAPIError(t *testing.T) {
	if !isQuotaExhaustedError(genai.APIError{Code: http.StatusTooManyRequests, Message: "custom limit message"}) {
		t.Fatal("expected typed genai.APIError{Code: 429} to trigger quota detection")
	}
	if isQuotaExhaustedError(errors.New("tmdb id 42900 failed")) {
		t.Fatal("unrelated error containing substring 429 must not trigger quota detection")
	}
}

func TestTranslateBulkContinuesCascadeOnEmptyArrayOrEmptyParts(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		switch calls {
		case 1:
			// Empty parts (safety block)
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[]}}]}`))
		case 2:
			// Empty JSON array []
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"[]"}]}}]}`))
		default:
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"[{\"filename\":\"a.mkv\",\"title\":\"Назва\",\"plot\":\"Опис\"}]"}]}}]}`))
		}
	}))
	defer server.Close()

	client := &Client{
		cfg:          &config.Config{GeminiAPIKey: "fake-key"},
		limiter:      rate.NewLimiter(rate.Inf, 1),
		activeModels: []string{"gemini-2.5-flash", "gemini-2.5-pro", "gemini-flash-lite-latest"},
		httpClient:   &http.Client{Transport: &mockTransport{serverURL: server.URL}},
	}
	items, err := client.TranslateBulk(context.Background(), []BulkTranslateItem{{Filename: "a.mkv", Title: "Title", Plot: "Plot"}})
	if err != nil {
		t.Fatalf("TranslateBulk failed: %v", err)
	}
	if calls != 3 || len(items) != 1 || items[0].Title != "Назва" {
		t.Fatalf("calls=%d items=%+v, want 3 calls and 1 translated item", calls, items)
	}
}

func TestRecognizeBulkReserveBudgetExceeds15SecondsWithoutGemini(t *testing.T) {
	var remaining time.Duration
	client := &Client{
		cfg: &config.Config{MistralAPIKey: "test-key", MistralModels: []string{"mistral-large-latest"}},
		mistralHTTPClient: &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
			if deadline, ok := req.Context().Deadline(); ok {
				remaining = time.Until(deadline)
			}
			payload := `[{"request_id":"recognition-0","action":"propose","search_title":"Enemy","media_type":"movie"},{"request_id":"recognition-1","action":"abstain"},{"request_id":"recognition-2","action":"abstain"},{"request_id":"recognition-3","action":"abstain"},{"request_id":"recognition-4","action":"abstain"}]`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":` + strconv.Quote(payload) + `}}]}`)),
			}, nil
		})},
	}
	inputs := make([]FileRecognitionContext, 5)
	for i := range inputs {
		inputs[i] = FileRecognitionContextFromPath("Enemy.2013.mkv")
	}
	rows, err := client.RecognizeBulk(context.Background(), inputs)
	if err != nil || len(rows) != 5 || rows[0] == nil {
		t.Fatalf("RecognizeBulk failed: rows=%+v err=%v", rows, err)
	}
	if remaining <= 15*time.Second || remaining > computeAttemptTimeout("recognition", 5)+time.Second {
		t.Fatalf("reserve request budget = %v, want > 15s (dynamic batch timeout ~17.5s for N=5)", remaining)
	}
}

func TestRecognitionPromptRequiresRawJSON(t *testing.T) {
	prompt, err := buildPrompt([]FileRecognitionContext{FileRecognitionContextFromPath("Test.2024.mkv")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "raw JSON array without markdown") {
		t.Fatalf("recognitionPrompt missing raw JSON instruction")
	}
}

func TestGeminiConfiguredOrderStrictlyPreservedOnWireAndAfterWarmupFilter(t *testing.T) {
	configured := []string{
		"gemini-2.5-flash",
		"gemini-3.7-flash",
		"gemini-4-hydrogen",
		"gemini-3.5-flash",
		"gemini-flash-latest",
		"gemini-2.5-flash-lite",
	}
	var requested []string
	client := NewClient(&config.Config{
		GeminiAPIKey: "fixture",
		GeminiModels: configured,
	})
	client.limiter = rate.NewLimiter(rate.Inf, 1)
	client.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
		model := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1beta/models/"), ":generateContent")
		requested = append(requested, model)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(geminiRecognitionFixture)),
			Header:     make(http.Header),
		}, nil
	})}

	// 1. First configured model (gemini-2.5-flash) must run before newer version models (gemini-3.7-flash, gemini-4-hydrogen).
	rows, err := client.RecognizeBulk(context.Background(), []FileRecognitionContext{FileRecognitionContextFromPath("Fixture.Movie.mkv")})
	if err != nil || len(rows) != 1 || rows[0] == nil || rows[0].Model != "gemini-2.5-flash" {
		t.Fatalf("RecognizeBulk rows=%+v err=%v", rows, err)
	}
	if !slices.Equal(requested, []string{"gemini-2.5-flash"}) {
		t.Fatalf("requested order = %v; want [gemini-2.5-flash]", requested)
	}

	// 2. Warmup catalog filtering disables unavailable models without reshuffling the remaining configured order.
	client.SyncCatalogAvailability("gemini", configured, []string{
		"gemini-flash-latest",
		"gemini-3.5-flash",
		"gemini-2.5-flash-lite",
	})
	requested = nil
	rows, err = client.RecognizeBulk(context.Background(), []FileRecognitionContext{FileRecognitionContextFromPath("Fixture.Movie.mkv")})
	if err != nil || len(rows) != 1 || rows[0] == nil || rows[0].Model != "gemini-3.5-flash" {
		t.Fatalf("RecognizeBulk after warmup filter rows=%+v err=%v", rows, err)
	}
	if !slices.Equal(requested, []string{"gemini-3.5-flash"}) {
		t.Fatalf("requested order after warmup filter = %v; want [gemini-3.5-flash]", requested)
	}

	// 3. TranslateBulk also respects exact configured order (does not promote -lite ahead of flash).
	requested = nil
	client.httpClient = &http.Client{Transport: geminiTestTransport(func(req *http.Request) (*http.Response, error) {
		model := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1beta/models/"), ":generateContent")
		requested = append(requested, model)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"[{\"filename\":\"a.mkv\",\"title\":\"Назва\",\"plot\":\"Опис\"}]"}]}}]}`)),
			Header:     make(http.Header),
		}, nil
	})}
	if _, err := client.TranslateBulk(context.Background(), []BulkTranslateItem{{Filename: "a.mkv", Title: "Title", Plot: "Plot"}}); err != nil {
		t.Fatalf("TranslateBulk failed: %v", err)
	}
	if !slices.Equal(requested, []string{"gemini-3.5-flash"}) {
		t.Fatalf("TranslateBulk requested order = %v; want [gemini-3.5-flash]", requested)
	}
}
