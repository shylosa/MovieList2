# MovieList 3.0.3. Stage 1 Logging & Observability

Дата перевірки 02.12.2026. Контрольна ревізія `6736d741db4b2a3a31016d7eed11b67561932d6e`. Офлайн-вердикт **PARTIAL**. Replay та адресне приймання пройшли. Повний Go suite має одне падіння, відтворене на контрольній ревізії. Production-приймання відкрите до нового журналу від користувача.

У базі `trace_id` файла закінчувався на TMDB, підсумок скану спирався на спільні лічильники клієнтів, а числовий TMDB ID і компоненти оцінки були рознесені між неповними подіями. Логер дописував JSONL без зони часу, версії схеми та межі процесу. AI не експонував usage, а аналіз вимагав ad hoc читача. Історичний trace `0eb7d966` визначив сценарій перевірки. Його кількості описують конкретний скан.

## Реалізація

| Пункт | Контракт |
| --- | --- |
| O1 | `session_id` розділяє процеси. `scan_id` і `operation_id` об’єднують роботу, `recognition_id` об’єднує парсинг, запити і persistence. `search_attempt_id` відповідає типовому пошуку однією мовою, `batch_id` пачці, `api_request_id` спостережуваному API-виклику. Історичний `trace_id` лишається в кожному контексті. `request_id` у пачці лишається ключем промпта. |
| O2 | `app_started` містить `version`. Спільні поля подій містять `git_commit`, `build_dirty`, `build_mode`, `log_schema_version=2`, `session_id`. Ревізія й стан дерева походять із Go VCS stamping. Відсутність записана як `"unknown"` та `null`. |
| O3 | `tmdb_search_started` містить запит, locale, роки й endpoint. DEBUG містить тип і ID, порядковий індекс, компоненти скорингу, поріг переможця, причини пропуску й вибору. У «Варіантах» збережено правила сортування за exact, роком, popularity, типом та ID. |
| O4 | `start_processing` відповідає запущеній одиниці. `recognition_completed` розрізняє рішення та результат persistence, містить parsed metadata, AI queue/reason, вибрану identity, snapshot запису за наявності й витрати TMDB. `scan_completed` окремо фіксує інвентар, план, початі та завершені одиниці, статус операції та фіналізацію каталогу, вітрини й `last_scan_at`. |
| O5 | `api_request_completed` рахує спроби TMDB на межі `http.Client.Do`, починаючи `attempt=1`. Категорії `search`, `details`, `alternative_titles`, `translations`, `find`, `images`, `posters`, `other`. Повтор після rate-limit wait з’являється лише за фактичного виклику Do. Логічні спроби рахуються окремо. |
| O6 | Gemini, Groq та Grok пишуть по одній події на виклик генерації з моделлю та usage. Склад і підсумок пачки записуються окремо. Singleton retry має власний `batch_id` і посилання `parent_batch_id`. AI usage належить запиту, а через членство пачка доступна в історії файла. |
| O7 | `manual_correction_completed` містить вид дії, попередню і нову typed identity та NeedsReview, результат збереження й ключ запису. Швидке підтвердження визначає попередній прапорець через guarded UPDATE. |
| O8 | JSONL лишається на slog. Новий час у UTC, нові тривалості в мілісекундах. Помилки й провайдерські payload обмежено структурованими полями. Шляхи та ключі каталогу псевдонімізовано SHA-256. Назви й запити потрібні для пояснення автоматичного рішення, тому журнал залишається локальним. |
| O9 | Відкладено. Діючий файл відкривається на допис і періодично синхронізується. Безпечна ротація спільного файла на Windows потребує перевіреного володіння між процесами або окремих файлів сесій і окремого рішення про retention. |
| O10 | `tools/analyze_logs.py` використовує стандартну бібліотеку Python. Обробляє схеми 1 і 2, аналізує скани та файл, зіставляє спостережувані записи і звіряє лічильники з подіями. |

Облікові значення з контекстів використовуються в діагностиці. Для генерації Gemini межа обліку проходить через `Models.GenerateContent` із чинними параметрами SDK. Для TMDB, Groq і Grok це виклик `http.Client.Do`. Внутрішні повтори й переадресації за цими межами окремо не вимірюються. Модельний каталог спостерігається на межі `RoundTrip`, включно з пагінацією. Прогрів і ручний виклик можуть поділити один запит через чинний singleflight. У поточному коді немає активного окремого inference для disambiguation.

У `recognition_completed` поля `tmdb_id`, `media_type` і `needs_review` описують вибір розпізнавання. Поля `saved_*` походять із читання після commit і можуть бути відсутні під час скасування або помилки читання. Merge-upsert може зберегти попередню identity, наприклад поверх placeholder. `ai_attempted` означає вхід у виклик розпізнавання AI. Реальні витрати видимі в подіях API. `valid_count` пачки розпізнавання рахує корельовані відповіді з непорожньою назвою. Придатність гіпотези і збереження перевіряються далі окремими подіями.

Gemini SDK декодує числові поля usage в `int32` і стирає різницю між відсутнім і явним нулем. Такі значення лишаються невідомими. Для Groq і Grok доступні числові поля беруться з JSON із перевіркою наявності, включно з явним нулем. Cached, reasoning, thinking і tool input мають окремі поля. Аналізатор рахує покриття per field. Підсумковий total бере тільки з відповіді провайдера.

## Приклад

Скорочена синтетична послідовність відображає join через `scan_id`, `batch_id` і `recognition_id`.

```jsonl
{"msg":"ai_batch_member","scan_id":"s1","batch_id":"b1","request_id":"recognition-0","member_recognition_id":"r1"}
{"msg":"api_request_completed","scan_id":"s1","batch_id":"b1","api_request_id":"a1","ai_operation":"recognition","provider":"gemini","model":"gemini-2.5-flash","category":"generation","http_status":200,"outcome":"success","duration_ms":8,"usage":{"input_tokens":11,"output_tokens":7,"thinking_tokens":3,"total_tokens":21}}
{"msg":"recognition_completed","scan_id":"s1","recognition_id":"r1","outcome":"ai_accepted","media_type":"movie","tmdb_id":83,"ai_reason":"tmdb_no_match","persistence":"committed","saved_media_type":"movie","saved_tmdb_id":83,"saved_needs_review":false}
```

Фрагмент JSON-звіту з тестової фікстури Groq показує повноту usage. У відповіді є нуль кешованих токенів, а total відсутній.

```json
{
  "http": {"tmdb.search": 2, "groq.generation": 1},
  "http_retries": {"tmdb.search": 1},
  "usage": {
    "input_tokens": {"sum": 10, "known": 1, "unknown": 0},
    "cached_input_tokens": {"sum": 0, "known": 1, "unknown": 0},
    "total_tokens": {"sum": null, "known": 0, "unknown": 1}
  }
}
```

Команди аналізу журналу, сценарій порівняння й вибір файла наведені в документації. [Development](../operations/DEVELOPMENT.md#аналіз-jsonl)

## Офлайн-перевірка

`python docs/reports/testdata/reverse-transliteration-live-ab/replay.py --compare-current` порівняв typed ID, NeedsReview, review_reason, чергу AI й порядок HTTP за кожним файлом. 26 файлів, 218 записаних відповідей, 0 зовнішніх запитів. Для A і робочого дерева однакові 4 правильні й 0 хибних без review, 1 правильний і 1 хибний із review, 20 unresolved, 20 у черзі AI, 191 HTTP. Harness читає фактичні рядки із тимчасової SQLite. Історичний експеримент B у цій команді окремо відтворив 223 HTTP.

`python docs/reports/testdata/reverse-transliteration-live-ab/replay.py --log-volume` вимірює ті самі дані в архіві контрольного HEAD і робочому дереві. INFO включає WARN і ERROR. DEBUG включає всі записані рівні. Розмір охоплює JSON та LF для кожного рядка. Recorder виконує TMDB-частину та синтетичне збереження unresolved, без AI-запитів, обгортки повного скану і полів startup-логера.

| Рівень | База, рядки / байти | Робоче дерево, рядки / байти |
| --- | ---: | ---: |
| INFO | 253 / 58 770 | 606 / 247 583 |
| DEBUG | 829 / 187 137 | 1 038 / 409 423 |

Обсяги корельованої діагностики в recorder зросли приблизно у 4,21 раза для INFO та 2,19 раза для DEBUG. Розмір між прогонами дещо змінюється через часові поля. Це вимірювання байтів, а тривалість сканування і накладні витрати нового логера потребують окремого тесту.

| Перевірка | Результат |
| --- | --- |
| `go test ./... -count=1` | Єдине падіння `TestPagesProcessTreeCancellation` у кореневому пакеті. Архів контрольної ревізії в тому самому середовищі відтворив `app_github_test.go:382: child process survived cancellation` в адресному прогоні. Усі інші пакети пройшли. |
| `go test ./... -run 'TestObservability\|TestStartupLogsVersion\|TestR6RescanReplaySameDB\|TestF1' -count=1` | Пройшло. Кореляція AI, TMDB та SQLite, скасування, помилка запису, ручна зміна typed identity, паралельні лічильники, retry, відсутні токени, редагування діагностики. |
| `go vet ./...` | Пройшло. |
| `go test . -run '^TestR10ASemanticRetryAB$/^provider_error$' -count=1 -v` | Пройшло. Один історичний `batch_save_success`, ті самі дві AI-спроби і 10 TMDB search. |
| `go test ./internal/ai -count=1` | Пройшло після уточнення коду причини для HTTP 429. |
| `go test ./internal/utils -run '^TestObservabilityParallelScopes$' -count=100` | Пройшло 100 повторів. |
| `python -B -m unittest discover -s tools -p test_analyze_logs.py` | 3 тести пройшли. Покрито стару й нову схеми, неповні записи, спільні AI-пачки, порівняння та розбіжності лічильників. |
| `quick_validate.py .agents/skills/movielist-log-analysis` | Пройшло. |
| `.\build.ps1 -WailsArguments @('-m','-nosyncgomod','-skipbindings','-o','movielist-stage1-verify.exe','-webview2','error')` | Пройшло. Артефакт `build/bin/movielist-stage1-verify.exe`; збірка компілювала Vite і Go. |
| `CGO_ENABLED=1 go test -race ./internal/utils -run TestObservability -count=1` | Зупинилося на компіляції через відсутність `gcc` у PATH. |

Перевірка build metadata виконана без запуску MovieList. `go build -tags dev` створив EXE із `vcs.revision=6736d741db4b2a3a31016d7eed11b67561932d6e` та `vcs.modified=true`. Wails v2.16.0 додає `-buildvcs=false` у спільній команді збірки для dev і production. У production EXE від Wails `go version -m` підтвердив відсутність VCS полів. Для таких збірок лог показує `git_commit="unknown"` та `build_dirty=null`. Режим збірки доступний за build tag.

R10A у попередньому повному прогоні виявив зайвий `batch_save_success` у діагностиці запису після помилки провайдера. Цей шлях зберіг початковий прямий виклик транзакції. Його нові докази збереження фіксують `recognition_saved` і `recognition_completed`. Адресний сценарій та наступний повний прогін підтвердили виправлення зі старими assertions. Підсумкові адресні перевірки також охопили уточнену класифікацію HTTP 429 й звірку лічильників скану з подіями та HTTP-транспортом.

`git diff --check` пройшов. Файли перевірені на UTF-8 без BOM і LF. HEAD лишився на контрольній ревізії.

Точки входу й реалізація. [Координатор розпізнавання](../../recognition_coordinator.go), [підсумки одиниць](../../app_scan_observability.go), [ручні зміни](../../app_manual_observability.go), [TMDB](../../internal/tmdb/search.go), [AI](../../internal/ai/observability.go), [slog](../../internal/utils/logger.go), [аналізатор](../../tools/analyze_logs.py)

## Stage 1.1 Observability Finalization

Базова ревізія `d0ee4c734d46aff07769a7a23ff9557e9dc592b6`, MovieList 3.0.3. Офлайн-вердикт **ACCEPT** за критеріями F1–F3. Production-приймання потребує нового журналу реального сканування від користувача.

| Пункт | Рішення та межі |
| --- | --- |
| F1 | Wails v2.16.0 вимикає Go VCS stamping. Wrapper після синхронізації версії читає повний SHA `HEAD` і porcelain status та додає пару через `-ldflags` у dev і production. Порожній Git status дає `false`; staged, unstaged та неігноровані untracked зміни дають `true`. SHA dirty-збірки ідентифікує базовий коміт. Поточні linker flags передаються разом із метаданими. За відсутньої або невалідної пари використовується Go VCS stamping, за його відсутності записуються `"unknown"` і `null`. Для автоматичних перебудов Wails dev знімок Git належить запуску wrapper. |
| F2 | Схеми 1 і 2 зіставляють legacy `recognition_saved` і committed `saved_*` за SHA-256 ключа каталогу після нормалізації роздільників. Зіставляються тип і ID, а також доступні з обох боків поля review. Списки виділяють односторонні, неоднозначні ключі та пари без підтвердженого snapshot. Це видимий склад записів, для яких журнал має дані. Фізичний інвентар і точність потребують незалежних доказів. |
| F3 | `manual_correction_scopes` групує підтвердження, заміни, призначення та невдалі або невідомі результати за сесією і scope. Групи містять межі рядків і час першої та останньої події. Час сам по собі не визначає належність до скану. `prior_recognition` потребує однозначного ключа в тій самій сесії, попереднього committed snapshot, узгодженого часу й збігу старої typed identity. Відомий конфлікт NeedsReview або проміжний потенційний запис для того самого ключа блокує зіставлення. Збіг описує послідовність спостережень. Legacy-події без старого ID або ключа лишаються з обмеженою атрибуцією. |

У міжсхемній тестовій парі зареєстрований `disk_total` змінився з 9 на 10. Тривалості 125 і 700 мс показані зі статусом `not_comparable` без дельти. У legacy звіт може передувати `finalizeScan`, а схема 2 фіксує фіналізацію до підсумку. `processed_total` описує запланований обсяг legacy, `recognition_completed` рахує термінальні події. Legacy `needs_review` поєднував unresolved із підозрілими записами каталогу, а `saved_needs_review` обмежений snapshots скану. Global legacy API counters, scoped HTTP, рішення розпізнавання, підсумки persistence та AI usage не мають міжсхемної дельти.

У тій самій парі один ключ є лише в legacy. Спільний ключ показує committed зміну `tv:42 → movie:42` і `NeedsReview: true → false`. Відсутній legacy `review_reason` окремо позначено як прогалину, а `http_delta` має значення `null`. Зміна типу при однаковому ID зафіксована як відмінність каталогу. Команда для двох журналів наведена в [Development](../operations/DEVELOPMENT.md#аналіз-jsonl).

### Перевірки Stage 1.1

| Перевірка | Результат |
| --- | --- |
| `python -B -m unittest discover -s tools -p test_analyze_logs.py` | 8 тестів пройшли. Охоплено 1→1, 2→2, 1↔2, відсутні поля й snapshots, дубльовані ключі й ID одиниць, різний склад ключів, сесії та скани, ручні події між сканами, CLI з одним або двома файлами й SHA-256 фільтр. |
| `powershell -NoProfile -File tools/test_build_metadata.ps1` | Пройшло. Підміна межі виклику перевірила clean, dirty, недоступний Git, помилку status зі stderr та збереження обох форм `-ldflags` і решти аргументів. Окремий Wails `-dryrun` із відсутнім `GIT_DIR` пройшов зі стороннім linker flag, без Git metadata. |
| `go test ./... -run 'TestObservability\|TestStartupLogsVersion\|TestR6RescanReplaySameDB\|TestF1' -count=1` | Пройшло. Додано регресію для clean/dirty, пріоритету валідної пари, fallback і відсутніх metadata. Повний Go suite та race detector не повторювалися. Історичне падіння `TestPagesProcessTreeCancellation` описане вище. |
| `go vet ./...` і `quick_validate.py .agents/skills/movielist-log-analysis` | Пройшли. |
| `python docs/reports/testdata/reverse-transliteration-live-ab/replay.py --compare-current` | Пройшло без змін assertions. 26 файлів, 218 записаних відповідей, 191 TMDB HTTP у базовому A і робочому дереві, 0 зовнішніх запитів. Збіглися typed identity, NeedsReview, review_reason, AI queue та порядок HTTP за кожним файлом. Історичний B окремо відтворив 223 HTTP. |
| `go build -tags dev` із Go VCS stamping і повтор із `-buildvcs=false` | Ізольований старт видав повний SHA й `true` для звичайної Go-збірки та `"unknown"` і `null` без stamping. |
| Wails dev через `build.ps1 -Dev` | В ізольованій копії проєкту, з локальними статичними assets і вимкненим Vite watcher, dev EXE записав SHA й `true` до JSONL. `go version -m` підтвердив build tags `dev,devtools` і переданий `-buildid`. Wails залишив watcher після контрольованого ненульового виходу програми, тому процес watcher завершено вручну. |
| Wails production через `build.ps1` | Wails 2.16.0, Go 1.27.1, Node 24.19.0. Компіляція Vite і Go пройшла. Вихідні `-w -s -H windowsgui`, тестовий `-buildid`, SHA і `linkedDirty=true` підтверджено через `go version -m`. Production EXE на ізольованій копії записав SHA, `build_dirty=true` і `build_mode=production` до JSONL. |

Команда production-збірки:

```powershell
.\build.ps1 -WailsArguments @('-m','-nosyncgomod','-skipbindings','-o','movielist-stage1.1-verify.exe','-webview2','error','-ldflags','-buildid=movielist-stage1.1')
```

Артефакт `build/bin/movielist-stage1.1-verify.exe`. SHA-256 `415c688a2d96c24a7fa8608fb7ffe54547d63d099c92db658c22159abe7f3b58`. Початковий production build зупинився через відмову доступу до стандартного Go-кешу. Повтор із тимчасовим доступним `GOCACHE` пройшов із вимкненими завантаженнями Go і npm. Runtime-проби ізолювали каталоги та навмисно завершувалися на `config_load_failed` через `DB_PATH` поза base directory. Це перевірило JSONL до доступу до SQLite, WebView2 та API.

`git diff --check` пройшов. Змінені текстові файли мають UTF-8 без BOM і LF. HEAD залишився на `d0ee4c734d46aff07769a7a23ff9557e9dc592b6`.

## Перевірка збірки 3.0.4

02.12.2026. Контрольна ревізія `5ad7cd12c0ae3b13ece787cf772ab29678e76479`, початкове робоче дерево чисте. **ACCEPT** для синхронізації версії та production-збірки Windows amd64. Оновлено `internal/version/VERSION`, CHANGELOG і roadmap. Функціональна логіка застосунку залишилася без змін.

| Перевірка | Результат |
| --- | --- |
| `node scripts/sync-version.mjs` | Синхронізовано Wails, npm manifest і lockfile та HTML. Після збірки підтверджено `3.0.4` в обох полях версії lockfile, вихідному та зібраному HTML. Wails оновив `frontend/package.json.md5`, хеш збігається з MD5 manifest. |
| `go test ./internal/version` | Пройшло. |
| `npm --prefix frontend test` | Пройшли frontend suite і тести синхронізації версії. |
| `.\build.ps1 -WailsArguments @('-nosyncgomod')` | Пройшли генерація Wails bindings, Vite і компіляція Go. Go `1.27.1`, Wails `2.16.0`, Node `24.19.0`, npm `11.17.0`. Використано наявний тимчасовий Go-кеш, завантаження залежностей Go і npm вимкнено. |
| Windows-метадані та `go version -m` | `FileVersion` і `ProductVersion` дорівнюють `3.0.4`. У параметрах Go збірки підтверджено тег `production`, контрольний SHA й `linkedDirty=true`. |
| `git diff --check` | Пройшло. HEAD залишився на контрольній ревізії. |

Артефакт `build/bin/movielist-app.exe`. SHA-256 `b5a365e3a34345b6ed7a7e1fa74678b1fe1c2b3c3c0dd1f3412c4e80f422db2c`.

EXE не запускали. Повний Go suite та офлайн replay етапів не повторювали. Production-приймання Stage 1 відкрите до нового журналу реального сканування.

## Stage 1.2. Звірка лічильників

02.12.2026, контрольна ревізія `29793ef74e758f6b5b0b28dee4f11cd106a9209a`. `Scan.report()` порівнював `recognition.started` з HTTP-подіями і пропускав звірку логічних пошуків одиниці. Тепер `api_request_completed` звіряється за ідентифікаторами запитів без спільних AI-пачок, `tmdb.logical_search` за унікальними `tmdb_search_started` з відповідним `recognition_id`, а `recognition.started` за `start_processing`. Для трьох категорій є окремі коди розбіжностей. Go-емітери лишилися без змін.

Контрольний скан `d0721c0d-deef-4861-9ed1-19b8fce60c3f` у локальному dev-журналі, рядки 7–3442, містить 102 старти, 102 завершення й 102 committed snapshots. Після виправлення кількість `unit_request_count_mismatch` змінилася зі 102 до 0. Звірено 278 логічних пошуків, 278 TMDB HTTP search, 124 details, 129 alternative titles та 6 Gemini generation. Загальні лічильники збігалися до й після зміни. Аналізатор після виправлення повернув порожні `anomalies` та `counter_differences` в межах цього скану.

Локальний журнал production-запуску, рядок 2, містить `version=3.0.4`, `build_mode=production`, `git_commit=5ad7cd12c0ae3b13ece787cf772ab29678e76479` і `build_dirty=true`. Наявний `build/bin/movielist-app.exe` має той самий SHA-256, що й зафіксована вище збірка штатним wrapper. `go version -m` підтвердив тег `production` і ту саму пару linker metadata. Використано наявні докази запуску та збірки, повторний запуск і скан не виконувалися. Контрольний скан та production startup належать до різних запусків.

`python -B -m unittest discover -s tools -p test_analyze_logs.py` пройшов усі 9 тестів. Регресія охоплює правильні лічильники, справжній розбіг HTTP, логічного пошуку й lifecycle, підмішаний запит спільної AI-пачки та хибний тип значення. `powershell -NoProfile -File tools/test_build_metadata.ps1` пройшов.

**ACCEPT для виправлення аналізатора.** Остаточне production-приймання Stage 1 очікує підтвердження користувача.

## Підсумкове приймання Stage 1

**ACCEPT, 02.12.2026.** Користувач прийняв сукупність доказів Stage 1, Stage 1.1 та Stage 1.2. Проміжні вердикти вище відображають стан перевірок на відповідних етапах. Ротація журналів залишається відкладеною. Обмеження race detector у цьому середовищі, доступності usage metadata в SDK та спостереження внутрішніх HTTP-повторів зберігаються.
