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
