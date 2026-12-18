# MovieList — Project Status

## Version / HEAD
- **Version:** `3.2.1` (`internal/version/VERSION`)
- **HEAD:** `7688eda` (`main`, tag `v3.2.1`)
- **Date:** 2026-12-18

## Last Completed
- **Актуалізація `README.md` під `v3.2.1` (у робочому дереві):**
  - Розділено конфігурацію `.env` (секрети та Google Sheets) і `settings.json` (`log_level: "auto"`, `scan_folders`, `excluded_folders`, `ai_models`, `github_*`) із посиланнями на `.env.example` і `settings.example.json` та приміткою про авто-міграцію `media_folder_path`/`media_sources`.
  - Оновлено опис трирівневого AI-каскаду (`Gemini → Groq → Mistral`, дефолтні списки моделей із коду, строгий порядок Gemini з `settings.json`, circuit breaker, прибрано застарілий Grok), єдиного вікна конфігурації, швидких дій перевірки в Редакторі (`✓`, `🔍`, `↑`/`↓`, автоперехід), збірки через `build.ps1` (`BuildMode=release`, `GitCommit`, коміт до збірки) і команд тестування.
- **Реліз `3.2.1` (`aa4bc03`, `7688eda`):**
  - Захист від хибного `movie → tv` для одиничних відеофайлів (`ParsedFile.SingleVideoFile`), `targetYear` для не-strict TV, пріоритет домінуючого `vote_count` над `newest()` із `NeedsReview`, захист AI `select`, резерв слоту `ru-RU`, політика `countrySU`, фікс `compatible_candidates` у AI `propose`, ручний пошук «Варіантів» із `ru-RU` fallback.
  - Фікс повторного `duplicate_tmdb_id` після `ConfirmMovieReview` (`manual_confirmed`), конвеєр перевірки в Редакторі (`✓`, `🔍`, `↑`/`↓`, автоперехід) та синхронізація редактора `settings.json` із вкладками папок і моделей.
- **Реліз `3.2.0` (`5697325`, `a1519ca`, `988ba71`):**
  - Строгий порядок моделей Gemini з `settings.json`, спрощення `scan_folders`/`excluded_folders` + `settings.example.json`, `BuildMode`-залежний `log_level` + `build.ps1`, об’єднана панель «Конфігурація» (`settings.json` + `.env`), інтеграція Mistral AI, circuit breaker, консолідація кореневих Go-тестів та покращення парсера/сиквелів/двомовних назв.

## Current Focus (WIP)
- Оновлення `README.md` та `STATUS.md` під `v3.2.1` у робочому дереві (очікують перегляду та коміту користувачем).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`): `02/C-1` (ключ серіальної папки `movies.filename`), `03/M-3` (`score > 0.95` у `matchTitle`), `02/L-2` (`ProviderModels` у `models.ts`).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).
- Оновити історичні згадки Grok, `.env`/SQLite-налаштувань і розрізнених тестових файлів у `AGENTS.md`, `CHANGELOG.md` (`3.2.0`/`3.2.1`) та `docs/` окремим doc-комітом.

## Next Step
- Переглянути `git diff` для `README.md` і `STATUS.md` та за рішенням користувача закомітити зміни.
