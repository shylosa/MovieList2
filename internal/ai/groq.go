package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"movielist-app/internal/utils"
	"movielist-app/internal/version"
)

const GroqModelsURL = "https://api.groq.com/openai/v1/models"
const groqChatURL = "https://api.groq.com/openai/v1/chat/completions"

type groqChatRequest struct {
	grokRequest
	MaxCompletionTokens int `json:"max_completion_tokens"`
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
	// Reserve traffic retains the conservative shared 30 RPM, burst=1 limiter.
	if c.grokLimiter != nil {
		if err := c.grokLimiter.Wait(ctx); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Bound generated text for catalog batches instead of using the model's
	// full default output allowance.
	payload := groqChatRequest{grokRequest: grokRequest{Model: model, Messages: []grokMessage{{Role: "user", Content: prompt}}, Temperature: 0.1}, MaxCompletionTokens: 4096}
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
		return "", fmt.Errorf("groq: network request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("groq: HTTP %d", resp.StatusCode)
	}
	var result grokResponse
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
	var lastErr error
	for _, model := range c.groqModelsForContext(ctx) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logModelFallback(ctx, "groq", model, lastErr)
		raw, err := c.callGroq(ctx, prompt, model)
		var result []BulkTranslateItem
		if err == nil {
			err = json.Unmarshal([]byte(cleanJSON(raw)), &result)
		}
		if err == nil && len(result) == 0 {
			err = fmt.Errorf("groq: empty translation results")
		}
		if err != nil {
			lastErr = err
			continue
		}
		noteChatResults(ctx, len(result))
		utils.LoggerWithTrace(ctx).Info("groq_translate_success", slog.String("model", model), slog.Int("results_count", len(result)))
		return result, nil
	}
	return nil, fmt.Errorf("groq translate failed: %w", lastErr)
}
