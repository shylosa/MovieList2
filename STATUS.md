# MovieList — Project Status

## Version / HEAD
- **Version:** `3.2.1` (`internal/version/VERSION`)
- **HEAD:** `7688eda` (`main`, tag `v3.2.1`)
- **Date:** 2026-12-18

## Last Completed
- **Очищення легасі (1+2+3+4) і видалення `ai_resolutions` (у робочому дереві):**
  - Видалено застарілу таблицю SQLite `ai_resolutions` (`InitSchema` виконує `DROP TABLE IF EXISTS ai_resolutions;`), прибрано legacy-міграції `migrateLegacyFolders` (`media_folder_path`/`media_sources`) та `hasLegacyCatalogHeader` у Sheets, замінено `legacy_grok_model` у тестах.
  - Видалено невикористовувані Wails RPC-методи (`SelectMediaFolder`, `OpenSheet`, `GetAIModels`, `SetAIModels`, `SearchTMDBCandidates`, `FixIndividual`) і регенеровано `frontend/wailsjs/` через `wails generate module`; прибрано мертвий імпорт `OpenSheet` із `main.js`.
  - Видалено сміттєвий `internal/web/movielist-app.exe` та архівні `ROUND25_HANDOFF.md` і `implementation_plan.md`; додано `frontend/package.json.md5` до `.gitignore`.
  - Актуалізовано `README.md`, `AGENTS.md`, `CHANGELOG.md` (`3.2.0`/`3.2.1`), `docs/architecture/{STORAGE_LIFECYCLE,WAILS_UI_CONTRACTS,RECOGNITION}.md`, `docs/operations/DEVELOPMENT.md` і `docs/agents/INDEX.md`.
- **Реліз `3.2.1` (`aa4bc03`, `7688eda`):**
  - Захист від хибного `movie → tv` (`SingleVideoFile`, `targetYear`), домінуючий `vote_count`, захист AI `select`, слот `ru-RU`, `countrySU`, фікс `compatible_candidates`, `manual_confirmed`, конвеєр перевірки в Редакторі (`✓`, `🔍`, `↑`/`↓`, автоперехід) та синхронізація редактора `settings.json`.
- **Реліз `3.2.0` (`5697325`, `a1519ca`, `988ba71`):**
  - `settings.json` + `.env`, Mistral AI, circuit breaker, строгий порядок Gemini, `BuildMode`/`log_level: "auto"`, об’єднана панель конфігурації, консолідація тестів.

## Current Focus (WIP)
- Актуалізація `README.md`/документації під `v3.2.1`, видалення `ai_resolutions` та очищення легасі (1+2+3+4) у робочому дереві (очікують перегляду та коміту користувачем).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`): `02/C-1` (ключ серіальної папки `movies.filename`), `03/M-3` (`score > 0.95` у `matchTitle`), `02/L-2` (`ProviderModels` у `models.ts`).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).

## Next Step
- Переглянути `git diff`, за бажанням виконати `git rm --cached frontend/package.json.md5` і закомітити зміни.
