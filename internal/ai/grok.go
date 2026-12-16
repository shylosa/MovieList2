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

const grokAPIURL = "https://api.x.ai/v1/chat/completions"

type grokRequest struct {
	Model           string        `json:"model"`
	Messages        []grokMessage `json:"messages"`
	Temperature     float32       `json:"temperature"`
	ReasoningEffort string        `json:"reasoning_effort,omitempty"`
}

type grokMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type grokResponse struct {
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// callGrok sends a prompt to the Grok API and returns raw content string.
// Rate-limited via grokLimiter (30 RPM, burst=1). The prompt must already
// instruct the model to respond in JSON without markdown wrapping.
func (c *Client) callGrok(ctx context.Context, prompt string) (string, error) {
	return c.callGrokModel(ctx, prompt, c.getGrokModels()[0])
}

func (c *Client) callGrokModel(ctx context.Context, prompt, model string) (resultText string, requestErr error) {
	ctx, cancel := c.withModelBudget(ctx)
	defer cancel()
	defer finishModelAttempt(ctx, &resultText, &requestErr)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.cfg.GrokAPIKey == "" {
		return "", fmt.Errorf("grok: API key not configured")
	}
	if c.grokLimiter != nil {
		if err := c.grokLimiter.Wait(ctx); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	reasoning := c.grokReasoningEffort(model)
	payload, err := json.Marshal(grokRequest{
		Model:           model,
		Messages:        []grokMessage{{Role: "user", Content: prompt}},
		Temperature:     0.1,
		ReasoningEffort: reasoning,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, grokAPIURL, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.GrokAPIKey)
	req.Header.Set("User-Agent", "MovieList/"+version.Current)

	observation := startAIRequest(ctx, "grok", model)
	observation.thinking = reasoning
	defer func() {
		finishModelAttempt(ctx, &resultText, &requestErr)
		observation.finish(requestErr)
	}()
	resp, err := c.grokHTTPClient.Do(req)
	if resp != nil {
		observation.status = resp.StatusCode
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if isNetworkTimeoutError(err) {
			return "", &providerTimeoutError{provider: "grok", err: err}
		}
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var apiErr struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if readErr != nil {
			utils.LoggerWithTrace(ctx).Warn("grok_error_body_read_failed", slog.Any("error", readErr))
		}
		// safe to ignore: malformed error bodies fall through to the generic status error.
		_ = json.Unmarshal(body, &apiErr)
		retryAfter := resp.Header.Get("Retry-After")
		var msg string
		if resp.StatusCode == http.StatusTooManyRequests {
			if apiErr.Error.Code != "" {
				msg = fmt.Sprintf("grok: rate_limited (429) (code: %s)", apiErr.Error.Code)
			} else {
				msg = "grok: rate_limited (429)"
			}
		} else if apiErr.Error.Code != "" {
			msg = fmt.Sprintf("grok: status %d (code: %s)", resp.StatusCode, apiErr.Error.Code)
		} else {
			msg = fmt.Sprintf("grok: unexpected status %d", resp.StatusCode)
		}
		return "", &providerHTTPError{
			provider:   "grok",
			status:     resp.StatusCode,
			retryAfter: retryAfter,
			message:    msg,
		}
	}

	var result grokResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return "", err
	}
	observation.chatResponse(result)
	if len(result.Choices) == 0 || result.Choices[0].Message.Content == "" {
		return "", fmt.Errorf("grok: empty response")
	}

	return result.Choices[0].Message.Content, nil
}

func (c *Client) SetGrokModels(models []string) {
	c.modelsMu.Lock()
	defer c.modelsMu.Unlock()
	c.activeGrokModels = append([]string(nil), models...)
}

// SetGrokReasoningEfforts records discovered reasoning_effort settings per Grok model
// ("none" when supported, or "low" for low-only reasoning models).
func (c *Client) SetGrokReasoningEfforts(efforts map[string]string) {
	c.modelsMu.Lock()
	defer c.modelsMu.Unlock()
	if len(efforts) == 0 {
		c.grokReasoningEfforts = nil
		return
	}
	copied := make(map[string]string, len(efforts))
	for k, v := range efforts {
		copied[k] = v
	}
	c.grokReasoningEfforts = copied
}

func (c *Client) grokReasoningEffort(model string) string {
	if strings.HasPrefix(model, "grok-3-mini") {
		return "low"
	}
	c.modelsMu.RLock()
	defer c.modelsMu.RUnlock()
	return c.grokReasoningEfforts[model]
}
func (c *Client) getGrokModels() []string {
	c.modelsMu.RLock()
	defer c.modelsMu.RUnlock()
	if len(c.activeGrokModels) > 0 {
		return append([]string(nil), c.activeGrokModels...)
	}
	if c.cfg.GrokModel != "" {
		return []string{c.cfg.GrokModel}
	}
	return []string{"grok-3-mini"}
}
