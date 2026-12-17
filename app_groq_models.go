package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"

	"movielist-app/internal/ai"
	"movielist-app/internal/utils"
	"movielist-app/internal/version"
)

func (a *App) configuredGroqModels() []string {
	return a.configuredGroqModelsWith(a.lifecycleContext())
}

func (a *App) configuredGroqModelsWith(ctx context.Context) []string {
	if a.db != nil {
		var selected []string
		if raw := a.db.GetState(ctx, "selected_groq_models"); raw != "" && json.Unmarshal([]byte(raw), &selected) == nil && len(selected) > 0 {
			return selected
		}
	}
	cfg := a.configSnapshot()
	if cfg != nil && cfg.GroqModel != "" {
		return []string{cfg.GroqModel}
	}
	return []string{"openai/gpt-oss-120b"}
}

func (a *App) GetGroqModelCatalog() (AIModelCatalog, error) {
	ctx, release, err := a.beginOperation()
	if err != nil {
		return AIModelCatalog{}, err
	}
	defer release()
	current := a.configuredGroqModelsWith(ctx)
	cfg := a.configSnapshot()
	if cfg == nil || cfg.GroqAPIKey == "" {
		return AIModelCatalog{Current: current}, fmt.Errorf("GROQ_API_KEY не задано")
	}
	apiKey := cfg.GroqAPIKey
	resCh := a.modelsGroup.DoChan("groq_catalog", func() (interface{}, error) {
		reqCtx, cancel := context.WithTimeout(utils.WithOperation(ctx, "groq_model_catalog"), 15*time.Second)
		defer cancel()
		if err := reqCtx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ai.GroqModelsURL, nil)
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
		observed := utils.ObserveHTTP(client, "groq", "model_catalog")
		resp, err := observed.Do(req)
		if err != nil {
			if reqCtx.Err() != nil {
				return nil, reqCtx.Err()
			}
			return nil, fmt.Errorf("не вдалося отримати каталог Groq")
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			switch resp.StatusCode {
			case http.StatusUnauthorized:
				return nil, fmt.Errorf("Groq не прийняв ключ. Перевірте GROQ_API_KEY і перезапустіть програму")
			case http.StatusForbidden:
				return nil, fmt.Errorf("Groq відмовив у доступі до каталогу (HTTP 403). Перевірте дозволи ключа та доступ до API")
			default:
				return nil, fmt.Errorf("каталог Groq: HTTP %d", resp.StatusCode)
			}
		}
		var catalog struct {
			Data []struct {
				ID     string `json:"id"`
				Active *bool  `json:"active"`
			} `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&catalog); err != nil {
			return nil, fmt.Errorf("некоректний каталог Groq")
		}
		names := make(map[string]bool)
		filteredNames := make(map[string]bool)
		for _, model := range catalog.Data {
			if err := reqCtx.Err(); err != nil {
				return nil, err
			}
			if (model.Active == nil || *model.Active) && ai.IsGroqTextModel(model.ID) {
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
		logModelCatalogFetched(reqCtx, "groq", len(catalog.Data), available, filteredOut)
		a.modelsMutex.Lock()
		a.discoveredGroqModels = append([]string(nil), available...)
		a.modelsMutex.Unlock()
		if a.aiClient != nil {
			a.aiClient.SyncCatalogAvailability("groq", current, available)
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
