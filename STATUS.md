# MovieList — Project Status

## Version / HEAD
- **Version:** `3.1.2` (`internal/version/VERSION`)
- **HEAD:** `be9621a` (`main`)
- **Date:** 2026-12-17

## Last Completed
- **Заміна провайдера xAI Grok на Mistral AI (`Gemini` → `Groq` → `Mistral`):**
  - Повністю видалено провайдер Grok (`internal/ai/grok.go`, `grok_test.go`, `GROK_API_KEY`, `GROK_MODEL`, `GetGrokModelCatalog`).
  - Додано провайдер Mistral ([mistral.go](internal/ai/mistral.go), [mistral_test.go](internal/ai/mistral_test.go)) з OpenAI-сумісними ендпоїнтами `/v1/chat/completions` і `/v1/models`, `MISTRAL_API_KEY`/`MISTRAL_MODEL`, `IsMistralTextModel`, інтеграцією з `circuitBreaker`, `providerHTTPError` (`Retry-After` на `429`), `providerTimeoutError`, динамічним `computeAttemptTimeout` і структурованим логуванням (`provider: "mistral"`).
  - Підключено трирівневий каскад `Gemini` → `Groq` → `Mistral` у `RecognizeBulk` і `TranslateBulk`/`TranslateMetadata`, додано операційне впорядкування моделей Mistral у [model_selection.go](internal/ai/model_selection.go), каталог `GetMistralModelCatalog` у [app_models.go](app_models.go), `DEBUG`-подію `ai_model_catalog_fetched` для всіх 3 провайдерів та третю колонку `Mistral AI` у [model-tables.js](frontend/src/model-tables.js).
- **Golden-регресійний набір для парсера й транслітерації (`internal/tmdb`):**
  - Додано табличний набір [golden_filenames.json](internal/tmdb/testdata/golden_filenames.json) і раннер [golden_test.go](internal/tmdb/golden_test.go) для перевірки `ParseFilename`, `manualReverseSpellings`, `recoveryForms` і `transliterationVariants`.
- **Стійкий AI-каскад і Circuit Breaker (`internal/ai`, `internal/tmdb`):**
  - Потокобезпечний `circuitBreaker` ([circuit_breaker.go](internal/ai/circuit_breaker.go)), операційні порядки моделей ([model_selection.go](internal/ai/model_selection.go)), динамічні таймаути ([budget.go](internal/ai/budget.go)) і prompt guardrail `recognition-v2.2` ([recognition.go](internal/ai/recognition.go)).

## Current Focus (WIP)
- Заміна Grok на Mistral (`Gemini` → `Groq` → `Mistral`) у робочому дереві (очікує рев’ю, без коміту).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`):
  - `02/C-1` (п. 2): зміна ключа серіальної папки `movies.filename` потребує окремого дизайн-рішення та міграції БД.
  - `03/M-3` (п. 2): пріоритет `score > 0.95` над `containsTitleTokens` у `matchTitle` потребує офлайн A/B.
  - `02/L-2` (п. 1): відсутність `ProviderModels` у `frontend/wailsjs/go/models.ts` (обмеження Wails v2).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).
- Потрібно оновити історичні згадки Grok у `AGENTS.md` та `docs/` окремим doc-комітом.

## Next Step
- Переглянути diff, за потреби оновити `AGENTS.md`/`docs/` і виконати чисту production-збірку через `build.ps1`.
