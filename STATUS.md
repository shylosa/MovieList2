# MovieList — Project Status

## Version / HEAD
- **Version:** `3.1.2` (`internal/version/VERSION`)
- **HEAD:** `4561570` (`main`, `Release 3.1.2`)
- **Date:** 2026-12-12

## Last Completed
- **Release 3.1.2 (`4561570`):** фіналізовано версію `3.1.2` у `VERSION`, `wails.json`, `frontend/package.json`, `frontend/index.html` та `CHANGELOG.md`.
- Додано fallback для `ё`/`е` у `manualReverseSpellings` (зокрема `Dom konca vremjon`) із тестами в `internal/tmdb/translit_test.go`, `recognition_recovery_test.go` та `app_candidates_test.go`.
- Завершено та архівовано фази 1–5 плану аудиту (`docs/reports/audit-2026-12/00-action-plan.md`, коміти `bc26a63..36d279f`).

## Current Focus (WIP)
- Робоче дерево чисте (поза поточним впровадженням workflow синхронізації контексту).
- Очікується чиста production-збірка та ручне приймання `3.1.2` у реальному середовищі.

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`):
  - `02/C-1` (п. 2): зміна ключа серіальної папки `movies.filename` потребує окремого дизайн-рішення та міграції БД.
  - `03/M-3` (п. 2): пріоритет `score > 0.95` над `containsTitleTokens` у `matchTitle` потребує офлайн A/B.
  - `02/L-2` (п. 1): відсутність `ProviderModels` у `frontend/wailsjs/go/models.ts` (обмеження Wails v2).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).

## Next Step
- Виконати чисту production-збірку через `build.ps1` і провести ручне приймання за `DESIGN_CHECKLIST.md`.
