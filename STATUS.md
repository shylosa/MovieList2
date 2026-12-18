# MovieList — Project Status

## Version / HEAD
- **Version:** `3.2.0` (`internal/version/VERSION`)
- **HEAD:** `988ba71` (`main`)
- **Date:** 2026-12-18

## Last Completed
- **Підготовка релізу `3.2.0` (у робочому дереві, без коміту):**
  - **Порядок моделей Gemini (`internal/ai/model_selection.go`, `internal/config/settings.go`):** прибрано пересортування `orderGeminiModelsForOperation`/`geminiModelTier`, яке ставило `gemini-3.7-flash` і `gemini-4-hydrogen` попереду `gemini-2.5-flash` (через `ThinkingBudget=0`) та перемішувало `-lite` для локалізації; тепер точний порядок із `settings.json` зберігається на всіх операціях, а warmup-фільтрація вимикає недоступні моделі без перестановки. Оновлено дефолт `ai_models.gemini` (`gemini-2.5-flash`, `gemini-3.5-flash`, `gemini-flash-latest`, `gemini-2.5-flash-lite`, `gemini-3.5-flash-lite`, `gemini-flash-lite-latest`).
  - **Спрощення папок у `settings.json` та `settings.example.json` (`internal/config/`, `app.go`, `app_folders.go`, `app_settings.go`):** серіалізуються лише `scan_folders` і `excluded_folders` (без `media_folder_path`/`media_sources`), дефолтні `github_*` порожні, додано автоміграцію legacy `media_folder_path`/`media_sources` → `scan_folders` при завантаженні та закомічуваний шаблон `settings.example.json`.
  - **`BuildMode`-залежний `log_level` і `build.ps1` (`internal/version/`, `internal/config/`, `build.ps1`):** `build.ps1` інжектить `version.BuildMode=release` і `version.GitCommit` через `-ldflags` (у `wails dev` і звичайних збірках лишається `dev`); `DefaultLogLevel()` повертає `"debug"` у `dev` і `"info"` у `release`; підтримано `"auto"`/`""` та ручні перевизначення (`debug`/`info`/`warn`/`error`).
  - **Консолідація кореневих тестів і версія `3.2.0`:** 37 кросплатформових `app_*_test.go` об’єднано у 4 файли (`app_scan_test.go`, `app_candidates_test.go`, `app_ai_test.go`, `app_config_test.go`) зі збереженням `app_pages_process_windows_test.go` і 100% тестових функцій (+2 нові тести); версію синхронізовано до `3.2.0`.
  - **Фікс розсинхрону підсвітки й курсора в редакторах `settings.json` / `.env` (`frontend/src/style.css`, `settings-json-editor.js`, `config-editor.js`):** усунуто зсув на 1 рядок при прокрутці донизу через колапс фінального `\n` у `<pre>` (`::after { content: '\200b'; }`), вирівняно `overflow: auto` і цілочисельний `line-height` між `<pre>` та `<textarea>`, додано синхронізацію скролу після `input` (`requestAnimationFrame`) і прозоре виділення без дублювання тексту.
- **Об’єднана панель «Конфігурація» (`988ba71`):** вкладки «Конфігурація» (`settings.json`) і «Ключі API» (`.env`) зі спільним бейджем стану.
- **Сиквели, двомовні назви, парсер і ручний підбір кандидатів (`078083e`..`988ba71`):** підтримка римських цифр, франшизних слів-зв’язок, двомовних назв `RU + EN`, апострофів, парсера `go-ptn`, єдиний розумний пошук кандидатів і фікс Groq `json_schema`.

## Current Focus (WIP)
- Релізні зміни `3.2.0` у робочому дереві (готові до перевірки та коміту користувачем).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`): `02/C-1` (ключ серіальної папки `movies.filename`), `03/M-3` (`score > 0.95` у `matchTitle`), `02/L-2` (`ProviderModels` у `models.ts`).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).
- Оновити історичні згадки Grok і `.env`/SQLite-налаштувань у `AGENTS.md` та `docs/` окремим doc-комітом.

## Next Step
- Перевірити `git diff` у робочому дереві, виконати коміт і збірку релізу `3.2.0` (`.\build.ps1`) за рішенням користувача.
