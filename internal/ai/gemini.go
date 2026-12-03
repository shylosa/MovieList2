package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"

	"golang.org/x/time/rate"
	"google.golang.org/genai"
)

func isQuotaExhaustedError(err error) bool {
	if err == nil {
		return false
	}
	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "429") ||
		strings.Contains(errStr, "resource_exhausted") ||
		strings.Contains(errStr, "quota exceeded") ||
		strings.Contains(errStr, "generate_content_free_tier")
}

// FileRecognitionContext — структурований контекст файлу для промпту Gemini.
type FileRecognitionContext struct {
	ID                 int    `json:"id"`
	RequestID          string `json:"request_id"`
	OriginalFile       string `json:"original_file"`
	FilePath           string `json:"-"`
	CleanTitle         string `json:"parsed_title"`
	TransliteratedHint string `json:"transliterated_hint,omitempty"`
	Year               int    `json:"parsed_year,omitempty"`
	MediaType          string `json:"parsed_media_type"`
	ParentDir          string `json:"parent_folder,omitempty"`
	IMDBID             string `json:"imdb_id,omitempty"`
	PreviousRejection  string `json:"previous_rejection,omitempty"`
	PreviousENTitle    string `json:"previous_en_title,omitempty"`
	PreviousModel      string `json:"-"`
}

// FileRecognitionContextFromPath будує контекст із повного шляху або basename.
func FileRecognitionContextFromPath(path string) FileRecognitionContext {
	parsed := tmdb.ParseFilename(path)
	year := 0
	if parsed.Year > 0 {
		year = parsed.Year
	}
	return FileRecognitionContext{
		OriginalFile:       filepath.Base(path),
		FilePath:           path,
		CleanTitle:         parsed.CleanTitle,
		TransliteratedHint: tmdb.TransliterationHintFromPath(path),
		Year:               year,
		MediaType:          string(parsed.MediaType),
		ParentDir:          parsed.ParentDir,
		IMDBID:             parsed.IMDBID,
	}
}

// RecognizedTitle — відповідь Gemini для одного файлу.
//
// Стратегія мержу з TMDB (пріоритет завжди у TMDB):
//
//	TMDB поле непорожнє → беремо TMDB
//	TMDB поле порожнє   → беремо Gemini як fallback
//
// Виняток: en_title та year — тільки для пошуку в TMDB, не зберігаємо напряму.
type RecognizedTitle struct {
	ID                int     `json:"id"`
	RequestID         string  `json:"request_id"`
	OriginalFile      string  `json:"original_file"` // копія basename для перевірки узгодженості
	ENTitle           string  `json:"en_title"`      // оригінальна англійська назва (для TMDB пошуку)
	OriginalTitle     string  `json:"original_title,omitempty"`
	Year              *int    `json:"year"`
	PossibleYears     []int   `json:"possible_years,omitempty"`
	MediaType         string  `json:"media_type"` // "movie" або "tv"
	Country           string  `json:"country,omitempty"`
	DirectorOrCreator string  `json:"director_or_creator,omitempty"`
	Status            string  `json:"status,omitempty"`
	Reason            string  `json:"reason,omitempty"`
	Confidence        float64 `json:"confidence"` // Оцінка впевненості 0.0-1.0, 0 якщо не вказано
	Provider          string  `json:"-"`
	Model             string  `json:"-"`
	missingID         bool
}

type Client struct {
	cfg                   *config.Config
	modelTimeout          time.Duration
	limiter               *rate.Limiter
	grokLimiter           *rate.Limiter
	quotaLocked           atomic.Bool
	recognitionBatchCalls atomic.Int64
	recognitionRetryCalls atomic.Int64
	disambiguationCalls   atomic.Int64
	geminiGenerateCalls   atomic.Int64
	grokCalls             atomic.Int64
	groqCalls             atomic.Int64
	// 🟢 ДОДАНО: Динамічний каскад та м'ютекс для його захисту
	activeGrokModels  []string
	activeModels      []string
	modelsMu          sync.RWMutex
	unavailableModels sync.Map
	genaiClient       *genai.Client
	initMu            sync.Mutex
	httpClient        *http.Client // 🔴 ДОДАНО ДЛЯ ТЕСТІВ: Дозволяє мокувати відповіді API
	grokHTTPClient    *http.Client
	groqHTTPClient    *http.Client
}

type CallMetrics struct {
	RecognitionBatch int64
	RecognitionRetry int64
	Disambiguation   int64
	GeminiGenerate   int64
	Grok             int64
	Groq             int64
}

func (c *Client) ResetCallMetrics() {
	c.recognitionBatchCalls.Store(0)
	c.recognitionRetryCalls.Store(0)
	c.disambiguationCalls.Store(0)
	c.geminiGenerateCalls.Store(0)
	c.grokCalls.Store(0)
	c.groqCalls.Store(0)
}

func (c *Client) CallMetrics() CallMetrics {
	return CallMetrics{
		RecognitionBatch: c.recognitionBatchCalls.Load(),
		RecognitionRetry: c.recognitionRetryCalls.Load(),
		Disambiguation:   c.disambiguationCalls.Load(),
		GeminiGenerate:   c.geminiGenerateCalls.Load(),
		Grok:             c.grokCalls.Load(),
		Groq:             c.groqCalls.Load(),
	}
}

func NewClient(cfg *config.Config) *Client {
	return &Client{
		cfg: cfg,
		// rate.Every(4 * time.Second) = 15 RPM. Burst = 1.
		limiter: rate.NewLimiter(rate.Every(4*time.Second), 1),
		// Grok: rate.Every(2 * time.Second) = 30s per minute, burst=1 (conservative)
		grokLimiter:    rate.NewLimiter(rate.Every(2*time.Second), 1),
		grokHTTPClient: &http.Client{},
		groqHTTPClient: &http.Client{},
	}
}

// SetModels дозволяє оновити список доступних моделей "на льоту"
func (c *Client) SetModels(models []string) {
	c.modelsMu.Lock()
	defer c.modelsMu.Unlock()
	// Копіюємо слайс, щоб уникнути data race
	c.activeModels = append([]string(nil), models...)
	c.unavailableModels.Range(func(key, _ any) bool {
		c.unavailableModels.Delete(key)
		return true
	})
}

// RefreshModelAvailability permits retrying models disabled after an earlier 404.
// It leaves every operation's captured model order unchanged.
func (c *Client) RefreshModelAvailability() {
	c.unavailableModels.Range(func(key, _ any) bool {
		c.unavailableModels.Delete(key)
		return true
	})
}

// getModels повертає актуальний список моделей для каскаду
func (c *Client) getModels() []string {
	c.modelsMu.RLock()
	defer c.modelsMu.RUnlock()

	var candidates []string
	// Пріоритет 1: Динамічний список від API
	if len(c.activeModels) > 0 {
		candidates = append([]string(nil), c.activeModels...)
	} else if len(c.cfg.GeminiModels) > 0 {
		// Пріоритет 2: Конфіг
		candidates = append([]string(nil), c.cfg.GeminiModels...)
	} else {
		// Пріоритет 3: Хардкод-фолбек
		candidates = []string{"gemini-2.5-flash", "gemini-flash-lite-latest"}
	}

	return filterGeminiModels(candidates)
}

func filterGeminiModels(candidates []string) []string {
	var filtered []string
	for _, m := range candidates {
		mLower := strings.ToLower(m)
		// Exclude embedding, audio, tts, robotics, computer-use
		if strings.Contains(mLower, "embedding") ||
			strings.Contains(mLower, "audio") ||
			strings.Contains(mLower, "tts") ||
			strings.Contains(mLower, "image") ||
			strings.Contains(mLower, "preview") ||
			strings.Contains(mLower, "robotics") ||
			strings.Contains(mLower, "computer-use") {
			continue
		}
		// Include only flash, pro, and lite
		if strings.Contains(mLower, "flash") ||
			strings.Contains(mLower, "pro") ||
			strings.Contains(mLower, "lite") {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

func (c *Client) waitForRateLimit(ctx context.Context) error {
	return c.limiter.Wait(ctx)
}

// getGenaiClient ліниво ініціалізує singleton genai.Client.
func (c *Client) getGenaiClient(ctx context.Context) (*genai.Client, error) {
	c.initMu.Lock()
	defer c.initMu.Unlock()

	if c.genaiClient != nil {
		return c.genaiClient, nil
	}
	if c.cfg.GeminiAPIKey == "" {
		return nil, fmt.Errorf("gemini: API key not configured")
	}

	clientConfig := &genai.ClientConfig{
		APIKey:  c.cfg.GeminiAPIKey,
		Backend: genai.BackendGeminiAPI,
	}
	// 🔴 ХІРУРГІЧНЕ ВТРУЧАННЯ: Якщо є тестовий клієнт — використовуємо його
	if c.httpClient != nil {
		clientConfig.HTTPClient = c.httpClient
	}

	client, err := genai.NewClient(ctx, clientConfig)
	if err != nil {
		return nil, fmt.Errorf("помилка ініціалізації genai: %w", err)
	}

	c.genaiClient = client
	return c.genaiClient, nil
}

// Close залишено для уніфікованого lifecycle API клієнта.
// У поточній версії google.golang.org/genai Client не має методу Close().
func (c *Client) Close() {}

// ResetQuotaLock clears the Gemini quota lock flag so that recovered quotas
// are retried in the next scan session rather than skipped permanently.
func (c *Client) ResetQuotaLock() {
	if c.quotaLocked.CompareAndSwap(true, false) {
		slog.Info("gemini_quota_lock_reset")
	}
}

// RecognizeBulk повертає по одній позиції на вхідний контекст у тому самому
// порядку. nil у позиції означає відсутню або неоднозначну відповідь.
func (c *Client) RecognizeBulk(ctx context.Context, contexts []FileRecognitionContext) (_ []*RecognizedTitle, batchErr error) {
	ctx, cancel := WithBatchBudget(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(contexts) == 0 {
		return nil, nil
	}

	prepared := append([]FileRecognitionContext(nil), contexts...)
	usedKeys := make(map[string]bool, len(prepared))
	for i := range prepared {
		key := prepared[i].RequestID
		if key != "" && !usedKeys[key] {
			usedKeys[key] = true
			continue
		}
		prepared[i].RequestID = ""
	}
	for i := range prepared {
		if prepared[i].RequestID != "" {
			continue
		}
		key := fmt.Sprintf("recognition-%d", i)
		for usedKeys[key] {
			key += "-"
		}
		prepared[i].RequestID = key
		usedKeys[key] = true
	}
	batch := startRecognitionBatch(ctx, "recognition", prepared)
	batch.undelivered = len(prepared)
	defer func() { batch.finish(batchErr) }()
	prompt, err := buildPrompt(prepared)
	if err != nil {
		return nil, fmt.Errorf("build_prompt: %w", err)
	}
	utils.LoggerWithTrace(ctx).Info("gemini_recognition_start", slog.Int("file_count", len(contexts)))
	c.recognitionBatchCalls.Add(1)

	results, err := c.requestWithRetry(batch.ctx, prompt)
	if err != nil {
		return nil, err
	}
	return c.retryMissingRecognitions(batch.ctx, prepared, results)
}

// RetryRecognition makes one model call for the unresolved subset. The caller
// supplies unique request IDs and receives correlated slots without singleton retries.
func (c *Client) RetryRecognition(ctx context.Context, inputs []FileRecognitionContext) (_ []*RecognizedTitle, batchErr error) {
	ctx, cancel := WithBatchBudget(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil || len(inputs) == 0 {
		return nil, err
	}
	batch := startRecognitionBatch(ctx, "semantic_retry", inputs)
	batch.undelivered = len(inputs)
	ctx = batch.ctx
	defer func() { batch.finish(batchErr) }()
	prompt, err := buildPrompt(inputs)
	if err != nil {
		return nil, err
	}
	prompt += "\nThe previous pass found no verified identity for these files. Treat previous_en_title as a rejected hypothesis. Use previous_rejection to reconsider each file and propose a verifiable alternative. Leave it unresolved if the file evidence is insufficient."

	var provider, model string
	choose := func(candidate string) bool {
		if model == "" {
			model = candidate
		}
		if slices.ContainsFunc(inputs, func(input FileRecognitionContext) bool {
			return input.PreviousModel == candidate
		}) {
			return false
		}
		model = candidate
		return true
	}
	if !c.quotaLocked.Load() && c.cfg.GeminiAPIKey != "" {
		for _, candidate := range c.modelsForContext(ctx) {
			if _, unavailable := c.unavailableModels.Load(candidate); !unavailable && choose(candidate) {
				break
			}
		}
	}
	switch {
	case model != "":
		provider = "gemini"
	case c.cfg.GroqAPIKey != "":
		provider = "groq"
		for _, candidate := range c.groqModelsForContext(ctx) {
			if choose(candidate) {
				break
			}
		}
	case c.cfg.GrokAPIKey != "":
		provider = "grok"
		for _, candidate := range c.grokModelsForContext(ctx) {
			if choose(candidate) {
				break
			}
		}
	}
	if model == "" {
		return nil, nil
	}

	utils.LoggerWithTrace(ctx).Info("ai_semantic_retry",
		slog.String("provider", provider), slog.String("model", model), slog.Int("file_count", len(inputs)))
	var results []RecognizedTitle
	switch provider {
	case "gemini":
		// A nil SDK RetryOptions uses a single HTTP attempt.
		results, err = c.makeRequest(ctx, prompt, model)
	case "groq":
		results, err = c.groqRecognizeFallback(WithGroqModelSelection(ctx, []string{model}), prompt)
	case "grok":
		results, err = c.grokRecognizeFallback(WithModelSelection(ctx, nil, []string{model}), prompt)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	for i := range results {
		results[i].Provider, results[i].Model = provider, model
	}
	ordered := make([]*RecognizedTitle, len(inputs))
	for i, input := range inputs {
		var seen bool
		ordered[i], seen = matchRecognition(input, results, true)
		if seen {
			batch.undelivered--
		}
	}
	batch.valid = validRecognitions(ordered)
	return ordered, nil
}

func (c *Client) retryMissingRecognitions(ctx context.Context, contexts []FileRecognitionContext, results []RecognizedTitle) ([]*RecognizedTitle, error) {
	batch, _ := ctx.Value(aiBatchKey{}).(*aiBatch)
	idCounts := make(map[int]int, len(contexts))
	for _, input := range contexts {
		idCounts[input.ID]++
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	ordered := make([]*RecognizedTitle, len(contexts))
	var missing []int
	for i, input := range contexts {
		result, seen := matchRecognition(input, results, idCounts[input.ID] == 1)
		ordered[i] = result
		if !seen {
			missing = append(missing, i)
		}
	}
	var retryErr error
	for _, i := range missing {
		if ctx.Err() != nil {
			break
		}
		input := contexts[i]
		utils.LoggerWithTrace(ctx).Warn("gemini_recognition_retry_missing", "request_id", input.RequestID)
		c.recognitionRetryCalls.Add(1)
		prompt, err := buildPrompt([]FileRecognitionContext{input})
		if err != nil {
			return nil, err
		}
		parent := ctx
		if batch != nil {
			parent = utils.LogScope(batch.parent, nil, "parent_batch_id", batch.id)
		}
		retryBatch := startRecognitionBatch(parent, "missing_response_retry", []FileRecognitionContext{input})
		retryBatch.undelivered = 1
		retry, err := c.requestWithRetry(retryBatch.ctx, prompt)
		if err == nil {
			var seen bool
			ordered[i], seen = matchRecognition(input, retry, true)
			if seen {
				retryBatch.undelivered = 0
			}
			retryBatch.valid = validRecognitions(ordered[i : i+1])
		}
		retryBatch.finish(err)
		if errors.Is(err, context.DeadlineExceeded) {
			retryErr = err
			break
		}
		if err != nil {
			utils.LoggerWithTrace(ctx).Warn("gemini_recognition_retry_failed", "request_id", input.RequestID, "reason_code", aiFailureReason(err, 0))
		}
	}
	if batch != nil {
		batch.valid = validRecognitions(ordered)
		batch.undelivered = 0
		for _, i := range missing {
			if ordered[i] == nil {
				batch.undelivered++
			}
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	if ctx.Err() != nil {
		retryErr = ctx.Err()
	}
	return ordered, retryErr
}

// A conflicting response occupies its slot but yields no hypothesis. This
// keeps the existing singleton budget for missing slots.
func matchRecognition(input FileRecognitionContext, results []RecognizedTitle, uniqueID bool) (*RecognizedTitle, bool) {
	hasRequest := slices.ContainsFunc(results, func(row RecognizedTitle) bool {
		return row.RequestID != "" && row.RequestID == input.RequestID
	})
	var matched *RecognizedTitle
	seen := false
	for _, row := range results {
		if hasRequest {
			if row.RequestID != input.RequestID {
				continue
			}
		} else {
			if row.RequestID != "" || row.ID != input.ID {
				continue
			}
			seen = true
			// An omitted id previously decoded as zero and consumed that slot.
			// Keep its retry budget without treating omission as an explicit id.
			if row.missingID {
				continue
			}
			if !uniqueID {
				return nil, true
			}
		}
		seen = true
		if row.OriginalFile != "" && row.OriginalFile != input.OriginalFile {
			return nil, true
		}
		row.ID, row.RequestID, row.OriginalFile = input.ID, input.RequestID, input.OriginalFile
		row.missingID = false
		if matched == nil {
			matched = &row
		} else if !reflect.DeepEqual(*matched, row) {
			return nil, true
		}
	}
	return matched, seen
}

func (c *Client) requestWithRetry(ctx context.Context, prompt string) ([]RecognizedTitle, error) {
	// Quota locked: skip Gemini cascade entirely and go straight to Grok.
	if c.quotaLocked.Load() {
		utils.LoggerWithTrace(ctx).Warn("gemini_quota_lock_skip_to_grok", "reason_code", "quota_lock")
		logAIFallback(ctx, "gemini", c.reserveProvider(), "quota_lock")
		return c.grokRecognizeFallback(ctx, prompt)
	}
	var lastErr error
	models := c.modelsForContext(ctx) // 🟢: Беремо актуальний каскад

	// Йдемо по списку моделей (каскад)
	for i, modelName := range models {
		if _, unavailable := c.unavailableModels.Load(modelName); unavailable {
			continue
		}
		// Перевіряємо чи не скасовано контекст користувачем
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		if i > 0 {
			utils.LoggerWithTrace(ctx).Info("gemini_cascade_switch",
				slog.String("model", modelName),
				slog.Int("cascade_index", i), "reason_code", aiFailureReason(lastErr, 0),
			)
		}

		// Робимо запит до поточної моделі
		result, err := c.makeRequest(ctx, prompt, modelName)
		if err == nil {
			for index := range result {
				result[index].Provider = "gemini"
				result[index].Model = modelName
			}
			// Успіх! Повертаємо результат, не чіпаємо інші моделі
			if i > 0 {
				utils.LoggerWithTrace(ctx).Info("gemini_backup_model_success", slog.String("model", modelName))
			}
			return result, nil
		}

		// Якщо помилка, записуємо її і йдемо на наступну ітерацію (до наступної моделі)
		lastErr = err
		if isModelUnavailableError(err) {
			c.unavailableModels.Store(modelName, true)
			utils.LoggerWithTrace(ctx).Warn("gemini_model_disabled", slog.String("model", modelName))
		}
		utils.LoggerWithTrace(ctx).Warn("gemini_model_failed",
			slog.String("model", modelName),
			slog.Any("error", err),
		)
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// Grok fallback after all Gemini models failed.
	logAIFallback(ctx, "gemini", c.reserveProvider(), aiFailureReason(lastErr, 0))
	result, grokErr := c.grokRecognizeFallback(ctx, prompt)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if grokErr == nil {
		return result, nil
	}
	utils.LoggerWithTrace(ctx).Warn("grok_recognize_fallback_failed", slog.Any("error", grokErr))
	return nil, fmt.Errorf("all AI models unavailable (incl. Grok): gemini=%w; grok=%w", lastErr, grokErr)
}

func isModelUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "404") || strings.Contains(message, "not_found") ||
		strings.Contains(message, "no longer available")
}

func (c *Client) makeRequest(ctx context.Context, prompt, modelName string) (result []RecognizedTitle, requestErr error) {
	ctx, cancel := c.withModelBudget(ctx)
	defer cancel()
	defer finishModelAttempt(ctx, &result, &requestErr)
	if err := c.waitForRateLimit(ctx); err != nil {
		return nil, err
	}

	client, err := c.getGenaiClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("помилка genai клієнта: %w", err)
	}

	config := &genai.GenerateContentConfig{
		Temperature:      genai.Ptr[float32](0.05),
		ResponseMIMEType: "application/json",
		ResponseSchema:   buildGenAISchema(),
		ThinkingConfig:   geminiThinking(modelName),
	}

	c.geminiGenerateCalls.Add(1)
	observation := startAIRequest(ctx, "gemini", modelName)
	observation.thinking = thinkingSetting(config.ThinkingConfig)
	defer func() {
		finishModelAttempt(ctx, &result, &requestErr)
		observation.finish(requestErr)
	}()
	resp, err := client.Models.GenerateContent(ctx, modelName, genai.Text(prompt), config)
	observation.geminiResponse(resp, err)
	if err != nil {
		if isQuotaExhaustedError(err) {
			if c.quotaLocked.CompareAndSwap(false, true) {
				utils.LoggerWithTrace(ctx).Warn("gemini_quota_lock_enabled", slog.Any("error", err))
			}
		}
		return nil, fmt.Errorf("помилка API Gemini: %w", err)
	}

	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0] == nil ||
		resp.Candidates[0].Content == nil || len(resp.Candidates[0].Content.Parts) == 0 {
		return nil, fmt.Errorf("модель повернула порожню відповідь")
	}

	results, err := parseRecognizeResponse(resp.Text())
	if err == nil {
		count := len(results)
		observation.results = &count
	}
	return results, err
}

func parseRecognizeResponse(raw string) ([]RecognizedTitle, error) {
	cleaned := cleanJSON(raw)
	var rows []struct {
		RecognizedTitle
		ID *int `json:"id"`
	}
	if err := json.Unmarshal([]byte(cleaned), &rows); err != nil {
		return nil, fmt.Errorf("неможливо розпарсити JSON від моделі: %w", err)
	}
	results := make([]RecognizedTitle, len(rows))
	for i, row := range rows {
		results[i] = row.RecognizedTitle
		results[i].missingID = row.ID == nil
		if row.ID != nil {
			results[i].ID = *row.ID
		}
	}
	return results, nil
}

// cleanJSON attempts to extract the JSON payload from model responses that may
// include surrounding text, markdown fences, or other noise. It is intentionally
// simple and uses string searches (not regex) to avoid allocating compiled
// patterns per-call. Returns the original string if no obvious JSON boundaries
// are found.
func cleanJSON(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}

	// Fast path: already looks like JSON array or object
	if s[0] == '[' || s[0] == '{' {
		return s
	}

	// Find first occurrences of array/object starts
	idxArr := strings.IndexByte(s, '[')
	idxObj := strings.IndexByte(s, '{')

	// Choose the earliest positive index (or the one that exists)
	start := -1
	isArray := false
	if idxArr >= 0 && (idxObj == -1 || idxArr < idxObj) {
		start = idxArr
		isArray = true
	} else if idxObj >= 0 {
		start = idxObj
		isArray = false
	}

	if start == -1 {
		return s
	}

	// Find last matching closing bracket for the chosen type
	if isArray {
		end := strings.LastIndexByte(s, ']')
		if end > start {
			return strings.TrimSpace(s[start : end+1])
		}
	} else {
		end := strings.LastIndexByte(s, '}')
		if end > start {
			return strings.TrimSpace(s[start : end+1])
		}
	}

	// Fallback: return original to allow the caller to surface a parse error
	return s
}

// buildGenAISchema — типізована схема для structured output у genai SDK.
func buildGenAISchema() *genai.Schema {
	return &genai.Schema{
		Type: genai.TypeArray,
		Items: &genai.Schema{
			Type: genai.TypeObject,
			Properties: map[string]*genai.Schema{
				"id":                  {Type: genai.TypeInteger, Description: "exact integer identifier from input"},
				"request_id":          {Type: genai.TypeString, Description: "exact request_id from input"},
				"original_file":       {Type: genai.TypeString, Description: "exact original filename as provided, unchanged"},
				"en_title":            {Type: genai.TypeString, Description: "original English title for TMDB search. Must be the international release title, not a translation."},
				"original_title":      {Type: genai.TypeString, Description: "official original-language title, empty if unknown"},
				"year":                {Type: genai.TypeInteger, Nullable: genai.Ptr(true), Description: "release year. null if uncertain."},
				"possible_years":      {Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeInteger}},
				"media_type":          {Type: genai.TypeString, Description: "\"movie\" or \"tv\". Use \"tv\" only for clear series markers."},
				"country":             {Type: genai.TypeString, Description: "production country, empty if unknown"},
				"director_or_creator": {Type: genai.TypeString, Description: "director for movie or creator for TV, empty if unknown"},
				"status":              {Type: genai.TypeString, Description: "resolved, ambiguous, or unresolved"},
				"reason":              {Type: genai.TypeString, Description: "short machine-readable reason"},
				"confidence":          {Type: genai.TypeNumber, Description: "Confidence score 0.0-1.0, 0 if not provided."},
			},
			Required: []string{"id", "request_id", "original_file", "en_title", "original_title", "possible_years", "media_type", "country", "director_or_creator", "status", "reason", "confidence"},
		},
	}
}

func buildBulkTranslateSchema() *genai.Schema {
	return &genai.Schema{
		Type: genai.TypeArray,
		Items: &genai.Schema{
			Type: genai.TypeObject,
			Properties: map[string]*genai.Schema{
				"filename":       {Type: genai.TypeString},
				"title":          {Type: genai.TypeString},
				"original_title": {Type: genai.TypeString},
				"plot":           {Type: genai.TypeString},
			},
			Required: []string{"filename", "title", "plot"},
		},
	}
}

// buildPrompt — compact recognition prompt for Gemini (schema defines response fields).
func buildPrompt(contexts []FileRecognitionContext) (string, error) {
	filesJSON, err := json.Marshal(contexts)
	if err != nil {
		return "", fmt.Errorf("build_prompt_marshal: %w", err)
	}
	if len(filesJSON) == 0 || string(filesJSON) == "null" {
		return "", fmt.Errorf("build_prompt: empty contexts")
	}
	return fmt.Sprintf(`You are a movie database expert. Find the OFFICIAL ORIGINAL (English) title on TMDB for each file.
CRITICAL: DO NOT translate localized titles literally — find the actual global release.
Example: "Moj malenkij angel" ≠ "My Little Angel" → actual title is "Foster".

Input JSON (TRUST parsed_year and parsed_media_type — do not re-guess them):
%s
"request_id" and "original_file" in your response MUST exactly match the input.

MERGE STRATEGY: "en_title" is used to search TMDB. TMDB data always wins.
Return "" if uncertain — a miss is better than a hallucination.

TRANSLITERATION EXAMPLES (Latin-script dub titles → original EN release):
- "Vrag" → "Enemy" (2013)
- "Banshi Inisherina" → "The Banshees of Inisherin"
- "Nochnoj Rejs" → "Red Eye" (2005)
- "Ubiystvennyiy podkast" → find actual EN title, do not guess

When "transliterated_hint" is present, treat it as a localized theatrical/release title,
not as an English title to translate literally. Resolve the actual original TMDB work.
- "Третий лишний" (2012) → "Ted"
- "Дорожное приключение" (2000) → "Road Trip"

CYRILLIC / LOCALIZED EXAMPLES (completely different from literal meaning):
- "Убийца 2. Против всех" → "Sicario: Day of the Soldado"
- "Иллюзия обмана 3" → "Now You See Me 3"
- "Отпуск на двоих" (2026) → "People We Meet on Vacation"
- "Список подозреваемых" (2024) → "Boneyard"

RULES:
1. en_title: exact TMDB-searchable title. "" if not 100%% certain — do NOT guess.
2. year: use parsed_year from input; if absent extract from filename; null if uncertain.
3. media_type: use parsed_media_type from input; "tv" only for S01/Season markers; default "movie".
4. status: resolved only when the identity is reliable; ambiguous for multiple plausible works; unresolved when unknown.
5. Return exactly one output per input. Never return or invent a TMDB ID.

Return ONLY a raw JSON array. No markdown, no explanation.`, string(filesJSON)), nil
}

type BulkTranslateItem struct {
	Filename      string `json:"filename"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title,omitempty"` // 🟢 НОВЕ: для контексту при перекладі
	Plot          string `json:"plot"`
}

// TranslateBulk виконує пакетний переклад назв та описів за один HTTP-запит.
func (c *Client) TranslateBulk(ctx context.Context, items []BulkTranslateItem) ([]BulkTranslateItem, error) {
	if len(items) == 0 {
		return nil, nil
	}

	// safe to ignore: BulkTranslateItem contains only JSON-marshalable primitive fields.
	inputJSON, _ := json.Marshal(items)

	prompt := fmt.Sprintf(`Localize each item to official Ukrainian title (and plot when provided). Keep "filename" unchanged. Use original_title (when provided) as context to find the correct official Ukrainian title. If no official UA title exists, keep original_title in "title". Input:
%s
Return ONLY a raw JSON array.`, string(inputJSON))
	return c.translateObserved(ctx, "localization", items, prompt)
}

// TranslateMetadata localizes supplied fields only; it cannot identify entities.
func (c *Client) TranslateMetadata(ctx context.Context, items []BulkTranslateItem) ([]BulkTranslateItem, error) {
	if len(items) == 0 {
		return nil, nil
	}
	inputJSON, _ := json.Marshal(items)
	prompt := fmt.Sprintf(`Translate supplied non-empty fields into Ukrainian. This is metadata repair for already identified entities, not movie identification. Keep filename unchanged. Leave empty title/plot fields empty. Translate plot faithfully without inventing facts or creatively rewriting it. Do not generate a plot when the input plot is empty. For title use only a known official Ukrainian title; if unknown preserve original_title, never invent a localized title. Do not translate person names. Return ONLY a raw JSON array with filename, title, plot. Input:
%s`, string(inputJSON))
	return c.translateObserved(ctx, "metadata_repair", items, prompt)
}

func (c *Client) translateObserved(ctx context.Context, operation string, items []BulkTranslateItem, prompt string) ([]BulkTranslateItem, error) {
	ctx, cancel := WithBatchBudget(ctx)
	defer cancel()
	batch := startLocalizationBatch(ctx, operation, items)
	results, err := c.translateBulkPrompt(batch.ctx, prompt)
	if ctx.Err() != nil {
		results, err = nil, ctx.Err()
	}
	inputs := make(map[string]bool, len(items))
	for _, item := range items {
		inputs[item.Filename] = true
	}
	for _, item := range results {
		if inputs[item.Filename] {
			if item.Title != "" || item.Plot != "" {
				batch.valid++
			}
			delete(inputs, item.Filename)
		}
	}
	batch.undelivered = len(inputs)
	batch.finish(err)
	return results, err
}

func (c *Client) translateBulkPrompt(ctx context.Context, prompt string) ([]BulkTranslateItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Quota locked: skip Gemini cascade entirely and go straight to Grok.
	if c.quotaLocked.Load() {
		utils.LoggerWithTrace(ctx).Warn("gemini_quota_lock_skip_to_grok", "reason_code", "quota_lock")
		logAIFallback(ctx, "gemini", c.reserveProvider(), "quota_lock")
		return c.grokTranslateFallback(ctx, prompt)
	}

	var lastErr error
	for _, modelName := range c.modelsForContext(ctx) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, unavailable := c.unavailableModels.Load(modelName); unavailable {
			continue
		}
		logModelFallback(ctx, "gemini", modelName, lastErr)
		result, err := c.translateWithModel(ctx, prompt, modelName)
		if err == nil {
			return result, nil
		}
		lastErr = err
		if isQuotaExhaustedError(err) && c.quotaLocked.CompareAndSwap(false, true) {
			utils.LoggerWithTrace(ctx).Warn("gemini_quota_lock_enabled", "reason_code", "quota_exhausted")
		}
		if isModelUnavailableError(err) {
			c.unavailableModels.Store(modelName, true)
		}
		utils.LoggerWithTrace(ctx).Warn("bulk_translate_failed", "model", modelName, "reason_code", aiFailureReason(err, 0))
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// Grok fallback after all Gemini models failed.
	logAIFallback(ctx, "gemini", c.reserveProvider(), aiFailureReason(lastErr, 0))
	result, grokErr := c.grokTranslateFallback(ctx, prompt)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if grokErr == nil {
		return result, nil
	}
	utils.LoggerWithTrace(ctx).Warn("grok_translate_fallback_failed", slog.Any("error", grokErr))
	return nil, fmt.Errorf("all AI models unavailable for translation (incl. Grok): gemini=%w; grok=%w", lastErr, grokErr)
}

func (c *Client) translateWithModel(ctx context.Context, prompt, model string) (result []BulkTranslateItem, requestErr error) {
	ctx, cancel := c.withModelBudget(ctx)
	defer cancel()
	defer finishModelAttempt(ctx, &result, &requestErr)
	if err := c.waitForRateLimit(ctx); err != nil {
		return nil, err
	}
	client, err := c.getGenaiClient(ctx)
	if err != nil {
		return nil, err
	}
	config := &genai.GenerateContentConfig{
		Temperature:      genai.Ptr[float32](0.1),
		ResponseMIMEType: "application/json",
		ResponseSchema:   buildBulkTranslateSchema(),
		ThinkingConfig:   geminiThinking(model),
	}
	c.geminiGenerateCalls.Add(1)
	observation := startAIRequest(ctx, "gemini", model)
	observation.thinking = thinkingSetting(config.ThinkingConfig)
	defer func() {
		finishModelAttempt(ctx, &result, &requestErr)
		observation.finish(requestErr)
	}()
	resp, err := client.Models.GenerateContent(ctx, model, genai.Text(prompt), config)
	observation.geminiResponse(resp, err)
	if err != nil {
		return nil, err
	}
	if resp == nil || len(resp.Candidates) == 0 {
		return nil, fmt.Errorf("model %s: empty candidates", model)
	}
	if err := json.Unmarshal([]byte(cleanJSON(resp.Text())), &result); err != nil {
		return nil, fmt.Errorf("parse error on %s: %w", model, err)
	}
	count := len(result)
	observation.results = &count
	return result, nil
}

// grokRecognizeFallback calls Grok as a fallback for bulk file recognition.
func (c *Client) reserveProvider() string {
	if c.cfg.GroqAPIKey != "" {
		return "groq"
	}
	if c.cfg.GrokAPIKey != "" {
		return "grok"
	}
	return "none"
}

func (c *Client) grokRecognizeFallback(ctx context.Context, prompt string) ([]RecognizedTitle, error) {
	if c.cfg.GroqAPIKey != "" {
		return c.groqRecognizeFallback(ctx, prompt)
	}
	if c.cfg.GrokAPIKey == "" {
		return nil, fmt.Errorf("grok: not configured")
	}
	utils.LoggerWithTrace(ctx).Info("grok_recognize_fallback")
	var lastErr error
	for _, model := range c.grokModelsForContext(ctx) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logModelFallback(ctx, "grok", model, lastErr)
		c.grokCalls.Add(1)
		raw, err := c.callGrokModel(ctx, prompt, model)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var result []RecognizedTitle
		if err == nil {
			result, err = parseRecognizeResponse(raw)
		}
		if err != nil {
			lastErr = err
			continue
		}
		for index := range result {
			result[index].Provider = "grok"
			result[index].Model = model
		}
		noteChatResults(ctx, len(result))
		utils.LoggerWithTrace(ctx).Info("grok_recognize_success", slog.String("model", model), slog.Int("results_count", len(result)))
		return result, nil
	}
	return nil, fmt.Errorf("grok recognize: %w", lastErr)
}

func (c *Client) grokTranslateFallback(ctx context.Context, prompt string) ([]BulkTranslateItem, error) {
	if c.cfg.GroqAPIKey != "" {
		return c.groqTranslateFallback(ctx, prompt)
	}
	if c.cfg.GrokAPIKey == "" {
		return nil, fmt.Errorf("grok: not configured")
	}
	utils.LoggerWithTrace(ctx).Info("grok_translate_fallback")
	var lastErr error
	for _, model := range c.grokModelsForContext(ctx) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logModelFallback(ctx, "grok", model, lastErr)
		c.grokCalls.Add(1)
		raw, err := c.callGrokModel(ctx, prompt, model)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var results []BulkTranslateItem
		if err == nil {
			err = json.Unmarshal([]byte(cleanJSON(raw)), &results)
		}
		if err != nil {
			lastErr = err
			continue
		}
		noteChatResults(ctx, len(results))
		utils.LoggerWithTrace(ctx).Info("grok_translate_success", slog.String("model", model), slog.Int("results_count", len(results)))
		return results, nil
	}
	return nil, fmt.Errorf("grok translate: %w", lastErr)
}
