# MovieList — Project Status

## Version / HEAD
- **Version:** `3.1.2` (`internal/version/VERSION`)
- **HEAD:** `b939a00` (`main`)
- **Date:** 2026-12-17

## Last Completed
- **Правки парсера назв і слов’янської транслітерації за підсумками 258-файлового скану (без коміту):**
  - **Парсер (`internal/tmdb/parser.go`, `internal/tmdb/search.go`):** знято агресивне вирізання окремого слова `"Web"` у `reLang` (залишено лише справжні релізні теги `WEB-DL`/`WEBRip`/`WEB-DLRip`/`WEB.DL`) і нормалізовано `WEB-DLRip` перед `go-ptn`; додано `guardPTNTitleHyphens` у `safePTNParse` для захисту дефісних назв (`The Change-Up`, `Shang-Chi...`, `The X-Files`) від group-regex `go-ptn`; додано хірургічне очищення студій озвучення (`LostFilm`, `CasStudio`, `NewStudio`, `AlexFilm`, `HDRezka`, `Jaskier`, `ColdFilm`, `BaibaKo`, `Kubik v Kube` / `Кубик в Кубе`, `ViruseProject`, `IdeaFilm`); нормалізовано backtick `` ` `` → `'`.
  - **Транслітерація (`internal/tmdb/client.go`, `internal/tmdb/title_similarity.go`):** додано `-tsya`/`-tsja` → `-тся`/`-ться` (`Prorvatsya v NBA`), середину слова `yi` → `ы` (`Ryitsari spravedlivosti`, зі збереженням фінального `-yi` → `-ий`), `ck` → `цк` (`Dyrackaya`) і нормалізацію backtick `` ` `` у `latinToCyrillic`/`manualReverseSpellings`/`normalizeForCompare` без спекулятивної вставки `ь` і зі збереженням захисту англійських назв.
  - **Офлайн-регресія (`internal/tmdb/testdata/golden_filenames.json`, `parser_test.go`, `translit_test.go`):** додано 9 нових golden-кейсів і unit-тестів; `go vet` та `go test -count=1 ./internal/tmdb/...` зелені.
- **Raw JSON-редактор `settings.json` у UI (`b939a00`):**
  - Backend (`internal/config/settings.go`, `internal/config/config.go`, `app_settings.go`): додано `GetSettingsRaw()` / `SaveSettingsRaw(content, revision)`, сувору валідацію JSON (синтаксис, кореневий об’єкт, типи полів, `log_level`, межі `BaseDir`), атомарне збереження через `SettingsStore`, миттєвий hot-reload безпечних полів (`log_level` + `utils.SetLogLevel`, `ai_models`, `media_folder_path`, `scan_folders`, `media_sources`, `excluded_folders`, `html_path`, `github_*`) і визначення `restartRequired` / `restartFields` при зміні `db_path`/`posters_dir` без розриву активної БД; регенеровано Wails bindings.
  - Frontend (`frontend/src/settings-json-editor.js`, `main.js`, `startup-notice.js`, `model-tables.js`, `style.css`): додано пункт «Налаштування (settings.json)» у меню налаштувань поруч із `.env`, модальний monospace-редактор з inline-помилками валідації, оновленням таблиць моделей/папок і спокійним інфо-банером про перезапуск; додано Go та frontend unit-тести.
- **Виправлення AI-шару Groq/Mistral за підсумками 258-файлового скану (`c42701a`):**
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
- Правки парсера та слов’янської транслітерації (`internal/tmdb/`) у робочому дереві (без коміту).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`):
  - `02/C-1` (п. 2): зміна ключа серіальної папки `movies.filename` потребує окремого дизайн-рішення та міграції БД.
  - `03/M-3` (п. 2): пріоритет `score > 0.95` над `containsTitleTokens` у `matchTitle` потребує офлайн A/B.
  - `02/L-2` (п. 1): відсутність `ProviderModels` у `frontend/wailsjs/go/models.ts` (обмеження Wails v2).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).
- Потрібно оновити історичні згадки Grok і `.env`/SQLite-налаштувань у `AGENTS.md` та `docs/` окремим doc-комітом.

## Next Step
- Перевірити diff правок парсера/транслітерації (`internal/tmdb/`) та виконати коміт за потреби.
