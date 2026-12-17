package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"movielist-app/internal/config"
	"movielist-app/internal/version"
)

const MistralModelsURL = "https://api.mistral.ai/v1/models"
const mistralChatURL = "https://api.mistral.ai/v1/chat/completions"

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

type mistralChatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Temperature float32       `json:"temperature"`
	MaxTokens   int           `json:"max_tokens,omitempty"`
}

// IsMistralTextModel filters Mistral's /v1/models catalog to general text chat
// families suitable for recognition and Ukrainian metadata localization.
func IsMistralTextModel(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, excluded := range []string{
		"embed", "moderation", "ocr", "voxtral", "tts", "audio",
		"transcribe", "codestral", "devstral", "mathstral", "leanstral", "fim",
		"mistral-code", "mistral-vibe",
	} {
		if strings.Contains(lower, excluded) {
			return false
		}
	}
	for _, prefix := range []string{
		"mistral-", "ministral-", "open-mistral-", "open-mixtral-",
		"mixtral-", "magistral-", "pixtral-",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// callMistral sends a prompt to Mistral's OpenAI-compatible chat completions
// endpoint and returns the raw assistant content string.
func (c *Client) callMistral(ctx context.Context, prompt, model string) (resultText string, requestErr error) {
	ctx, cancel := c.withModelBudget(ctx)
	defer cancel()
	defer finishModelAttempt(ctx, &resultText, &requestErr)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.cfg == nil || c.cfg.MistralAPIKey == "" {
		return "", fmt.Errorf("mistral: API key not configured")
	}
	if c.mistralLimiter != nil {
		if err := c.mistralLimiter.Wait(ctx); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	payload, err := json.Marshal(mistralChatRequest{
		Model:       model,
		Messages:    []chatMessage{{Role: "user", Content: prompt}},
		Temperature: 0.1,
		MaxTokens:   4096,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mistralChatURL, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.MistralAPIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "MovieList/"+version.Current)

	client := c.mistralHTTPClient
	if client == nil {
		return "", fmt.Errorf("mistral: client unavailable")
	}

	c.mistralCalls.Add(1)
	observation := startAIRequest(ctx, "mistral", model)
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
			return "", &providerTimeoutError{provider: "mistral", err: err}
		}
		return "", fmt.Errorf("mistral: network request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		msg := fmt.Sprintf("mistral: HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusTooManyRequests {
			msg = "mistral: rate_limited (429)"
		}
		return "", &providerHTTPError{
			provider:   "mistral",
			status:     resp.StatusCode,
			retryAfter: resp.Header.Get("Retry-After"),
			message:    msg,
		}
	}

	var result chatResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return "", fmt.Errorf("mistral: invalid response")
	}
	observation.chatResponse(result)
	if len(result.Choices) == 0 || result.Choices[0].Message.Content == "" {
		return "", fmt.Errorf("mistral: empty response")
	}

	return result.Choices[0].Message.Content, nil
}

func (c *Client) SetMistralModels(models []string) {
	c.modelsMu.Lock()
	defer c.modelsMu.Unlock()
	c.activeMistralModels = append([]string(nil), models...)
	c.breaker.clearDisabledModels("mistral")
}

func (c *Client) getMistralModels() []string {
	c.modelsMu.RLock()
	defer c.modelsMu.RUnlock()
	if len(c.activeMistralModels) > 0 {
		return append([]string(nil), c.activeMistralModels...)
	}
	if c.cfg != nil && len(c.cfg.MistralModels) > 0 {
		return append([]string(nil), c.cfg.MistralModels...)
	}
	return config.DefaultMistralModels()
}

func (c *Client) mistralTranslateFallback(ctx context.Context, prompt string) ([]BulkTranslateItem, error) {
	if _, ok := ctx.Value(attemptBudgetKey{}).(attemptBudgetSpec); !ok {
		ctx = withAttemptBudgetSpec(ctx, "localization", 1)
	}
	models := c.mistralModelsForOperation(ctx, "localization")
	candidates := make([]cascadeCandidate, len(models))
	for i, m := range models {
		candidates[i] = cascadeCandidate{provider: "mistral", model: m}
	}
	return c.runReserveTranslateCascade(ctx, "mistral", candidates, prompt)
}
