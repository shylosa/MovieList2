package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/utils"
	"movielist-app/internal/version"
)

type ProviderModels struct {
	Current    []string `json:"current"`
	Configured bool     `json:"configured"`
}

// GetModelSelections reads local state only; opening settings never calls a provider.
func (a *App) GetModelSelections() map[string]ProviderModels {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return map[string]ProviderModels{}
	}
	defer release()
	return a.modelSelectionsWith(ctx)
}

func (a *App) modelSelectionsWith(ctx context.Context) map[string]ProviderModels {
	cfg := a.configSnapshot()
	if cfg == nil {
		return map[string]ProviderModels{
			"gemini":  {a.configuredGeminiModelsWith(ctx), false},
			"groq":    {a.configuredGroqModelsWith(ctx), false},
			"mistral": {a.configuredMistralModelsWith(ctx), false},
		}
	}
	return map[string]ProviderModels{
		"gemini":  {a.configuredGeminiModelsWith(ctx), cfg.GeminiAPIKey != ""},
		"groq":    {a.configuredGroqModelsWith(ctx), cfg.GroqAPIKey != ""},
		"mistral": {a.configuredMistralModelsWith(ctx), cfg.MistralAPIKey != ""},
	}
}

func (a *App) configuredMistralModels() []string {
	return a.configuredMistralModelsWith(a.lifecycleContext())
}

func (a *App) configuredMistralModelsWith(ctx context.Context) []string {
	if a.db != nil {
		var selected []string
		if raw := a.db.GetState(ctx, "selected_mistral_models"); raw != "" && json.Unmarshal([]byte(raw), &selected) == nil && len(selected) > 0 {
			return selected
		}
	}
	cfg := a.configSnapshot()
	if cfg != nil && cfg.MistralModel != "" {
		return []string{cfg.MistralModel}
	}
	return []string{"mistral-large-latest"}
}

// Capture selections once, without mutating the shared AI client.
func (a *App) modelContext(ctx context.Context) context.Context {
	if a.configSnapshot() == nil {
		return ctx
	}
	return ai.WithModelSelection(
		ctx,
		a.configuredGeminiModelsWith(ctx),
		a.configuredGroqModelsWith(ctx),
		a.configuredMistralModelsWith(ctx),
	)
}

func (a *App) SetProviderModels(provider string, names []string) error {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return err
	}
	defer release()
	if provider != "gemini" && provider != "groq" && provider != "mistral" {
		return fmt.Errorf("unknown AI provider")
	}
	if len(names) == 0 {
		return fmt.Errorf("оберіть хоча б одну модель")
	}
	current := a.modelSelectionsWith(ctx)[provider].Current
	a.modelsMutex.RLock()
	available := append([]string(nil), a.discoveredAIModels...)
	if provider == "groq" {
		available = append([]string(nil), a.discoveredGroqModels...)
	}
	if provider == "mistral" {
		available = append([]string(nil), a.discoveredMistralModels...)
	}
	a.modelsMutex.RUnlock()
	allowed := make(map[string]bool)
	for _, name := range append(current, available...) {
		allowed[name] = true
	}
	selected := make([]string, 0, len(names))
	seen := make(map[string]bool)
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !allowed[name] {
			return fmt.Errorf("модель відсутня в отриманому каталозі")
		}
		if !seen[name] {
			selected = append(selected, name)
			seen[name] = true
		}
	}
	if a.db == nil {
		return fmt.Errorf("database unavailable")
	}
	encoded, err := json.Marshal(selected)
	if err != nil {
		return err
	}
	if err := a.db.SetState(ctx, "selected_"+provider+"_models", string(encoded)); err != nil {
		return err
	}
	a.modelsMutex.Lock()
	a.aiModelsCache = nil
	a.modelsMutex.Unlock()
	return nil
}

func (a *App) GetMistralModelCatalog() (AIModelCatalog, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return AIModelCatalog{}, err
	}
	defer release()
	current := a.configuredMistralModelsWith(ctx)
	cfg := a.configSnapshot()
	if cfg == nil || cfg.MistralAPIKey == "" {
		return AIModelCatalog{Current: current}, fmt.Errorf("MISTRAL_API_KEY не задано")
	}
	apiKey := cfg.MistralAPIKey
	resCh := a.modelsGroup.DoChan("mistral_catalog", func() (interface{}, error) {
		reqCtx, cancel := context.WithTimeout(utils.WithOperation(ctx, "mistral_model_catalog"), 15*time.Second)
		defer cancel()
		if err := reqCtx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ai.MistralModelsURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "MovieList/"+version.Current)
		client := a.aiModelsHTTPClient
		if client == nil {
			client = &http.Client{Timeout: 15 * time.Second}
		}
		observed := utils.ObserveHTTP(client, "mistral", "model_catalog")
		resp, err := observed.Do(req)
		if err != nil {
			if reqCtx.Err() != nil {
				return nil, reqCtx.Err()
			}
			return nil, fmt.Errorf("не вдалося отримати каталог Mistral")
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, mistralCatalogHTTPError(resp)
		}
		var catalog struct {
			Data []struct {
				ID           string `json:"id"`
				Capabilities *struct {
					CompletionChat *bool `json:"completion_chat"`
				} `json:"capabilities"`
			} `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&catalog); err != nil {
			return nil, fmt.Errorf("некоректний каталог Mistral")
		}
		names := make(map[string]bool)
		filteredNames := make(map[string]bool)
		for _, model := range catalog.Data {
			if err := reqCtx.Err(); err != nil {
				return nil, err
			}
			if model.Capabilities != nil && model.Capabilities.CompletionChat != nil && !*model.Capabilities.CompletionChat {
				filteredNames[model.ID] = true
				continue
			}
			if ai.IsMistralTextModel(model.ID) {
				names[model.ID] = true
			} else {
				filteredNames[model.ID] = true
			}
		}
		available := make([]string, 0, len(names))
		for name := range names {
			available = append(available, name)
		}
		sort.Strings(available)
		filteredOut := make([]string, 0, len(filteredNames))
		for name := range filteredNames {
			if !names[name] {
				filteredOut = append(filteredOut, name)
			}
		}
		logModelCatalogFetched(reqCtx, "mistral", len(catalog.Data), available, filteredOut)
		a.modelsMutex.Lock()
		a.discoveredMistralModels = append([]string(nil), available...)
		a.modelsMutex.Unlock()
		if a.aiClient != nil {
			a.aiClient.SyncCatalogAvailability("mistral", current, available)
		}
		return available, nil
	})
	select {
	case <-ctx.Done():
		return AIModelCatalog{Current: current}, ctx.Err()
	case res := <-resCh:
		if res.Err != nil {
			return AIModelCatalog{Current: current}, res.Err
		}
		return AIModelCatalog{Current: current, Available: res.Val.([]string)}, nil
	}
}

// Classify the provider response without returning or logging remote content.
func mistralCatalogHTTPError(resp *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	reason := "request_failed"
	message := fmt.Sprintf("каталог Mistral: HTTP %d", resp.StatusCode)
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		reason = "invalid_api_key"
		message = "Mistral не прийняв ключ. Перевірте MISTRAL_API_KEY і перезапустіть програму"
	case http.StatusForbidden:
		reason = "access_denied"
		message = "Mistral відмовив у доступі до каталогу (HTTP 403). Перевірте дозволи ключа та доступ до API"
	case http.StatusTooManyRequests:
		reason = "rate_limited"
		message = "Mistral обмежив частоту запитів. Спробуйте отримати каталог Mistral пізніше"
	}
	slog.Warn("mistral_catalog_failed", slog.Int("http_status", resp.StatusCode), slog.String("reason", reason))
	return fmt.Errorf("%s", message)
}

func logModelCatalogFetched(ctx context.Context, provider string, total int, available, filteredOut []string) {
	availCopy := make([]string, len(available))
	copy(availCopy, available)
	filteredCopy := make([]string, len(filteredOut))
	copy(filteredCopy, filteredOut)
	sort.Strings(filteredCopy)
	utils.LoggerWithTrace(ctx).Debug("ai_model_catalog_fetched",
		slog.String("provider", provider),
		slog.Int("total_count", total),
		slog.Int("available_count", len(availCopy)),
		slog.Any("available", availCopy),
		slog.Int("filtered_out_count", len(filteredCopy)),
		slog.Any("filtered_out", filteredCopy),
	)
}
