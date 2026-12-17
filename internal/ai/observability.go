package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"movielist-app/internal/utils"

	"google.golang.org/genai"
)

type recognitionMembersKey struct{}
type aiBatchKey struct{}
type localizationRequestKey struct{}

type LocalizationRequest struct {
	BatchID  string
	Provider string
	Model    string
}

// ObserveLocalizationRequest correlates the caller's field decisions with the
// provider attempt, including an empty, failed, or undelivered response.
func ObserveLocalizationRequest(ctx context.Context, observation *LocalizationRequest) context.Context {
	return context.WithValue(ctx, localizationRequestKey{}, observation)
}

// WithRecognitionMembers maps existing prompt request IDs to catalog keys.
// It only affects diagnostic events, including subset fallback.
type RecognitionLogMember struct {
	Filename      string
	RecognitionID string
}

func WithRecognitionMembers(ctx context.Context, members map[string]RecognitionLogMember) context.Context {
	return context.WithValue(ctx, recognitionMembersKey{}, members)
}

type aiBatch struct {
	id          string
	parent      context.Context
	ctx         context.Context
	started     time.Time
	inputs      int
	recognition bool
	attempts    int
	received    int
	valid       int
	invalid     int
	missing     int
	recovered   int
	undelivered int
}

func startAIBatch(ctx context.Context, operation string, size int) *aiBatch {
	batch := &aiBatch{id: utils.NewLogID(), parent: ctx, started: time.Now(), inputs: size}
	ctx = utils.LogScope(ctx, nil, "batch_id", batch.id, "ai_operation", operation)
	batch.ctx = context.WithValue(ctx, aiBatchKey{}, batch)
	utils.CountRequest(ctx, "ai.batch."+operation)
	utils.LoggerWithTrace(ctx).Info("ai_batch_started", "input_count", size)
	return batch
}

func startRecognitionBatch(ctx context.Context, operation string, inputs []FileRecognitionContext) *aiBatch {
	batch := startAIBatch(ctx, operation, len(inputs))
	batch.recognition = true
	members, _ := ctx.Value(recognitionMembersKey{}).(map[string]RecognitionLogMember)
	logger := utils.LoggerWithTrace(batch.ctx)
	for _, input := range inputs {
		member := members[input.RequestID]
		if member.Filename == "" {
			member.Filename = input.OriginalFile
		}
		logger.Info("ai_batch_member", "member_file_key", utils.FileKey(member.Filename), "request_id", input.RequestID,
			"member_recognition_id", member.RecognitionID)
	}
	return batch
}

func startLocalizationBatch(ctx context.Context, operation string, items []BulkTranslateItem) *aiBatch {
	batch := startAIBatch(ctx, operation, len(items))
	if observation, ok := ctx.Value(localizationRequestKey{}).(*LocalizationRequest); ok {
		observation.BatchID = batch.id
	}
	logger := utils.LoggerWithTrace(batch.ctx)
	for _, item := range items {
		logger.Info("ai_batch_member", "member_file_key", utils.FileKey(item.Filename))
	}
	return batch
}

func (b *aiBatch) finish(err error) {
	outcome := "success"
	switch {
	case errors.Is(b.ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled):
		outcome = "cancelled"
	case errors.Is(b.ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		outcome = "timeout"
	case err != nil:
		outcome = "error"
	case b.attempts == 0:
		outcome = "no_request"
	case b.undelivered > 0:
		outcome = "partial"
	}
	reason := BudgetReason(b.ctx)
	if reason == "" && errors.Is(err, context.DeadlineExceeded) {
		reason = "provider_timeout"
	}
	fields := []any{"outcome", outcome, "input_count", b.inputs,
		"received_count", b.received, "valid_count", b.valid, "api_calls", b.attempts,
		"duration_ms", time.Since(b.started).Milliseconds(), "reason_code", reason, "undelivered_count", b.undelivered}
	if b.recognition {
		fields = append(fields, "invalid_terminal_count", b.invalid, "missing_terminal_count", b.missing,
			"undelivered_terminal_count", b.undelivered-b.invalid-b.missing, "recovered_count", b.recovered)
	}
	utils.LoggerWithTrace(b.ctx).Info("ai_batch_completed", fields...)
}

func noteChatResults(ctx context.Context, count int) {
	if batch, ok := ctx.Value(aiBatchKey{}).(*aiBatch); ok {
		batch.received += count
	}
}

type aiRequest struct {
	ctx           context.Context
	provider      string
	model         string
	thinking      string
	started       time.Time
	status        int
	usage         map[string]int64
	choices       int
	results       *int
	responseBytes int
	parseError    string
	finishReason  string
	topLevelKeys  []string
	contentShape  string
}

func startAIRequest(ctx context.Context, provider, model string) *aiRequest {
	return &aiRequest{ctx: ctx, provider: provider, model: model, started: time.Now()}
}

func (r *aiRequest) finish(err error) {
	budget, _ := r.ctx.Value(budgetKey{}).(budgetDeadlines)
	modelTimeout := ModelTimeout
	if dynamic, ok := r.ctx.Value(attemptTimeoutKey{}).(time.Duration); ok {
		modelTimeout = dynamic
	}
	fields := []any{"model", r.model, "usage", r.usage, "choices_count", r.choices,
		"model_timeout_ms", modelTimeout.Milliseconds(), "batch_remaining_ms", remainingMillis(budget.batch),
		"stage_remaining_ms", remainingMillis(budget.stage), "thinking_or_reasoning", r.thinking}
	if batch, ok := r.ctx.Value(aiBatchKey{}).(*aiBatch); ok {
		batch.attempts++
		if observation, ok := r.ctx.Value(localizationRequestKey{}).(*LocalizationRequest); ok {
			observation.Provider, observation.Model = r.provider, r.model
		}
		if r.results != nil {
			batch.received += *r.results
		}
		inputCount := batch.inputs
		if size, ok := r.ctx.Value(recognitionInputCountKey{}).(int); ok {
			inputCount = size
		}
		fields = append(fields, "input_count", inputCount, "batch_attempt", batch.attempts)
	}
	if r.results != nil {
		fields = append(fields, "received_count", *r.results)
	}
	if err != nil {
		reason := BudgetReason(r.ctx)
		if reason == "" {
			reason = aiFailureReason(err, r.status)
		}
		fields = append(fields, "reason_code", reason)
		if r.responseBytes > 0 || r.parseError != "" {
			fields = append(fields, "response_bytes", r.responseBytes)
		}
		if r.parseError != "" {
			fields = append(fields, "parse_error", r.parseError)
		}
		if r.finishReason != "" {
			fields = append(fields, "finish_reason", r.finishReason)
		}
		if len(r.topLevelKeys) > 0 {
			fields = append(fields, "top_level_keys", r.topLevelKeys)
		}
		if r.contentShape != "" {
			fields = append(fields, "content_shape", r.contentShape)
		}
	}
	utils.LogRequest(r.ctx, r.provider, "generation", r.started, r.status, err, fields...)
}

func aiFailureReason(err error, status int) string {
	if status == 0 {
		var httpErr *providerHTTPError
		if errors.As(err, &httpErr) {
			status = httpErr.status
		}
	}
	if status == 0 {
		var apiErr genai.APIError
		if errors.As(err, &apiErr) {
			status = apiErr.Code
		}
	}
	if status == 0 {
		var apiErrPtr *genai.APIError
		if errors.As(err, &apiErrPtr) && apiErrPtr != nil {
			status = apiErrPtr.Code
		}
	}
	switch {
	case err == nil:
		return "no_eligible_model"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded) || isNetworkTimeoutError(err):
		return "provider_timeout"
	case status == 401 || status == 403:
		return "auth_failed"
	case status == 429:
		return "rate_limited"
	case isQuotaExhaustedError(err):
		return "quota_exhausted"
	case status == 503:
		return "service_unavailable"
	case status == 504:
		return "gateway_timeout"
	case isModelUnavailableError(err) || status == 404:
		return "model_unavailable"
	case status >= 400:
		return "http_error"
	default:
		return "request_or_response_error"
	}
}

func logAIFallback(ctx context.Context, from, to, reason string) {
	utils.LoggerWithTrace(ctx).Warn("ai_fallback", slog.String("from_provider", from),
		slog.String("to_provider", to), slog.String("reason_code", reason))
}

func logModelFallback(ctx context.Context, provider, model string, prior error) {
	if prior != nil {
		utils.LoggerWithTrace(ctx).Info("ai_model_fallback", "provider", provider, "model", model,
			"reason_code", aiFailureReason(prior, 0))
	}
}

func (r *aiRequest) geminiResponse(resp *genai.GenerateContentResponse, err error) {
	if resp != nil {
		r.status = 200
		r.choices = len(resp.Candidates)
		if usage := resp.UsageMetadata; usage != nil {
			r.usage = make(map[string]int64)
			// The SDK uses non-pointer counts, so it cannot distinguish a
			// reported zero from an omitted field. Preserve only known values.
			for key, value := range map[string]int32{
				"input_tokens": usage.PromptTokenCount, "output_tokens": usage.CandidatesTokenCount,
				"total_tokens": usage.TotalTokenCount, "cached_input_tokens": usage.CachedContentTokenCount,
				"thinking_tokens": usage.ThoughtsTokenCount, "tool_input_tokens": usage.ToolUsePromptTokenCount,
			} {
				if value != 0 {
					r.usage[key] = int64(value)
				}
			}
		}
	}
	var apiErr genai.APIError
	if errors.As(err, &apiErr) {
		r.status = apiErr.Code
	}
}

type chatUsage struct {
	Input        *int64 `json:"prompt_tokens"`
	Output       *int64 `json:"completion_tokens"`
	Total        *int64 `json:"total_tokens"`
	InputDetails struct {
		Cached *int64 `json:"cached_tokens"`
		Text   *int64 `json:"text_tokens"`
		Audio  *int64 `json:"audio_tokens"`
		Image  *int64 `json:"image_tokens"`
	} `json:"prompt_tokens_details"`
	OutputDetails struct {
		Reasoning *int64 `json:"reasoning_tokens"`
		Text      *int64 `json:"text_tokens"`
		Audio     *int64 `json:"audio_tokens"`
	} `json:"completion_tokens_details"`
}

func (r *aiRequest) chatResponse(response chatResponse) {
	r.choices = len(response.Choices)
	if len(response.Choices) > 0 {
		r.finishReason = strings.TrimSpace(response.Choices[0].FinishReason)
	}
	if len(response.Usage) == 0 {
		return
	}
	var usage *chatUsage
	if err := json.Unmarshal(response.Usage, &usage); err != nil || usage == nil {
		return
	}
	r.usage = make(map[string]int64)
	for key, value := range map[string]*int64{
		"input_tokens": usage.Input, "output_tokens": usage.Output, "total_tokens": usage.Total,
		"cached_input_tokens": usage.InputDetails.Cached, "reasoning_tokens": usage.OutputDetails.Reasoning,
		"input_text_tokens": usage.InputDetails.Text, "input_audio_tokens": usage.InputDetails.Audio,
		"input_image_tokens": usage.InputDetails.Image, "output_text_tokens": usage.OutputDetails.Text,
		"output_audio_tokens": usage.OutputDetails.Audio,
	} {
		if value != nil {
			r.usage[key] = *value
		}
	}
}

var (
	diagnosticSecretTokenRE = regexp.MustCompile(`(?i)(bearer\s+\S+|api_key=\S+|authorization:\s*\S+|gsk_[A-Za-z0-9_-]+|AIza[0-9A-Za-z_-]{10,}|sk-[A-Za-z0-9_-]{10,})`)
	diagnosticURLRE         = regexp.MustCompile(`https?://\S+`)
)

// recordInvalidHTTP200 captures structural metadata for an HTTP 200 provider
// response that failed deserialization or contained no usable assistant text,
// and emits a bounded secret-free DEBUG snippet for post-mortem diagnosis.
func (r *aiRequest) recordInvalidHTTP200(body []byte, parseErr error, fallbackReason string, secrets ...string) {
	r.responseBytes = len(body)
	if parseErr != nil {
		r.parseError = parseErrorDetail(parseErr)
	} else {
		r.parseError = fallbackReason
	}
	r.topLevelKeys = jsonTopLevelKeys(body)
	r.contentShape = choiceContentShape(body)

	logger := utils.LoggerWithTrace(r.ctx)
	if !logger.Enabled(r.ctx, slog.LevelDebug) {
		return
	}
	attrs := []any{
		"provider", r.provider,
		"model", r.model,
		"http_status", r.status,
		"response_bytes", r.responseBytes,
		"choices_count", r.choices,
		"parse_error", r.parseError,
		"snippet", redactDiagnosticSnippet(body, secrets),
	}
	if r.finishReason != "" {
		attrs = append(attrs, "finish_reason", r.finishReason)
	}
	if len(r.topLevelKeys) > 0 {
		attrs = append(attrs, "top_level_keys", r.topLevelKeys)
	}
	if r.contentShape != "" {
		attrs = append(attrs, "content_shape", r.contentShape)
	}
	logger.Debug("ai_provider_response_diagnostic", attrs...)
}

func parseErrorDetail(err error) string {
	if err == nil {
		return ""
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		field := utils.DiagnosticText(typeErr.Field)
		val := utils.DiagnosticText(typeErr.Value)
		typ := "unknown"
		if typeErr.Type != nil {
			typ = typeErr.Type.String()
		}
		if field != "" {
			return "json_type_error:" + field + ":" + val + "->" + typ
		}
		return "json_type_error:" + val + "->" + typ
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return "json_syntax_error@" + strconv.FormatInt(syntaxErr.Offset, 10)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "json_eof"
	}
	return "json_decode_error"
}

func jsonTopLevelKeys(raw []byte) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || len(obj) == 0 {
		return nil
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, utils.DiagnosticText(k))
	}
	slices.Sort(keys)
	if len(keys) > 12 {
		keys = keys[:12]
	}
	return keys
}

func choiceContentShape(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var envelope struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil || len(envelope.Choices) == 0 {
		return ""
	}
	content := bytes.TrimSpace(envelope.Choices[0].Message.Content)
	if len(content) == 0 {
		return "absent"
	}
	switch content[0] {
	case 'n':
		return "null"
	case '"':
		return "string"
	case '[':
		return "array"
	case '{':
		return "object"
	case 't', 'f':
		return "boolean"
	default:
		return "number"
	}
}

func redactDiagnosticSnippet(raw []byte, secrets []string) string {
	if len(raw) == 0 {
		return ""
	}
	// Limit input scanning before sanitization to bound CPU/memory on large payloads.
	const scanLimit = 2048
	if len(raw) > scanLimit {
		raw = raw[:scanLimit]
	}
	var b strings.Builder
	b.Grow(min(len(raw), 256))
	prevSpace := false
	for _, r := range string(raw) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	s := strings.TrimSpace(b.String())
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	s = diagnosticSecretTokenRE.ReplaceAllString(s, "[redacted]")
	s = diagnosticURLRE.ReplaceAllString(s, "[redacted]")
	const maxRunes = 200
	if runes := []rune(s); len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return s
}

func (c *Client) configuredSecrets() []string {
	if c == nil || c.cfg == nil {
		return nil
	}
	var out []string
	for _, key := range []string{c.cfg.GeminiAPIKey, c.cfg.GroqAPIKey, c.cfg.MistralAPIKey} {
		if key != "" {
			out = append(out, key)
		}
	}
	return out
}
