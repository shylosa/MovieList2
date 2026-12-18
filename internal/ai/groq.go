package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"movielist-app/internal/utils"
	"movielist-app/internal/version"
)

const GroqModelsURL = "https://api.groq.com/openai/v1/models"
const groqChatURL = "https://api.groq.com/openai/v1/chat/completions"

type groqResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema *groqJSONSchema `json:"json_schema,omitempty"`
}

type groqJSONSchema struct {
	Name   string         `json:"name"`
	Strict bool           `json:"strict"`
	Schema map[string]any `json:"schema"`
}

type groqChatRequest struct {
	Model               string              `json:"model"`
	Messages            []chatMessage       `json:"messages"`
	Temperature         float32             `json:"temperature"`
	ReasoningEffort     string              `json:"reasoning_effort,omitempty"`
	MaxCompletionTokens int                 `json:"max_completion_tokens"`
	ResponseFormat      *groqResponseFormat `json:"response_format,omitempty"`
}

// supportsGroqJSONSchema reports whether a Groq model family supports
// Structured Outputs via response_format.type = "json_schema" (strict mode).
func supportsGroqJSONSchema(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	for _, prefix := range []string{
		"openai/gpt-oss-",
		"meta-llama/llama-4-",
		"moonshotai/kimi-k2",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// groqJSONSchemaAllowed reports whether json_schema should be attempted for
// the given Groq model in the current session, skipping models that already
// returned HTTP 400 for json_schema.
func (c *Client) groqJSONSchemaAllowed(model string) bool {
	if !supportsGroqJSONSchema(model) {
		return false
	}
	_, rejected := c.groqJSONSchemaUnsupported.Load(strings.ToLower(strings.TrimSpace(model)))
	return !rejected
}

func (c *Client) markGroqJSONSchemaUnsupported(model string) {
	c.groqJSONSchemaUnsupported.Store(strings.ToLower(strings.TrimSpace(model)), true)
}

// groqRecognitionResponseFormat returns a strict Groq JSON Schema wrapping the
// recognition result array inside a root object (Groq strict mode requires root
// type "object", additionalProperties=false, and all properties listed in required).
func groqRecognitionResponseFormat() *groqResponseFormat {
	return &groqResponseFormat{
		Type: "json_schema",
		JSONSchema: &groqJSONSchema{
			Name:   "recognition_response",
			Strict: true,
			Schema: map[string]any{
				"type":        "object",
				"description": "Wrap the recognition result array under the results key.",
				"properties": map[string]any{
					"results": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"request_id": map[string]any{"type": "string"},
								"action": map[string]any{
									"type": "string",
									"enum": []string{"select", "propose", "reject_all", "abstain"},
								},
								"candidate":    map[string]any{"type": []string{"string", "null"}},
								"search_title": map[string]any{"type": []string{"string", "null"}},
								"year":         map[string]any{"type": []string{"integer", "null"}},
							},
							"required":             []string{"request_id", "action", "candidate", "search_title", "year"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"results"},
				"additionalProperties": false,
			},
		},
	}
}

// unwrapGroqStructuredArray extracts the inner JSON array from a Groq
// structured-output wrapper {"results": [...]} while leaving plain arrays and
// unrelated objects unchanged.
func unwrapGroqStructuredArray(content string) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || trimmed[0] != '{' {
		return content
	}
	var wrapper struct {
		Results json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal([]byte(trimmed), &wrapper); err == nil && len(wrapper.Results) > 0 {
		inner := bytes.TrimSpace(wrapper.Results)
		if len(inner) > 0 && inner[0] == '[' {
			return string(inner)
		}
	}
	return content
}

// The models endpoint also returns audio, moderation and tool-using systems.
// Allow chat model families; never send a recognition prompt to those other APIs.
func IsGroqTextModel(name string) bool {
	lower := strings.ToLower(name)
	for _, excluded := range []string{"whisper", "guard", "safeguard", "orpheus", "compound", "preview", "tts"} {
		if strings.Contains(lower, excluded) {
			return false
		}
	}
	for _, prefix := range []string{"openai/gpt-oss-", "llama-", "meta-llama/llama-", "qwen/", "qwen-", "gemma", "mistral", "moonshotai/", "minimaxai/"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func (c *Client) callGroq(ctx context.Context, prompt, model string) (string, error) {
	return c.callGroqWithFormat(ctx, prompt, model, nil)
}

func (c *Client) callGroqWithFormat(ctx context.Context, prompt, model string, responseFormat *groqResponseFormat) (resultText string, requestErr error) {
	ctx, cancel := c.withModelBudget(ctx)
	defer cancel()
	defer finishModelAttempt(ctx, &resultText, &requestErr)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.cfg == nil || c.cfg.GroqAPIKey == "" {
		return "", fmt.Errorf("groq: API key not configured")
	}
	if c.groqHTTPClient == nil {
		return "", fmt.Errorf("groq: client unavailable")
	}
	// Bound generated text for catalog batches instead of using the model's
	// full default output allowance.
	payload := groqChatRequest{
		Model:               model,
		Messages:            []chatMessage{{Role: "user", Content: prompt}},
		Temperature:         0.1,
		MaxCompletionTokens: 4096,
	}
	// Groq's GPT-OSS models reject reasoning_effort=none. Use their lowest
	// supported effort; reasoning is separate from message.content.
	if strings.HasPrefix(model, "openai/gpt-oss-") {
		payload.ReasoningEffort = "low"
	}
	if strings.HasPrefix(model, "qwen/qwen3") {
		payload.ReasoningEffort = "none"
	}
	if responseFormat != nil && c.groqJSONSchemaAllowed(model) {
		payload.ResponseFormat = responseFormat
	}

	raw, err := c.executeGroqChat(ctx, payload)
	if err != nil && payload.ResponseFormat != nil && ctx.Err() == nil {
		var httpErr *providerHTTPError
		if errors.As(err, &httpErr) && httpErr.status == http.StatusBadRequest {
			c.markGroqJSONSchemaUnsupported(model)
			retryID := utils.NewLogID()
			if attempt, ok := ctx.Value(recognitionAttemptKey{}).(*recognitionAttempt); ok && attempt != nil {
				attempt.id = retryID
			}
			utils.LoggerWithTrace(ctx).Warn("groq_structured_output_fallback",
				"model", model, "http_status", httpErr.status, "reason_code", "json_schema_rejected",
				"retry_api_request_id", retryID)
			payload.ResponseFormat = nil
			retryCtx := utils.WithAPIRequestID(ctx, retryID)
			raw, err = c.executeGroqChat(retryCtx, payload)
		}
	}
	if err != nil {
		return "", err
	}
	if payload.ResponseFormat != nil {
		raw = unwrapGroqStructuredArray(raw)
	}
	return raw, nil
}

func (c *Client) executeGroqChat(ctx context.Context, payload groqChatRequest) (resultText string, requestErr error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Reserve traffic retains the conservative 30 RPM, burst=1 limiter.
	if c.groqLimiter != nil {
		if err := c.groqLimiter.Wait(ctx); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, groqChatURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.GroqAPIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "MovieList/"+version.Current)

	c.groqCalls.Add(1)
	observation := startAIRequest(ctx, "groq", payload.Model)
	observation.thinking = payload.ReasoningEffort
	defer func() {
		finishModelAttempt(ctx, &resultText, &requestErr)
		observation.finish(requestErr)
	}()

	resp, err := c.groqHTTPClient.Do(req)
	if resp != nil {
		observation.status = resp.StatusCode
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if isNetworkTimeoutError(err) {
			return "", &providerTimeoutError{provider: "groq", err: err}
		}
		return "", fmt.Errorf("groq: network request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return "", &providerHTTPError{
			provider:   "groq",
			status:     resp.StatusCode,
			retryAfter: resp.Header.Get("Retry-After"),
			message:    fmt.Sprintf("groq: HTTP %d", resp.StatusCode),
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if isNetworkTimeoutError(err) {
			return "", &providerTimeoutError{provider: "groq", err: err}
		}
		observation.recordInvalidHTTP200(body, nil, "body_read_error", c.configuredSecrets()...)
		return "", fmt.Errorf("groq: invalid response")
	}
	var result chatResponse
	if err := json.Unmarshal(body, &result); err != nil {
		observation.recordInvalidHTTP200(body, err, "json_decode_error", c.configuredSecrets()...)
		return "", fmt.Errorf("groq: invalid response")
	}
	observation.chatResponse(result)
	if len(result.Choices) == 0 {
		observation.recordInvalidHTTP200(body, nil, "empty_choices", c.configuredSecrets()...)
		return "", fmt.Errorf("groq: empty response")
	}
	content := string(result.Choices[0].Message.Content)
	if strings.TrimSpace(content) == "" {
		observation.recordInvalidHTTP200(body, nil, "empty_content", c.configuredSecrets()...)
		return "", fmt.Errorf("groq: empty response")
	}
	return content, nil
}

func (c *Client) groqTranslateFallback(ctx context.Context, prompt string) ([]BulkTranslateItem, error) {
	if _, ok := ctx.Value(attemptBudgetKey{}).(attemptBudgetSpec); !ok {
		ctx = withAttemptBudgetSpec(ctx, "localization", 1)
	}
	models := c.groqModelsForOperation(ctx, "localization")
	candidates := make([]cascadeCandidate, len(models))
	for i, m := range models {
		candidates[i] = cascadeCandidate{provider: "groq", model: m}
	}
	return c.runReserveTranslateCascade(ctx, "groq", candidates, prompt)
}
