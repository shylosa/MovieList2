# MovieList — Project Status

## Version / HEAD
- **Version:** `3.1.2` (`internal/version/VERSION`)
- **HEAD:** `078083e` (`main`)
- **Date:** 2026-12-18

## Last Completed
- **Об’єднана панель «Конфігурація» (`frontend/src/main.js`, `settings-json-editor.js`, `config-editor.js`, `style.css`, у робочому дереві):**
  - Об’єднано пункти меню «Конфігурація (.env)» та «Налаштування (settings.json)» в один пункт «Конфігурація»; модальне вікно `settings.json` перенесено у першу вкладку «Конфігурація» з кнопкою «Зберегти» та валідацією JSON.
  - Другу вкладку перейменовано на «Ключі API» без зайвого опису; `#config-status` оформлено як бейдж, що відстежує стан збереження обох вкладок (`summarizeConfigStatus`).
- **Толерантність сиквелів, франшизних слів-зв’язок і римських цифр (`internal/tmdb/title_similarity.go`, `recognition_rank.go`, `search.go`, у робочому дереві):**
  - `canonicalizeSequelNumerals` узгоджує не-початкові римські цифри `II..X` ↔ `2..10` (`Rocky 2` ↔ `Rocky II`, `Star Wars 3` ↔ `Star Wars III`) без перетворення `"I"` та початкових токенів (`I, Robot`, `V for Vendetta`, `X-Men`, `X`).
  - `matchesWithoutFranchiseGlue` допускає опційні слова-зв’язки (`сага`/`часть`/`глава`/`эпизод`/`епізод`/`частина`/`saga`/`part`/`chapter`/`episode`) з одного боку за повного збігу ≥ 2 решти токенів (`Сумерки. Новолуние`/`Затмение`, `Зоряні війни 3: Помста ситхів`); прямі точні кандидати мають вищий ранг у `compare()`.
  - `matchesIgnoringSubtitledSequelMarker` ігнорує єдиний внутрішній маркер сиквела `2..10` лише за ≥ 3 спільних змістовних слів із підзаголовком (`Аватар-2 Путь воды` ↔ `Аватар: Путь воды`) та точного збігу року (або `targetYear == 0` без конкуруючого сиквела/оригіналу); голі сиквели й конфлікти чисел заблоковані в `matchSingleTitle` і покриті unit/E2E-тестами (`title_similarity_sequel_test.go`).
- **Виправлення системних прогалин авторозпізнавання за результатами скану 255 файлів (`internal/tmdb/`, у робочому дереві):**
  - **Двомовні назви `RU + EN` (`title_similarity.go`, `dual_title.go`, `recognition_rank.go`, `search.go`):** `bilingualTitleParts` виділяє кириличну й латинську половини (через `-`, `/`, `|` або єдину межу скриптів, включно зі стилізованим `SuperАлиби Alibi com` та однослівними англійськими назвами `Bloodshot`/`Extraction`, не розбиваючи абревіатури чи римські цифри); збіг за будь-якою половиною приймається без хибних `insufficient_title_evidence`.
  - **Апострофи й парсер (`title_similarity.go`, `parser.go`, `search.go`):** `foldEnglishApostrophes` узгоджує пропущені й розділені пробілом англійські апострофи (`hitman s` ↔ `hitman's`, `dont` ↔ `don't`, `youre` ↔ `you're` тощо) зі збереженням guard-ів коротких назв; `guardPTNTitleLine` захищає слово `"Line"` до року/технічних маркерів від `LiNE` у `go-ptn` (*On the Line* 2022); додано зняття нумерації списків (`01 - ...`), хвостів `-01`/`-02` (`Warehouse 13 -02`) і згортання точних повторів (`Dexter Dexter`).
  - **Транслітерація та фільтр `blocked_country_competitor` (`client.go`, `recognition_rank.go`, `file_recognition.go`, `recognition_ai.go`):** додано зворотні дієслівні закінчення `-las` → `-лась` і `-tes` → `-тесь`; RU-кандидати іншого року не блокують точні за роком не-RU збіги чи AI-ескалацію (`Blondinka` 2022 US vs 2023 RU), а при `year=0` із валідними не-RU / до-1992 кандидатами (`Женщины.avi`) вимкнено передчасне `production_country_ru` зі збереженням повної заборони автоприйняття RU-фільмів; +6 golden-кейсів і нові unit-тести (`scan_gaps_test.go`).
- **Єдиний розумний підбір кандидатів + виправлення Groq `json_schema` (у робочому дереві, без коміту):**
  - **Ручний пошук (`app.go`, `internal/tmdb/search.go`):** `parseManualCandidateInput` розбирає формати «Назва, рік» / «Назва (рік)» / «Назва рік» і standalone-рік (`"2008"` уточнює `parsed.CleanTitle` з `QueryYear=2008`, а збіг із назвою файла `"1917.mkv"` + `"1917"` шукає літеральну назву без фільтра року); при 0 хітах на явний запит запускається 3-рівневий AI-каскад (`Gemini` → `Groq` → `Mistral`).
  - **Спрощений UI картки та Groq observability (`frontend/src/main.js`, `internal/ai/`):** прибрано single-item кнопку «Виправити ШІ», додано пошук по Enter; fallback з `json_schema` у Groq отримує новий `api_request_id` і кешується по моделі на сесію.
- **Правки парсера назв і слов’янської транслітерації (`eae9e16`):**
  - Знято агресивне вирізання слова `"Web"` у `reLang`, додано `guardPTNTitleHyphens`, очищення студій озвучення, нормалізацію backtick та правила `-tsya`/`yi`/`ck` у транслітерації; 9 нових golden-кейсів.
- **Raw JSON-редактор `settings.json` у UI (`b939a00`) та фікси Groq/Mistral (`c42701a`, `776684c`, `0b4df7b`):**
  - `GetSettingsRaw()` / `SaveSettingsRaw()`, hot-reload безпечних полів; Groq Structured Outputs, десеріалізація Mistral, 3-рівневий каскад `Gemini` → `Groq` → `Mistral`.

## Current Focus (WIP)
- Правки авторозпізнавання `internal/tmdb/` (сиквели з підзаголовком, франшизні слова-зв’язки, римські/арабські цифри, двомовні назви, апострофи, парсер, дієслівний трансліт, `blocked_country_competitor`) + єдиний розумний підбір кандидатів у робочому дереві (без коміту).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`): `02/C-1` (ключ серіальної папки `movies.filename`), `03/M-3` (`score > 0.95` у `matchTitle`), `02/L-2` (`ProviderModels` у `models.ts`).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).
- Потрібно оновити історичні згадки Grok і `.env`/SQLite-налаштувань у `AGENTS.md` та `docs/` окремим doc-комітом.

## Next Step
- Перевірити diff у робочому дереві, за потреби виконати повторне контрольне сканування й коміт за рішенням користувача.
