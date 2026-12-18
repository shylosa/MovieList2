# Локальна розробка й перевірка

Виконуйте команди з кореня Git-репозиторію. Вимоги поточного checkout беріть із [go.mod](../../go.mod) та [frontend/package.json](../../frontend/package.json). Зафіксовано Go `1.27.1`, Wails module `v2.16.0`, Node `^20.19.0 || >=22.12.0`, npm і Vite `^8.3.3`. Для Wails CLI використовуйте версію модуля. Зниження Go в go.mod потребує явного погодження. Ці значення описують manifests. Для діагностики фактично встановлених інструментів див. [movielist-build](../../.agents/skills/movielist-build/SKILL.md).

```powershell
go version
node --version
npm --version
Get-Command wails
go install github.com/wailsapp/wails/v2/cmd/wails@v2.16.0
.\build.ps1 -Dev
.\build.ps1
```

Виконуйте install лише для підготовки інструментів. `-Dev` запускає Wails та dev server. Production wrapper викликає `wails build`, який використовує npm-команди з `wails.json`. Вихідний EXE — `build/bin/movielist-app.exe`. Clean/rebuild і діагностика сумісності описані в скілі. [build.ps1](../../build.ps1), [wails.json](../../wails.json), [movielist-build](../../.agents/skills/movielist-build/SKILL.md)

Після синхронізації версії wrapper читає повний SHA `HEAD` і Git porcelain status та додає їх через `-ldflags` Wails. `build_dirty=true` означає staged, unstaged або неігноровані untracked зміни у знімку дерева перед передачею керування Wails. `false` означає порожній статус. SHA описує базовий коміт. Для ідентифікації конкретного EXE з dirty-дерева використовуйте також SHA-256 самого EXE. Звичайна Go-збірка використовує вбудовані Go VCS metadata. За відсутності достовірної пари лог містить `git_commit="unknown"` і `build_dirty=null`. Автоматична перебудова під час `wails dev` повторно використовує прапорці поточного запуску wrapper. Для нового знімка Git перезапустіть wrapper.

## Версія та генеровані файли

- Єдине редаговане джерело версії — [VERSION](../../internal/version/VERSION). `internal/version` вбудовує його в EXE. Wails title, `GetAppVersion`, `app_started`, About і нові вітрини читають цю версію. Runtime `.env` не має version override. [version.go](../../internal/version/version.go), [main.go](../../main.go), [app.go](../../app.go#L252), [generator.go](../../internal/web/generator.go)
- Wrapper синхронізує `wails.json` → `info.productVersion`, version-поля у `frontend/package.json` та `frontend/package-lock.json`, і `<title>` у `frontend/index.html` перед Wails. npm `prebuild` та `predev` викликають цей самий скрипт. Він приймає `major.minor.patch` з компонентами 0–65535 і без зайвих початкових нулів. `npm --prefix frontend test` тестує sync у тимчасовій директорії. [sync-version.mjs](../../scripts/sync-version.mjs), [sync-version.test.mjs](../../scripts/sync-version.test.mjs)
- `frontend/wailsjs` — згенеровані tracked bindings, `frontend/dist` і `build/bin` — ігноровані результати збірки. GitHub Pages Sync генерує `index.html` у корені тимчасового клону цільової гілки. [main.go](../../main.go), [.gitignore](../../.gitignore), [WAILS_UI_CONTRACTS.md](../architecture/WAILS_UI_CONTRACTS.md)

## Налаштування, логи й експорт

- Внутрішні файли прив’язані до `Config.BaseDir`: каталог фактичного EXE у звичайній збірці та CWD у Wails dev за доступної робочої директорії. `db_path`, `html_path` і `posters_dir` (у `settings.json`) мають належати цій базі. Посилання на нові локальні постери відносні, зовнішні джерела зберігають свої шляхи. [config.go](../../internal/config/config.go), [internal_paths.go](../../internal/config/internal_paths.go), [Докази переносності](../reports/PORTABLE_PATHS_3_0_2.md)
- [Шаблон .env](../../.env.example) і [шаблон settings.json](../../settings.example.json) розділяють секрети й нечутливі параметри. `.env` (`Config.EnvPath`) зберігає лише API-ключі (`TMDB_API_KEY`, `GEMINI_API_KEY`, `GROQ_API_KEY`, `MISTRAL_API_KEY`) та параметри Google Sheets (`GOOGLE_SHEET_URL`, `GOOGLE_SHEET_WORKSHEET_NAME`); зміни `.env` застосовуються після перезапуску. Усі інші параметри (`log_level`, шляхи, `scan_folders`, `excluded_folders`, `ai_models`, `github_*`) зберігаються у `settings.json` (`Config.SettingsPath`). `GetSettingsRaw`/`SaveSettingsRaw` і `GetEnvConfig`/`SaveEnvConfig` перевіряють SHA-256 revision, валідують синтаксис і записують атомарно (temp/sync/rename); безпечні поля `settings.json` застосовуються одразу (hot-apply), зміна `db_path` або `posters_dir` вимагає перезапуску. [config.go](../../internal/config/config.go), [settings.go](../../internal/config/settings.go), [app_settings.go](../../app_settings.go), [app_env.go](../../app_env.go), [app_config_test.go](../../app_config_test.go)
- `log_level` у `settings.json` підтримує `auto` (`debug` у dev-збірці, `info` у release-збірці) та явні `debug`, `info`, `warn`, `error`. Невідоме значення дає `info`. Logger і Wails `OpenLogs` використовують `logs` від тієї самої `Config.BaseDir`. Журнал `app.jsonl` дописується між запусками. Якщо базу неможливо визначити, `main` завершується до ініціалізації логера. [main.go](../../main.go), [logger.go](../../internal/utils/logger.go), [movielist-log-analysis](../../.agents/skills/movielist-log-analysis/SKILL.md)
- Локальна вітрина використовує `html_path` (типово `local_index.html`) й локальні постери, мобільна використовує CDN. `SyncToCloud` потребує налаштованого `GOOGLE_SHEET_URL` і `credentials.json` із базового каталогу. GitHub Pages використовує `github_url`, `github_pages_branch`, `github_page_url` із `settings.json`, системний Git та його налаштування доступу. Кнопки експорту запускають ці дії явно. [generator.go](../../internal/web/generator.go), [sheets.go](../../internal/sheets/sheets.go#L24), [app_github.go](../../app_github.go)

## Аналіз JSONL

Запускайте з кореня репозиторію з Python 3.10 або новішим. Python потрібен тільки для локальної діагностики.

```powershell
python tools/analyze_logs.py logs/app.jsonl
python tools/analyze_logs.py logs/app.jsonl --scan-id ID --format json
python tools/analyze_logs.py logs/app.jsonl --file 'source:example/Film.mkv'
python tools/analyze_logs.py before.jsonl after.jsonl
python tools/analyze_logs.py logs/app.jsonl --scan-id BEFORE --compare-scan-id AFTER
```

За замовчуванням звіт вибирає останній `scan_completed` і показує його фактичний статус. Для урваного скану вкажіть `--scan-id`. `--file` приймає точний ключ `movies.filename` або SHA-256 із `file_key`. Для хешу зворотні скісні риски нормалізуються до прямих. Хеш позначає той самий ключ у порівнюваних логах. Зміна джерела або ключа може зробити запис непорівнюваним.

INFO містить лічильники і статуси. DEBUG додає оцінки кандидатів. У схемі 2 час UTC, тривалості нових подій у `duration_ms`. Схема 1 має часткову кореляцію й локальний час без відступу від UTC. Лічильники попередньої схеми відображаються окремо з їхніми обмеженнями. За пошкоджених рядків або відсутніх подій довіряйте перевіреним даним у межах їхнього покриття.

`scan_id` відрізняє скан від ручних операцій, `recognition_id` позначає одиницю розпізнавання. `search_attempt_id` об’єднує один логічний запит із locale і типом, його HTTP-спроби та оцінку кандидатів. `api_request_id` ідентифікує окремий спостережуваний виклик. `ai_batch_member` пов’язує пачку з одиницями без розподілу вартості провайдера між файлами. API usage має окремі відомі поля. Відсутні або нерозрізнювані значення позначені як невідомі. [Контракти, межі й приклади](../reports/OBSERVABILITY_IMPROVEMENT.md)

Для різних схем `comparison.status` позначає часткові докази. `comparison.comparable` повідомляє, чи є хоча б одна пара придатних збережених identity. `file_keys` показує однозначні спільні, односторонні, неоднозначні ключі та пари без підтвердженого snapshot. Порівнюються `(media_type, tmdb_id)` після commit і доступні поля review. Показана зміна identity описує каталог. Для висновку про точність потрібен незалежний oracle.

Між схемами доступна дельта зареєстрованого `disk_total`, коли є обидва значення. Рівність лічильника не доводить рівності інвентарю. Обидві тривалості показано в мілісекундах, але їхні межі відрізняються. Лічильники обробки, review, результатів розпізнавання, збереження, API та AI usage мають міжсхемний статус `not_comparable`. `unknown` позначає відсутність значення в сумісній метриці. Для схеми 2 дельта HTTP доступна за завершених сканів зі збігом спостережуваних ключів і `disk_total` та звіреними лічильниками запитів.

`manual_corrections` містить події з явними `scope`, `session_id`, номером рядка і результатом. `manual_correction_scopes` групує їх за сесією та належністю до скану, з часовими межами спостережуваних подій і лічильниками результатів. Позасканові корекції залишаються окремими навіть у часовому вікні скану. `prior_recognition` показує зіставлення з попереднім однозначним збереженим записом у тій самій сесії за ключем, порядком рядків, часом та збігом попередньої typed identity. Це свідчення послідовності подій. Для legacy частина результатів може залишитися `unknown`. `--file` фільтрує історію файла й ручні події, а явний `--scan-id` обмежує сканову частину історії. Порівняння двох сканів охоплює їхні спостережувані записи.

`localization.selected_scan` і `localization.other_operations` рахують результати по полях за `localization_result`. Враховується стан збереження. Технічні AI-запити та статуси HTTP залишаються в метриках API. Значення `null` для скану означає відсутність підсумкових подій Stage 8. За `--file` рішення іншого запису не потрапляє в історію файла навіть зі спільної пачки.

Назви та запити можуть розкрити склад каталогу. Перед поширенням витягів застосовуйте редагування приватних даних і не додавайте журнали до Git. Для схеми 1 також перевіряйте сирі помилки та шляхи.

## Контрольоване A/B-порівняння

1. Зафіксуйте вихідний HEAD (A), одну зміну (B), однакові входи й детерміновані відповіді, наприклад через fake transport. Для identity задайте незалежний oracle очікуваних `(тип, TMDB ID)` або unresolved.
2. Проведіть A і B через той самий штатний entry point. Зафіксуйте правильні, хибні, unresolved і review-результати, послідовність та кількість HTTP-спроб за класами. За потреби перевірте запис, rollback, cancellation і конкуренцію. Міряйте пов’язані витрати, включно з AI-запитами.
3. Зафіксуйте у звіті команди, фікстури або спосіб відтворення, дельти, обмеження та рішення ACCEPT / PARTIAL / REJECT. Повернення відхиленої поведінки потребує нових доказів. Живі перевірки потребують окремого дозволу. [Приклади](../reports/RECOGNITION_REFACTOR_EXPERIMENTS.md)

## Вибір перевірки

| Зміна | Пропорційна перевірка |
| --- | --- |
| Лише документація | `git status --short`, diff/stat, `git diff --check`, відносні посилання, символи, UTF-8 без BOM, LF, відсутність секретів. Для змінених Skills використайте доступний `quick_validate.py` зі `skill-creator`, для конфігурацій reviewer перевірте парсинг TOML. |
| Go | `gofmt` для змінених Go-файлів, адресні `go test`/`go vet`; для shared contracts — `go test ./...` і `go vet ./...`. Якщо змінено Bridge, перевірити frontend. |
| Frontend | `npm --prefix frontend test` для JS, `npm --prefix frontend run build` для Vite, ручний Wails-сценарій за потреби. npm build запускає sync metadata. |
| Версія або інструменти | Для версії `go test ./internal/version`, `npm --prefix frontend test` і `.\build.ps1`. Для залежностей, CLI і розширеного набору див. скіли. |

[movielist-verify](../../.agents/skills/movielist-verify/SKILL.md), [movielist-build](../../.agents/skills/movielist-build/SKILL.md), [movielist-docs](../../.agents/skills/movielist-docs/SKILL.md)

Go suite має локальні fake transports/servers, тимчасові БД та підміни диска й подій. Для інтеграційних тестів GitHub Pages потрібен системний Git у PATH. Тести створюють тимчасові bare-репозиторії та дозволяють лише файловий транспорт. JS suite перевіряє модулі та sync-version через Node. Для живих запитів і локальної БД є окремі опт-іни, які слід залишати невстановленими в звичайних прогонах. [app_config_test.go](../../app_config_test.go), [app_ai_test.go](../../app_ai_test.go), [app_scan_test.go](../../app_scan_test.go), [gemini_test.go](../../internal/ai/gemini_test.go), [frontend/package.json](../../frontend/package.json)

Для зміни поведінки покрийте регресію. У звичайному прогоні залишайте `MOVIELIST_LIVE_*` та інші опт-іни реальних даних невстановленими.

Перевірки, які компілюють root package, потребують згенерованих assets у `frontend/dist`, бо `main.go` вбудовує цей каталог. У чистому clone, коли завдання потребує цих перевірок, підготуйте frontend через `npm --prefix frontend ci` та `npm --prefix frontend run build`. Враховуйте, що build запускає sync версії. [main.go](../../main.go#L18), [.gitignore](../../.gitignore), [frontend/package.json](../../frontend/package.json)

| Opt-in | Ефект |
| --- | --- |
| `MOVIELIST_LIVE_TMDB=1` | Реальні запити на окремих TMDB fixtures. [app_scan_test.go](../../app_scan_test.go) |
| `MOVIELIST_LIVE_GROQ=1` | Реальний каталог моделей. [app_ai_test.go](../../app_ai_test.go) |
| `MOVIELIST_LIVE_GROQ_INFERENCE=1` | Реальне синтетичне розпізнавання й переклад, витрата квоти. `MOVIELIST_LIVE_GROQ_MODELS` задає список для recognition. [groq_live_test.go](../../internal/ai/groq_live_test.go) |
| `MOVIELIST_CLEANUP_MODELS_DB` | Окремий опт-ін із шляхом до БД/конфігурації, який може змінити збережений вибір Gemini. Застосовуйте лише до явно погодженого каталогу. [app_scan_test.go](../../app_scan_test.go) |

У діагностиці використовуйте `slog` і trace ID, обмежуйте частоту IPC-подій і маскуйте сирі payload, промпти, dotenv parser errors та приватні значення Git. Для production-приймання зафіксуйте конкретний ручний Wails-сценарій або новий лог відповідного запуску, наданий користувачем. Прогін синтетичних фікстур підтверджує тільки перевірені сценарії. [DESIGN_CHECKLIST.md](../../DESIGN_CHECKLIST.md), [movielist-verify](../../.agents/skills/movielist-verify/SKILL.md)
