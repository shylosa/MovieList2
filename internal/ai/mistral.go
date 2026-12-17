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

type chatMessageContent string

// UnmarshalJSON accepts a plain string, null, or Mistral-style structured
// content-part arrays (skipping internal thinking/reasoning blocks and
// concatenating text output chunks).
func (c *chatMessageContent) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*c = ""
		return nil
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*c = chatMessageContent(s)
		return nil
	case '[':
		var rawParts []json.RawMessage
		if err := json.Unmarshal(trimmed, &rawParts); err != nil {
			return err
		}
		var b strings.Builder
		for _, rawPart := range rawParts {
			text, err := extractChatContentPartText(rawPart)
			if err != nil {
				return err
			}
			b.WriteString(text)
		}
		*c = chatMessageContent(b.String())
		return nil
	case '{':
		text, err := extractChatContentPartText(trimmed)
		if err != nil {
			return err
		}
		*c = chatMessageContent(text)
		return nil
	default:
		return &json.UnmarshalTypeError{Value: jsonTokenKind(trimmed[0]), Field: "content"}
	}
}

func extractChatContentPartText(raw []byte) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", err
		}
		return s, nil
	case '{':
		var part struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &part); err != nil {
			return "", err
		}
		switch strings.ToLower(strings.TrimSpace(part.Type)) {
		case "thinking", "reasoning":
			return "", nil
		case "", "text", "output_text":
			return part.Text, nil
		default:
			return "", nil
		}
	default:
		return "", &json.UnmarshalTypeError{Value: jsonTokenKind(trimmed[0]), Field: "content"}
	}
}

func jsonTokenKind(first byte) string {
	switch first {
	case 't', 'f':
		return "boolean"
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 'n':
		return "null"
	default:
		return "number"
	}
}

type chatResponse struct {
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content chatMessageContent `json:"content"`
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

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if isNetworkTimeoutError(err) {
			return "", &providerTimeoutError{provider: "mistral", err: err}
		}
		observation.recordInvalidHTTP200(body, nil, "body_read_error", c.configuredSecrets()...)
		return "", fmt.Errorf("mistral: invalid response")
	}

	var result chatResponse
	if err := json.Unmarshal(body, &result); err != nil {
		observation.recordInvalidHTTP200(body, err, "json_decode_error", c.configuredSecrets()...)
		return "", fmt.Errorf("mistral: invalid response")
	}
	observation.chatResponse(result)
	if len(result.Choices) == 0 {
		observation.recordInvalidHTTP200(body, nil, "empty_choices", c.configuredSecrets()...)
		return "", fmt.Errorf("mistral: empty response")
	}
	content := string(result.Choices[0].Message.Content)
	if strings.TrimSpace(content) == "" {
		observation.recordInvalidHTTP200(body, nil, "empty_content", c.configuredSecrets()...)
		return "", fmt.Errorf("mistral: empty response")
	}

	return content, nil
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
