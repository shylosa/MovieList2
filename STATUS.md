# MovieList — Project Status

## Version / HEAD
- **Version:** `3.1.2` (`internal/version/VERSION`)
- **HEAD:** `11e7153` (`main`)
- **Date:** 2026-12-17

## Last Completed
- **Golden-регресійний набір для парсера й транслітерації (`internal/tmdb`):**
  - Додано табличний набір [golden_filenames.json](internal/tmdb/testdata/golden_filenames.json) і раннер [golden_test.go](internal/tmdb/golden_test.go) для перевірки `ParseFilename`, `manualReverseSpellings`, `recoveryForms` і `transliterationVariants` (8 стартових кейсів, зокрема `Dom konca vremjon`, `AMZN`, кирилична серія без `SxxExx`, `Kto ya`, `US`, `Bojcovskij club`, `Cam`/`Coda`).
- **Стійкий AI-каскад і Circuit Breaker (`internal/ai`, `internal/tmdb`):**
  - Додано спільний потокобезпечний `circuitBreaker` ([circuit_breaker.go](internal/ai/circuit_breaker.go)) з інжектованим годинником: cooldown `3m -> 6m` на `500/503/504`/timeout, provider-level `3m` після 2 поспіль відмов різних моделей на `503/504`/timeout, `90s` / обмежений `Retry-After` на `429`, сесійне вимкнення моделі на `404`/відсутності в каталозі, сесійне вимкнення провайдера на `401/403` (скидання при зміні API-ключа), half-open probe найближчої моделі при повному cooldown і події `ai_cooldown_applied` / `ai_cooldown_skipped` / `ai_cooldown_probe`.
  - Розділено порядок моделей за операцією (`recognition` vs `localization`) у [model_selection.go](internal/ai/model_selection.go), замінено фіксований `30s` таймаут на динамічний (`min(10s+1.5s*N, 25s)` для recognition і `min(8s+1.0s*N, 20s)` для localization з обмеженням `batchRemaining`) у [budget.go](internal/ai/budget.go).
  - Додано `ai_reason` у JSON `RecognitionEvidence` і guardrail для `tmdb_no_match` у промпт `recognition-v2.2` ([recognition.go](internal/ai/recognition.go)).
- **Захищене прийняття AI-гіпотези та транслітерація (`19522a6`, `20e8819`):**
  - `canAcceptUnverifiedProposal` (`NeedsReview = true` / `filename_title_unverified`), покращення транслітерації (`"je": "е"`, `phoneticForms`, `reverseCSpelling`, `applyManualInfinitive`, `SearchManualCandidates` fallback).

## Current Focus (WIP)
- Новий circuit breaker, операційні каскади, динамічні таймаути та prompt guardrail у робочому дереві (очікує рев’ю, без коміту).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`):
  - `02/C-1` (п. 2): зміна ключа серіальної папки `movies.filename` потребує окремого дизайн-рішення та міграції БД.
  - `03/M-3` (п. 2): пріоритет `score > 0.95` над `containsTitleTokens` у `matchTitle` потребує офлайн A/B.
  - `02/L-2` (п. 1): відсутність `ProviderModels` у `frontend/wailsjs/go/models.ts` (обмеження Wails v2).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).

## Next Step
- Перевірити зміни в робочому дереві, за потреби виконати чисту production-збірку через `build.ps1` і провести ручне приймання за `DESIGN_CHECKLIST.md`.
