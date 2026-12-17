package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"movielist-app/internal/version"
)

const GroqModelsURL = "https://api.groq.com/openai/v1/models"
const groqChatURL = "https://api.groq.com/openai/v1/chat/completions"

type groqChatRequest struct {
	Model               string        `json:"model"`
	Messages            []chatMessage `json:"messages"`
	Temperature         float32       `json:"temperature"`
	ReasoningEffort     string        `json:"reasoning_effort,omitempty"`
	MaxCompletionTokens int           `json:"max_completion_tokens"`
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

func (c *Client) callGroq(ctx context.Context, prompt, model string) (resultText string, requestErr error) {
	ctx, cancel := c.withModelBudget(ctx)
	defer cancel()
	defer finishModelAttempt(ctx, &resultText, &requestErr)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.cfg.GroqAPIKey == "" {
		return "", fmt.Errorf("groq: API key not configured")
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
	client := c.groqHTTPClient
	if client == nil {
		return "", fmt.Errorf("groq: client unavailable")
	}
	c.groqCalls.Add(1)
	observation := startAIRequest(ctx, "groq", model)
	observation.thinking = payload.ReasoningEffort
	defer func() {
		finishModelAttempt(ctx, &resultText, &requestErr)
		observation.finish(requestErr)
	}()
	resp, err := client.Do(req)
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
		return "", &providerHTTPError{
			provider:   "groq",
			status:     resp.StatusCode,
			retryAfter: resp.Header.Get("Retry-After"),
			message:    fmt.Sprintf("groq: HTTP %d", resp.StatusCode),
		}
	}
	var result chatResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return "", fmt.Errorf("groq: invalid response")
	}
	observation.chatResponse(result)
	if len(result.Choices) == 0 || result.Choices[0].Message.Content == "" {
		return "", fmt.Errorf("groq: empty response")
	}
	return result.Choices[0].Message.Content, nil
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
