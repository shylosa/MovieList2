# MovieList — Project Status

## Version / HEAD
- **Version:** `3.1.2` (`internal/version/VERSION`)
- **HEAD:** `776684c` (`main`)
- **Date:** 2026-12-17

## Last Completed
- **Виправлення AI-шару Groq/Mistral за підсумками 258-файлового скану (`internal/ai`, без коміту):**
  - **Groq Structured Outputs + нормалізація:** додано `response_format` (`json_schema`, `strict: true`, обгортка `{"results":[...]}` з розпакуванням) для сумісних моделей (`openai/gpt-oss-*`, `meta-llama/llama-4-*`, `moonshotai/kimi-k2*`) із чистим fallback на повтор без `response_format` при HTTP 400; уточнено `recognitionPrompt` (`recognition-v2.3`); у `recognition_response.go` додано хірургічну нормалізацію `"identity"` → `"candidate"` для `action="select"` та однозначних shorthand-об’єктів (`"select"`, `"propose"`, `"reject_all"`, `"abstain"`) зі збереженням whitelist/`StrictTV`/conflict-інваріантів.
  - **Mistral HTTP 200 десеріалізація, спостережуваність і timeout:** `chatMessageContent.UnmarshalJSON` тепер підтримує `string`, `null` і масив content-частин Mistral (пропускає `thinking`/`reasoning`, склеює `text`/`output_text`); при HTTP 200 parse/empty-помилках логуються безпечні структурні поля (`parse_error`, `response_bytes`, `top_level_keys`, `finish_reason`, `content_shape`) + обмежений санітизований `DEBUG`-сніпет; `computeAttemptTimeout("technical_slots", N)` піднято до бази `20s` (стеля `25s`, із clamp до `BatchTimeout`).
- **`settings.json` як єдине джерело нечутливих налаштувань (`776684c`):**
  - Розділено межі відповідальності: `.env` зберігає лише API-ключі й налаштування Google Sheets (`GOOGLE_SHEET_URL`, `GOOGLE_SHEET_WORKSHEET_NAME`; `credentials.json` поруч із EXE); `settings.json` зберігає всі інші нечутливі налаштування (рівень логів, шляхи, папки сканування/виключення, каскади моделей ШІ для `gemini`/`groq`/`mistral`, параметри GitHub Pages); SQLite (`app_state`) зберігає лише стан сканування (`last_scan_at`) без міграції чи налаштувань.
  - Спільний helper `BaseFilePath` тримає `.env` і `settings.json` в одній директорії (поруч із EXE в production, корінь проєкту у `wails dev`); додано `settings.json` і `settings.json.bak` до `.gitignore`.
  - Додано потокобезпечний `SettingsStore` з атомарним записом (temp + `os.Rename`), ігноруванням невідомих JSON-полів і чистими cold-start defaults без `gemini-2.0-flash` та з >= 2 моделями для Groq і Mistral.
  - Додано автоматичне відновлення пошкодженого `settings.json` у `settings.json.bak` із `WARN`-логом, методом `GetStartupNotice()` (регенеровано Wails bindings) і спокійним інфо-банером із кнопкою закриття у [startup-notice.js](frontend/src/startup-notice.js).
- **Заміна провайдера xAI Grok на Mistral AI (`0b4df7b`):**
  - Трирівневий каскад `Gemini` → `Groq` → `Mistral`, каталог `GetMistralModelCatalog` і колонка `Mistral AI` у [model-tables.js](frontend/src/model-tables.js).

## Current Focus (WIP)
- Стабілізація AI-шару Groq/Mistral у `internal/ai` (у робочому дереві, без коміту); окремий наступний крок — правки парсера/транслітерації (`internal/tmdb/`).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`):
  - `02/C-1` (п. 2): зміна ключа серіальної папки `movies.filename` потребує окремого дизайн-рішення та міграції БД.
  - `03/M-3` (п. 2): пріоритет `score > 0.95` над `containsTitleTokens` у `matchTitle` потребує офлайн A/B.
  - `02/L-2` (п. 1): відсутність `ProviderModels` у `frontend/wailsjs/go/models.ts` (обмеження Wails v2).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).
- Потрібно оновити історичні згадки Grok і `.env`/SQLite-налаштувань у `AGENTS.md` та `docs/` окремим doc-комітом.

## Next Step
- Переглянути diff у `internal/ai`, перевірити в повторному реальному скані та перейти до окремої задачі парсера/транслітерації (`internal/tmdb/`).
