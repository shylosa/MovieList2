package ai

import (
	"context"
	"slices"
	"strings"

	"movielist-app/internal/config"
)

type modelSelectionKey struct{}
type modelSelection struct{ gemini, groq, mistral []string }

// WithModelSelection captures an immutable cascade for the whole operation,
// including its background localization tasks, while sharing clients and limiters.
func WithModelSelection(ctx context.Context, gemini, groq, mistral []string) context.Context {
	return context.WithValue(ctx, modelSelectionKey{}, modelSelection{
		gemini:  append([]string(nil), gemini...),
		groq:    append([]string(nil), groq...),
		mistral: append([]string(nil), mistral...),
	})
}

func WithGroqModelSelection(ctx context.Context, models []string) context.Context {
	selection, _ := ctx.Value(modelSelectionKey{}).(modelSelection)
	selection.groq = append([]string(nil), models...)
	return context.WithValue(ctx, modelSelectionKey{}, selection)
}

func WithMistralModelSelection(ctx context.Context, models []string) context.Context {
	selection, _ := ctx.Value(modelSelectionKey{}).(modelSelection)
	selection.mistral = append([]string(nil), models...)
	return context.WithValue(ctx, modelSelectionKey{}, selection)
}

func (c *Client) groqModelsForContext(ctx context.Context) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.groq) > 0 {
		return append([]string(nil), selection.groq...)
	}
	if c.cfg != nil && len(c.cfg.GroqModels) > 0 {
		return append([]string(nil), c.cfg.GroqModels...)
	}
	return config.DefaultGroqModels()
}

func (c *Client) groqModelsForOperation(ctx context.Context, operation string) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.groq) > 0 {
		return orderGroqModelsForOperation(operation, selection.groq)
	}
	if c.cfg != nil && len(c.cfg.GroqModels) > 0 {
		return orderGroqModelsForOperation(operation, c.cfg.GroqModels)
	}
	// Prioritize stronger models first for both recognition and Ukrainian localization quality.
	return config.DefaultGroqModels()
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

func (c *Client) mistralModelsForContext(ctx context.Context) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.mistral) > 0 {
		return append([]string(nil), selection.mistral...)
	}
	return c.getMistralModels()
}

func (c *Client) mistralModelsForOperation(ctx context.Context, operation string) []string {
	if selection, ok := ctx.Value(modelSelectionKey{}).(modelSelection); ok && len(selection.mistral) > 0 {
		return orderMistralModelsForOperation(operation, selection.mistral)
	}
	c.modelsMu.RLock()
	active := append([]string(nil), c.activeMistralModels...)
	c.modelsMu.RUnlock()
	if len(active) > 0 {
		return orderMistralModelsForOperation(operation, active)
	}
	if c.cfg != nil && len(c.cfg.MistralModels) > 0 {
		return orderMistralModelsForOperation(operation, c.cfg.MistralModels)
	}
	return defaultMistralModels(operation)
}

func defaultMistralModels(_ string) []string {
	// Prioritize stronger models first for both recognition and Ukrainian localization quality.
	return config.DefaultMistralModels()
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

func orderMistralModelsForOperation(operation string, models []string) []string {
	ordered := append([]string(nil), models...)
	if len(ordered) <= 1 {
		return ordered
	}
	slices.SortStableFunc(ordered, func(a, b string) int {
		return mistralModelTier(operation, a) - mistralModelTier(operation, b)
	})
	return ordered
}

func mistralModelTier(_ string, model string) int {
	lower := strings.ToLower(strings.TrimSpace(model))
	isLarge := strings.Contains(lower, "large")
	isSmall := !isLarge && (strings.Contains(lower, "small") ||
		strings.Contains(lower, "ministral") ||
		strings.Contains(lower, "nemo") ||
		strings.Contains(lower, "tiny") ||
		strings.Contains(lower, "mini"))
	// Both recognition and localization/metadata_repair prioritize stronger
	// Mistral models ahead of smaller fast models for accuracy and natural
	// Ukrainian translation quality.
	switch {
	case isLarge:
		return 0
	case isSmall:
		return 2
	default:
		return 1
	}
}
