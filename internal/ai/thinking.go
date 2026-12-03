package ai

import (
	"strconv"

	"google.golang.org/genai"
)

// Aliases with a moving target and unknown model IDs use the provider default.
func geminiThinking(model string) *genai.ThinkingConfig {
	switch model {
	case "gemini-3-flash-preview", "gemini-3.1-flash-lite", "gemini-3.1-flash-lite-preview", "gemini-3.5-flash", "gemini-3.5-flash-lite", "gemini-3.6-flash":
		return &genai.ThinkingConfig{ThinkingLevel: genai.ThinkingLevelMinimal}
	case "gemini-3-pro-preview", "gemini-3.1-pro-preview", "gemini-3.1-pro-preview-customtools", "gemini-3.7-flash", "gemini-3.8-flash":
		return &genai.ThinkingConfig{ThinkingLevel: genai.ThinkingLevelLow}
	case "gemini-2.5-flash", "gemini-2.5-flash-lite":
		return &genai.ThinkingConfig{ThinkingBudget: genai.Ptr[int32](0)}
	case "gemini-2.5-pro":
		return &genai.ThinkingConfig{ThinkingBudget: genai.Ptr[int32](128)}
	default:
		return nil
	}
}

func thinkingSetting(config *genai.ThinkingConfig) string {
	if config == nil {
		return ""
	}
	if config.ThinkingBudget != nil {
		return "budget=" + strconv.Itoa(int(*config.ThinkingBudget))
	}
	return string(config.ThinkingLevel)
}
