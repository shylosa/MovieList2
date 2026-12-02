# MovieList2 — оптимізація harness

**ACCEPT за критеріями docs-only.** Дата 02.12.2026. Контрольна ревізія MovieList 3.0.3 — `4901e38b2aa389f1b819d670465464adf5f51f86`, `main`. До початку робоче дерево й Git index були чисті.

## Аудит і рішення

Звірено глобальний і проєктний `AGENTS.md`, індекс, архітектурні довідки, `DEVELOPMENT.md`, п’ять Skills і три файли конфігурації двох reviewer-ролей. Фактичний стан звірено за релевантними entry points, manifests і наявними тестами. Історію відкривали вибірково для переносності, F1 та рішень з розпізнавання.

| Знахідка | Рішення |
| --- | --- |
| Загальні правила мови, Git, обсягу задачі та доказовості повторювалися в кількох місцях. | У [AGENTS.md](../../AGENTS.md) залишено короткий самодостатній контракт, зокрема межі каталогу, typed identity, AI → TMDB, `NeedsReview`, заборону кешів, локалізацію й Repair, SQLite, portability, cancel-before-wait, Wails і production-приймання. `.cursorrules` зберігає правила, специфічні для Cursor. |
| Детальні вимоги повторювалися в root, архітектурі та reviewer-інструкціях. | Деталі маршрутизовано до [розпізнавання](../architecture/RECOGNITION.md), [сховища та lifecycle](../architecture/STORAGE_LIFECYCLE.md), [Wails](../architecture/WAILS_UI_CONTRACTS.md) і [операцій](../operations/DEVELOPMENT.md). Вони включають порядок спроб і роки, провайдерів, межі контекстів, транзакції, стабільні ключі, події та DOM. Відхилені алгоритми мають посилання на первинні A/B та умову повернення. Історичні звіти, CHANGELOG і відтворювані фікстури збережено. |
| `DEVELOPMENT.md` описував старі правила пошуку `.env` і журналу. Пояснення cleanup було двозначним. | Уточнено єдину `Config.BaseDir`, правила `OpenLogs` і збереження постерів. Задокументовано F1 для нульового загального результату й окрему межу частково порожнього обходу. [BaseDir і Load](../../internal/config/config.go), [OpenLogs](../../app.go#L285), [захист F1](F1_EMPTY_SCAN_FIX.md) |
| У логовому Skill згадувалися cache counters. `scan_completed` сам по собі не підтверджує успішне збереження. | У 3.0.3 є структурований JSONL, trace для частини подій і підсумкові лічильники. `tools/analyze_logs.py` відсутній. [Skill](../../.agents/skills/movielist-log-analysis/SKILL.md) веде від потокової статистики до аномалій, вибіркових записів і доказового рішення. Search/details охоплюють HTTP-спроби цих класів. Стадію Observability залишено в черзі, оновлення Skill прив’язано до її приймання. [Поля скану](../../app.go#L671), [JSONL logger](../../internal/utils/logger.go#L40), [лічильники TMDB](../../internal/tmdb/client.go#L881) |
| Deep review мав три копії інваріантів, а в прикладах focused checks стояв повний `go test ./...`. | `reviewer` перевіряє регресії у diff. `deep-reviewer` виконує наскрізний аудит архітектури, крайових випадків, безпеки та тестів. Обидва read-only і лише за явним запитом. Skill веде до канонічної конфігурації. Існуюча конфігурація в `.agents/agents` посилається на ту саму процедуру. [Маршрут рев’ю](../agents/INDEX.md) |
| Процедури перевірок були рознесені між Skill і матрицею. Погоджена черга не мала окремого roadmap. | Матриця та контрольоване офлайн A/B з identity oracle, HTTP-витратами та вердиктом містяться в [DEVELOPMENT.md](../operations/DEVELOPMENT.md). Існуючі reviewer-ролі та матриця покривають implementation review. Створено [ROADMAP.md](../../ROADMAP.md) із сімома пунктами в погодженому порядку. Етапи не запускалися й не отримали статусу прийняття. |

## Обсяг інструкцій

Рядки пораховано через `splitlines()`, UTF-8 байти через довжину оригінальних байтів. До — Git blob з `git show HEAD:<шлях>`, після — файл робочого дерева. Для нового roadmap вихідний розмір дорівнює нулю.

| Файл | Рядки до → після | UTF-8 байти до → після |
| --- | ---: | ---: |
| `.agents/agents/deep-reviewer.md` | 80 → 7 | 6934 → 382 |
| `.agents/skills/deep-reviewer/SKILL.md` | 43 → 10 | 3252 → 887 |
| `.agents/skills/movielist-docs/SKILL.md` | 30 → 10 | 2981 → 1027 |
| `.agents/skills/movielist-log-analysis/SKILL.md` | 41 → 16 | 4935 → 3032 |
| `.agents/skills/movielist-verify/SKILL.md` | 26 → 11 | 2458 → 1177 |
| `.codex/agents/deep-reviewer.toml` | 38 → 12 | 4613 → 1314 |
| `.codex/agents/reviewer.toml` | 21 → 12 | 2726 → 1061 |
| `.cursorrules` | 7 → 6 | 1176 → 722 |
| `AGENTS.md` | 135 → 28 | 16477 → 8541 |
| `docs/agents/INDEX.md` | 20 → 33 | 4224 → 5825 |
| `docs/architecture/RECOGNITION.md` | 81 → 89 | 31455 → 32948 |
| `docs/architecture/STORAGE_LIFECYCLE.md` | 39 → 43 | 13213 → 14390 |
| `docs/operations/DEVELOPMENT.md` | 51 → 60 | 9685 → 12309 |
| `ROADMAP.md` | 0 → 13 | 0 → 1663 |

Проєктні інструкції, змінені Skills і reviewer-конфігурації разом скорочено з 421 до 112 рядків і з 45552 до 18143 байтів. Root `AGENTS.md` скоротився на 48,2% за байтами. Це вимірювання файлів. Фактичне споживання токенів у нових сесіях потребує окремого вимірювання.

## Повторне використання

Достатньо короткого завдання з конкретним результатом і межами, наприклад «Проаналізуй JSONL цього запуску й визнач, чи потрібне виправлення TV». `AGENTS.md` задає обмеження проєкту. [Індекс](../agents/INDEX.md) веде до потрібної теми, коду, тестів і лише релевантних історичних доказів.

Доступні `movielist-build`, `movielist-verify`, `movielist-docs`, `movielist-log-analysis` та `deep-reviewer`. Build Skill збережено після звірки wrapper і manifests. Нові Skills для implementation review та A/B не потрібні, бо їх покривають наявні маршрути.

## Перевірки та межі доказів

- `python quick_validate.py <каталог Skill>` з `skill-creator` — 5/5. Обидві конфігурації `.toml` розібрано через `tomllib`, звірено імена, read-only режим і явний виклик.
- Локальна перевірка Python перевірила відносні шляхи, заголовки Markdown та межі номерів рядків, UTF-8 без BOM і LF, типові сигнатури секретів і перелік дозволених файлів. Маршрути та критичні контракти додатково звірено вручну з diff і кодом.
- `git diff --check` і `git diff --no-index --check` для нових файлів пройшли. `git status --short`, `git diff --cached --name-only` та `git rev-parse HEAD` підтвердили документаційний обсяг, чистий index і той самий HEAD.
- Межі приймання охоплюють документацію. Збірку, тести застосунку, live API, production-сканування та запуски reviewer-агентів пропущено за умовами завдання. Фактичну поведінку нового harness у майбутній сесії та production-приймання roadmap не вимірювали.
