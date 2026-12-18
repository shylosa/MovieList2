package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/utils"

	"golang.org/x/time/rate"
	"google.golang.org/genai"
)

func isQuotaExhaustedError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr genai.APIError
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusTooManyRequests {
		return true
	}
	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "resource_exhausted") ||
		strings.Contains(errStr, "quota exceeded") ||
		strings.Contains(errStr, "generate_content_free_tier")
}

type Client struct {
	cfg                   *config.Config
	modelTimeout          time.Duration
	now                   func() time.Time
	limiter               *rate.Limiter
	groqLimiter           *rate.Limiter
	mistralLimiter        *rate.Limiter
	quotaLocked           atomic.Bool
	breaker               circuitBreaker
	recognitionBatchCalls atomic.Int64
	geminiGenerateCalls   atomic.Int64
	groqCalls             atomic.Int64
	mistralCalls          atomic.Int64
	// Dynamic model cascades guarded by modelsMu.
	activeMistralModels       []string
	activeModels              []string
	modelsMu                  sync.RWMutex
	unavailableModels         sync.Map
	groqJSONSchemaUnsupported sync.Map
	genaiClient               *genai.Client
	genaiAPIKey               string
	initMu                    sync.Mutex
	httpClient                *http.Client // Injectable transport for offline tests.
	groqHTTPClient            *http.Client
	mistralHTTPClient         *http.Client
}

type CallMetrics struct {
	RecognitionBatch int64
	GeminiGenerate   int64
	Groq             int64
	Mistral          int64
}

func (c *Client) ResetCallMetrics() {
	c.recognitionBatchCalls.Store(0)
	c.geminiGenerateCalls.Store(0)
	c.groqCalls.Store(0)
	c.mistralCalls.Store(0)
}

func (c *Client) CallMetrics() CallMetrics {
	return CallMetrics{
		RecognitionBatch: c.recognitionBatchCalls.Load(),
		GeminiGenerate:   c.geminiGenerateCalls.Load(),
		Groq:             c.groqCalls.Load(),
		Mistral:          c.mistralCalls.Load(),
	}
}

func NewClient(cfg *config.Config) *Client {
	return &Client{
		cfg: cfg,
		now: time.Now,
		// Gemini: rate.Every(4 * time.Second) = 15 RPM, burst=1.
		limiter: rate.NewLimiter(rate.Every(4*time.Second), 1),
		// Reserve providers: rate.Every(2 * time.Second) = 30 RPM, burst=1.
		groqLimiter:       rate.NewLimiter(rate.Every(2*time.Second), 1),
		mistralLimiter:    rate.NewLimiter(rate.Every(2*time.Second), 1),
		groqHTTPClient:    &http.Client{},
		mistralHTTPClient: &http.Client{},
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
	c.breaker.clearDisabledModels("gemini")
}

// RefreshModelAvailability permits retrying models disabled after an earlier 404.
// It leaves every operation's captured model order unchanged.
func (c *Client) RefreshModelAvailability() {
	c.unavailableModels.Range(func(key, _ any) bool {
		c.unavailableModels.Delete(key)
		return true
	})
	c.breaker.clearDisabledModels("")
}

// getModels повертає актуальний список моделей для каскаду
func (c *Client) getModels() []string {
	c.modelsMu.RLock()
	defer c.modelsMu.RUnlock()

	var candidates []string
	// Пріоритет 1: Динамічний список від API
	if len(c.activeModels) > 0 {
		candidates = append([]string(nil), c.activeModels...)
	} else if c.cfg != nil && len(c.cfg.GeminiModels) > 0 {
		// Priority 2: Configured models from settings.json.
		candidates = append([]string(nil), c.cfg.GeminiModels...)
	} else {
		// Priority 3: Clean cold-start defaults.
		candidates = config.DefaultGeminiModels()
	}

	return filterGeminiModels(candidates)
}

func filterGeminiModels(candidates []string) []string {
	var filtered []string
	for _, m := range candidates {
		if IsGeminiTextModelCandidate(m) {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

// IsGeminiTextModelCandidate applies the name exclusions shared by discovery
// and configured models. Discovery also requires an advertised generateContent action.
func IsGeminiTextModelCandidate(name string) bool {
	name = strings.TrimPrefix(strings.ToLower(name), "models/")
	if !strings.HasPrefix(name, "gemini-") {
		return false
	}
	for _, excluded := range []string{"preview", "embedding", "audio", "tts", "transcribe", "image", "robotics", "computer-use"} {
		if strings.Contains(name, excluded) {
			return false
		}
	}
	return !strings.Contains(name+"-", "-live-") && !strings.Contains(name+"-", "-video-")
}

func (c *Client) waitForRateLimit(ctx context.Context) error {
	return c.limiter.Wait(ctx)
}

// getGenaiClient ліниво ініціалізує singleton genai.Client.
func (c *Client) getGenaiClient(ctx context.Context) (*genai.Client, error) {
	c.initMu.Lock()
	defer c.initMu.Unlock()

	if c.cfg.GeminiAPIKey == "" {
		return nil, fmt.Errorf("gemini: API key not configured")
	}
	if c.genaiClient != nil && c.genaiAPIKey == c.cfg.GeminiAPIKey {
		return c.genaiClient, nil
	}

	httpClient := &http.Client{Transport: metaRoundTripper{base: http.DefaultTransport}}
	// 🔴 ХІРУРГІЧНЕ ВТРУЧАННЯ: Якщо є тестовий клієнт — використовуємо його
	if c.httpClient != nil {
		copied := *c.httpClient
		copied.Transport = metaRoundTripper{base: c.httpClient.Transport}
		httpClient = &copied
	}
	clientConfig := &genai.ClientConfig{
		APIKey:     c.cfg.GeminiAPIKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: httpClient,
	}

	client, err := genai.NewClient(ctx, clientConfig)
	if err != nil {
		return nil, fmt.Errorf("помилка ініціалізації genai: %w", err)
	}

	c.genaiClient = client
	c.genaiAPIKey = c.cfg.GeminiAPIKey
	return c.genaiClient, nil
}

// Close closes idle connections on the client's HTTP transports.
func (c *Client) Close() {
	if c == nil {
		return
	}
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
	if c.groqHTTPClient != nil {
		c.groqHTTPClient.CloseIdleConnections()
	}
	if c.mistralHTTPClient != nil {
		c.mistralHTTPClient.CloseIdleConnections()
	}
}

// ResetQuotaLock clears the Gemini quota lock flag so that recovered quotas
// are retried in the next scan session rather than skipped permanently.
func (c *Client) ResetQuotaLock() {
	if c.quotaLocked.CompareAndSwap(true, false) {
		slog.Info("gemini_quota_lock_reset")
	}
}

// RecognizeBulk повертає по одній позиції на вхідний контекст у тому самому
// порядку. nil у позиції означає відсутню або неоднозначну відповідь.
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
		var malformed *recognitionPayloadError
		if errors.As(requestErr, &malformed) {
			observation.finish(nil)
		} else {
			observation.finish(requestErr)
		}
	}()
	resp, err := client.Models.GenerateContent(ctx, modelName, genai.Text(prompt), config)
	observation.geminiResponse(resp, err)
	if err != nil {
		return nil, fmt.Errorf("помилка API Gemini: %w", err)
	}

	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0] == nil ||
		resp.Candidates[0].Content == nil || len(resp.Candidates[0].Content.Parts) == 0 {
		return nil, fmt.Errorf("модель повернула порожню відповідь")
	}

	raw := resp.Text()
	results, err := decodeRecognition(ctx, raw)
	if err == nil {
		count := len(results)
		observation.results = &count
	}
	return results, err
}

// cleanJSON attempts to extract the JSON payload from model responses that may
// include thinking tags, markdown fences, preamble, or trailing text. It uses
// string searches (not regex) and json.Valid checks. Returns the original string
// if no obvious JSON boundaries are found.
func cleanJSON(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || json.Valid([]byte(s)) {
		return s
	}

	if idx := strings.LastIndex(strings.ToLower(s), "</think>"); idx >= 0 {
		s = strings.TrimSpace(s[idx+len("</think>"):])
		if s == "" || json.Valid([]byte(s)) {
			return s
		}
	}

	if fenced, ok := extractFencedJSON(s); ok {
		if json.Valid([]byte(fenced)) {
			return fenced
		}
		s = fenced
	}

	if extracted, ok := extractJSONBoundaries(s); ok {
		return extracted
	}

	// Fallback: return original to allow the caller to surface a parse error
	return s
}

func extractFencedJSON(s string) (string, bool) {
	var bestValid, bestCandidate string
	offset := 0
	for {
		openRel := strings.Index(s[offset:], "```")
		if openRel < 0 {
			break
		}
		bodyStart := offset + openRel + 3
		if nl := strings.IndexByte(s[bodyStart:], '\n'); nl >= 0 {
			bodyStart += nl + 1
		}
		closeRel := strings.Index(s[bodyStart:], "```")
		if closeRel < 0 {
			break
		}
		candidate := strings.TrimSpace(s[bodyStart : bodyStart+closeRel])
		if candidate != "" {
			if json.Valid([]byte(candidate)) {
				bestValid = candidate
			} else if candidate[0] == '[' || candidate[0] == '{' {
				bestCandidate = candidate
			}
		}
		offset = bodyStart + closeRel + 3
	}
	if bestValid != "" {
		return bestValid, true
	}
	if bestCandidate != "" {
		return bestCandidate, true
	}
	return "", false
}

func extractJSONBoundaries(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	var start int
	var closeChar byte
	switch s[0] {
	case '[':
		start, closeChar = 0, ']'
	case '{':
		start, closeChar = 0, '}'
	default:
		idxArr := strings.IndexByte(s, '[')
		idxObj := strings.IndexByte(s, '{')
		switch {
		case idxArr >= 0 && (idxObj == -1 || idxArr < idxObj):
			start, closeChar = idxArr, ']'
		case idxObj >= 0:
			start, closeChar = idxObj, '}'
		default:
			return "", false
		}
	}

	fallback := ""
	for end := strings.LastIndexByte(s, closeChar); end > start; end = strings.LastIndexByte(s[:end], closeChar) {
		candidate := strings.TrimSpace(s[start : end+1])
		if fallback == "" {
			fallback = candidate
		}
		if json.Valid([]byte(candidate)) {
			return candidate, true
		}
	}
	if fallback != "" {
		return fallback, true
	}
	return "", false
}

// buildGenAISchema — типізована схема для structured output у genai SDK.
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

type BulkTranslateItem struct {
	Filename      string `json:"filename"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title,omitempty"` // 🟢 НОВЕ: для контексту при перекладі
	Plot          string `json:"plot"`
}

const localizationRules = `Localize metadata for already identified movies and TV series into natural Ukrainian. Do not identify another work.
For "title", use a known official Ukrainian release title when available. Otherwise translate the original title into natural Ukrainian, using "original_title" as context when provided. Transliterate proper names using Ukrainian conventions. Preserve a brand, acronym, or stylized name only if translation or transliteration is inappropriate. Translate meaningful words and subtitles around it. Keep the meaning, tone and structure. Do not invent an unrelated title or claim an unofficial translation is official.
Translate the supplied "plot" faithfully. Do not summarize, rewrite or invent facts, characters or events.
Leave empty "title" and "plot" fields empty. Return one object per input, with the exact "filename" and the fields "title" and "plot". Return only the raw JSON array without explanations.
Input:
`

// TranslateBulk виконує пакетний переклад назв та описів за один HTTP-запит.
func (c *Client) TranslateBulk(ctx context.Context, items []BulkTranslateItem) ([]BulkTranslateItem, error) {
	return c.translateLocalization(ctx, "localization", items)
}

// TranslateMetadata localizes supplied fields only; it cannot identify entities.
func (c *Client) TranslateMetadata(ctx context.Context, items []BulkTranslateItem) ([]BulkTranslateItem, error) {
	return c.translateLocalization(ctx, "metadata_repair", items)
}

func (c *Client) translateLocalization(ctx context.Context, operation string, items []BulkTranslateItem) ([]BulkTranslateItem, error) {
	if len(items) == 0 {
		return nil, nil
	}
	inputJSON, _ := json.Marshal(items)
	return c.translateObserved(ctx, operation, items, localizationRules+string(inputJSON))
}
func (c *Client) translateObserved(ctx context.Context, operation string, items []BulkTranslateItem, prompt string) ([]BulkTranslateItem, error) {
	ctx, cancel := WithBatchBudget(ctx)
	defer cancel()
	batch := startLocalizationBatch(ctx, operation, items)
	attemptCtx := withAttemptBudgetSpec(batch.ctx, operation, len(items))
	results, err := c.translateBulkPrompt(attemptCtx, operation, prompt)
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

func (c *Client) translationCandidates(ctx context.Context, operation string) []cascadeCandidate {
	var candidates []cascadeCandidate
	if c.cfg != nil && c.cfg.GeminiAPIKey != "" && !c.quotaLocked.Load() {
		for _, model := range c.modelsForOperation(ctx, operation) {
			if _, unavailable := c.unavailableModels.Load(model); unavailable {
				continue
			}
			candidates = append(candidates, cascadeCandidate{provider: "gemini", model: model})
		}
	}
	if c.cfg != nil && c.cfg.GroqAPIKey != "" {
		for _, model := range c.groqModelsForOperation(ctx, operation) {
			candidates = append(candidates, cascadeCandidate{provider: "groq", model: model})
		}
	}
	if c.cfg != nil && c.cfg.MistralAPIKey != "" {
		for _, model := range c.mistralModelsForOperation(ctx, operation) {
			candidates = append(candidates, cascadeCandidate{provider: "mistral", model: model})
		}
	}
	return candidates
}

func (c *Client) translateCandidate(ctx context.Context, cand cascadeCandidate, prompt string) ([]BulkTranslateItem, *responseMeta, error) {
	switch cand.provider {
	case "gemini":
		attemptCtx, meta := withResponseMeta(ctx)
		res, err := c.translateWithModel(attemptCtx, prompt, cand.model)
		return res, meta, err
	case "groq":
		raw, err := c.callGroq(ctx, prompt, cand.model)
		var result []BulkTranslateItem
		if err == nil {
			err = json.Unmarshal([]byte(cleanJSON(raw)), &result)
		}
		if err == nil && len(result) == 0 {
			err = fmt.Errorf("groq: empty translation results")
		}
		if err == nil {
			noteChatResults(ctx, len(result))
			utils.LoggerWithTrace(ctx).Info("groq_translate_success", slog.String("model", cand.model), slog.Int("results_count", len(result)))
		}
		return result, nil, err
	case "mistral":
		raw, err := c.callMistral(ctx, prompt, cand.model)
		var result []BulkTranslateItem
		if err == nil {
			err = json.Unmarshal([]byte(cleanJSON(raw)), &result)
		}
		if err == nil && len(result) == 0 {
			err = fmt.Errorf("mistral: empty translation results")
		}
		if err == nil {
			noteChatResults(ctx, len(result))
			utils.LoggerWithTrace(ctx).Info("mistral_translate_success", slog.String("model", cand.model), slog.Int("results_count", len(result)))
		}
		return result, nil, err
	default:
		return nil, nil, fmt.Errorf("unknown translation provider: %s", cand.provider)
	}
}

func (c *Client) translateBulkPrompt(ctx context.Context, operation, prompt string) ([]BulkTranslateItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var prevProvider string
	if c.quotaLocked.Load() {
		target := c.firstReserveProvider()
		utils.LoggerWithTrace(ctx).Warn("gemini_quota_lock_skip", "reason_code", "quota_lock")
		logAIFallback(ctx, "gemini", target, "quota_lock")
		if target != "none" {
			prevProvider = target
		}
	}

	candidates := c.translationCandidates(ctx, operation)
	if prevProvider == "" && len(candidates) > 0 {
		prevProvider = candidates[0].provider
	}
	var geminiErr, groqErr, mistralErr, lastErr error
	attempted := 0

	for _, cand := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		now := c.currentTime()
		decision := c.breaker.check(cand.provider, cand.model, c.providerAPIKey(cand.provider), now)
		if !decision.allowed {
			logCooldownSkipped(ctx, cand.provider, cand.model, decision, now)
			continue
		}
		if prevProvider != "" && cand.provider != prevProvider {
			reason := aiFailureReason(lastErr, 0)
			if lastErr == nil {
				reason = "cooldown"
			}
			logAIFallback(ctx, prevProvider, cand.provider, reason)
			prevProvider = cand.provider
		}
		logModelFallback(ctx, cand.provider, cand.model, lastErr)
		attempted++
		result, meta, err := c.translateCandidate(ctx, cand, prompt)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			c.recordAttemptOutcome(ctx, cand.provider, cand.model, nil, meta)
			return result, nil
		}
		c.recordAttemptOutcome(ctx, cand.provider, cand.model, err, meta)
		lastErr = err
		switch cand.provider {
		case "gemini":
			geminiErr = err
			if isModelUnavailableError(err) {
				c.unavailableModels.Store(cand.model, true)
			}
			utils.LoggerWithTrace(ctx).Warn("bulk_translate_failed", "model", cand.model, "reason_code", aiFailureReason(err, 0))
		case "groq":
			groqErr = err
		case "mistral":
			mistralErr = err
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	if attempted == 0 {
		now := c.currentTime()
		if probe, expiry, ok := c.breaker.selectHalfOpenProbe(candidates, c.quotaLocked.Load(), now); ok {
			logCooldownProbe(ctx, probe.provider, probe.model, expiry, now)
			result, meta, err := c.translateCandidate(ctx, probe, prompt)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err == nil {
				c.recordAttemptOutcome(ctx, probe.provider, probe.model, nil, meta)
				return result, nil
			}
			c.recordAttemptOutcome(ctx, probe.provider, probe.model, err, meta)
			switch probe.provider {
			case "gemini":
				geminiErr = err
			case "groq":
				groqErr = err
			case "mistral":
				mistralErr = err
			}
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if groqErr != nil || mistralErr != nil {
		reserveErr := mistralErr
		if reserveErr == nil {
			reserveErr = groqErr
		}
		utils.LoggerWithTrace(ctx).Warn("reserve_translate_fallback_failed", slog.Any("error", reserveErr))
		return nil, fmt.Errorf("all AI models unavailable for translation: gemini=%w; groq=%w; mistral=%w", geminiErr, groqErr, mistralErr)
	}
	if geminiErr != nil {
		return nil, fmt.Errorf("all AI models unavailable for translation: gemini=%w", geminiErr)
	}
	return nil, fmt.Errorf("all AI models unavailable for translation")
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
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0] == nil ||
		resp.Candidates[0].Content == nil || len(resp.Candidates[0].Content.Parts) == 0 {
		return nil, fmt.Errorf("model %s: empty response", model)
	}
	if err := json.Unmarshal([]byte(cleanJSON(resp.Text())), &result); err != nil {
		return nil, fmt.Errorf("parse error on %s: %w", model, err)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("model %s: empty translation results", model)
	}
	count := len(result)
	observation.results = &count
	return result, nil
}

func (c *Client) firstReserveProvider() string {
	if c.cfg == nil {
		return "none"
	}
	if c.cfg.GroqAPIKey != "" {
		return "groq"
	}
	if c.cfg.MistralAPIKey != "" {
		return "mistral"
	}
	return "none"
}

func (c *Client) reserveTranslateFallback(ctx context.Context, prompt string) ([]BulkTranslateItem, error) {
	if _, ok := ctx.Value(attemptBudgetKey{}).(attemptBudgetSpec); !ok {
		ctx = withAttemptBudgetSpec(ctx, "localization", 1)
	}
	var candidates []cascadeCandidate
	if c.cfg != nil && c.cfg.GroqAPIKey != "" {
		for _, m := range c.groqModelsForOperation(ctx, "localization") {
			candidates = append(candidates, cascadeCandidate{provider: "groq", model: m})
		}
	}
	if c.cfg != nil && c.cfg.MistralAPIKey != "" {
		for _, m := range c.mistralModelsForOperation(ctx, "localization") {
			candidates = append(candidates, cascadeCandidate{provider: "mistral", model: m})
		}
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("reserve providers not configured")
	}
	return c.runReserveTranslateCascade(ctx, "reserve", candidates, prompt)
}

func (c *Client) runReserveTranslateCascade(ctx context.Context, provider string, candidates []cascadeCandidate, prompt string) ([]BulkTranslateItem, error) {
	var lastErr error
	attempted := 0
	for _, cand := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		now := c.currentTime()
		decision := c.breaker.check(cand.provider, cand.model, c.providerAPIKey(cand.provider), now)
		if !decision.allowed {
			logCooldownSkipped(ctx, cand.provider, cand.model, decision, now)
			continue
		}
		logModelFallback(ctx, cand.provider, cand.model, lastErr)
		attempted++
		results, _, err := c.translateCandidate(ctx, cand, prompt)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			c.recordAttemptOutcome(ctx, cand.provider, cand.model, nil, nil)
			return results, nil
		}
		c.recordAttemptOutcome(ctx, cand.provider, cand.model, err, nil)
		lastErr = err
	}
	if attempted == 0 && ctx.Err() == nil {
		now := c.currentTime()
		if probe, expiry, ok := c.breaker.selectHalfOpenProbe(candidates, false, now); ok {
			logCooldownProbe(ctx, probe.provider, probe.model, expiry, now)
			results, _, err := c.translateCandidate(ctx, probe, prompt)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err == nil {
				c.recordAttemptOutcome(ctx, probe.provider, probe.model, nil, nil)
				return results, nil
			}
			c.recordAttemptOutcome(ctx, probe.provider, probe.model, err, nil)
			lastErr = err
		}
	}
	return nil, fmt.Errorf("%s translate failed: %w", provider, lastErr)
}
