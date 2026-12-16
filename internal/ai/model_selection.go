package ai

import (
	"context"
	"slices"
	"strings"
)

type modelSelectionKey struct{}
type modelSelection struct{ gemini, grok, groq []string }

// WithModelSelection captures an immutable cascade for the whole operation,
// including its background localization tasks, while sharing clients and limiters.
func WithModelSelection(ctx context.Context, gemini, grok []string) context.Context {
	return context.WithValue(ctx, modelSelectionKey{}, modelSelection{
		gemini: append([]string(nil), gemini...), grok: append([]string(nil), grok...),
	})
}

func WithGroqModelSelection(ctx context.Context, models []string) context.Context {
	selection, _ := ctx.Value(modelSelectionKey{}).(modelSelection)
	selection.groq = append([]string(nil), models...)
	return context.WithValue(ctx, modelSelectionKey{}, selection)
}

func (c *Client) groqModelsForContext(ctx context.Context) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.groq) > 0 {
		return append([]string(nil), selection.groq...)
	}
	if c.cfg != nil && c.cfg.GroqModel != "" {
		return []string{c.cfg.GroqModel}
	}
	return []string{"openai/gpt-oss-120b"}
}

func (c *Client) groqModelsForOperation(ctx context.Context, operation string) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.groq) > 0 {
		return orderGroqModelsForOperation(operation, selection.groq)
	}
	if c.cfg != nil && c.cfg.GroqModel != "" {
		return []string{c.cfg.GroqModel}
	}
	// Prioritize stronger models first for both recognition and Ukrainian localization quality.
	return []string{"openai/gpt-oss-120b", "openai/gpt-oss-20b"}
}

func (c *Client) modelsForContext(ctx context.Context) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.gemini) > 0 {
		return filterGeminiModels(selection.gemini)
	}
	return c.getModels()
}

func (c *Client) modelsForOperation(ctx context.Context, operation string) []string {
	return orderGeminiModelsForOperation(operation, c.modelsForContext(ctx))
}

func (c *Client) grokModelsForContext(ctx context.Context) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.grok) > 0 {
		return append([]string(nil), selection.grok...)
	}
	return c.getGrokModels()
}

func orderGeminiModelsForOperation(operation string, models []string) []string {
	ordered := append([]string(nil), models...)
	if len(ordered) <= 1 {
		return ordered
	}
	slices.SortStableFunc(ordered, func(a, b string) int {
		return geminiModelTier(operation, a) - geminiModelTier(operation, b)
	})
	return ordered
}

func geminiModelTier(operation, model string) int {
	lower := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "models/")
	isLite := strings.Contains(lower, "-lite")
	isPro := strings.Contains(lower, "-pro")
	thinking := geminiThinking(lower)
	zeroThinking := thinking != nil && thinking.ThinkingBudget != nil && *thinking.ThinkingBudget == 0

	switch operation {
	case "localization", "metadata_repair":
		switch {
		case isLite:
			return 0
		case isPro:
			return 2
		default:
			return 1
		}
	default: // "recognition"
		switch {
		case !zeroThinking && !isLite:
			return 0
		case !isLite:
			return 1
		default:
			return 2
		}
	}
}

func orderGroqModelsForOperation(operation string, models []string) []string {
	ordered := append([]string(nil), models...)
	if len(ordered) <= 1 {
		return ordered
	}
	slices.SortStableFunc(ordered, func(a, b string) int {
		return groqModelTier(operation, a) - groqModelTier(operation, b)
	})
	return ordered
}

func groqModelTier(_ string, model string) int {
	lower := strings.ToLower(strings.TrimSpace(model))
	isHeavy := strings.Contains(lower, "-120b") || strings.Contains(lower, "-405b") ||
		strings.Contains(lower, "large")
	isFast := !isHeavy && (strings.Contains(lower, "-20b") || strings.Contains(lower, "-8b") ||
		strings.Contains(lower, "instant") || strings.Contains(lower, "mini") ||
		strings.Contains(lower, "lite") || strings.Contains(lower, "small") ||
		strings.Contains(lower, "gemma"))
	// Both recognition and localization/metadata_repair prioritize larger,
	// more capable Groq models ahead of smaller fast models for accuracy and
	// natural Ukrainian translation quality.
	switch {
	case isHeavy || strings.Contains(lower, "70b"):
		return 0
	case isFast:
		return 2
	default:
		return 1
	}
}
