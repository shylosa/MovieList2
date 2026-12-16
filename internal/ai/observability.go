package ai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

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
	ctx      context.Context
	provider string
	model    string
	thinking string
	started  time.Time
	status   int
	usage    map[string]int64
	choices  int
	results  *int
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

func (r *aiRequest) chatResponse(response grokResponse) {
	r.choices = len(response.Choices)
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
