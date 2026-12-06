# Сумісність каталогу й каскаду Gemini

## Baseline

6 грудня 2026 року. Гілка `main`, HEAD `7ca36707fed39a5557f5b4970cb10ebff3162160`. Початкове дерево чисте. `internal/version/VERSION` містить `3.1.0`, `go.mod` фіксує `google.golang.org/genai v1.72.0`.

## Root Cause

`GetAIModelCatalog` уже пропускав Hydrogen, Neon і Carbon за наявності `generateContent`. Таблиця налаштувань передавала вибір у `SetProviderModels`, який приймав поточні або знайдені ID й записував їх у `selected_gemini_models` у порядку користувача. `modelContext` копіював цей порядок через `WithModelSelection`. Під час розпізнавання й перекладу `modelsForContext` повторно відсіював моделі без `flash`, `pro` чи `lite`. Та сама умова діяла для `GEMINI_MODELS`, списку `SetModels` і hardcoded fallback через `getModels`.

Автоматичного підключення всього каталогу до робочого каскаду немає. Scan warmup викликає `fetchAIModels`, який звіряє сконфігурований порядок із каталогом і за збою повертає відфільтрований конфіг. Розпізнавання й переклад використовують snapshot налаштувань операції. Відкриття UI читає локальний список, а discovery запускається окремою дією. У frontend немає фільтра за назвою моделі.

На контрольному коді з новими тестами відтворено три очікувані падіння. Каталог пропустив три спеціалізовані фікстури, конфіг і snapshot відкинули чотири потрібні моделі, а запит генерації пішов до другої моделі замість першої.

## SDK Capability Analysis

`GET /v1beta/models` повертає resource name, ідентифікатор базової моделі, поля версії й опису, ліміти токенів, параметри та список `supportedGenerationMethods`. У локальному вихідному коді SDK `models.go` перетворює `supportedGenerationMethods` на `Model.SupportedActions`. `Models.All` обходить сторінки каталогу. `transformer.go` додає `models/` до короткого ID і приймає повний ID з таким префіксом. Вихідні файли `types.go`, `models.go` та `transformer.go` перевірено в module cache зафіксованої версії. Сторінка pkg.go.dev для цього тегу в браузерному інструменті була недоступна. [Models API](https://aistudio.google.com/api-reference/models) · [Go SDK v1.72.0](https://pkg.go.dev/google.golang.org/genai@v1.72.0)

`generateContent` можна визначити за метаданими. Формат відповіді, вихідну модальність, підтримку конкретної `ResponseSchema`, налаштувань thinking і доступ за конкретним ключем каталог не сертифікує. Карти Hydrogen, Neon і Carbon підтверджують текстовий вихід і Structured outputs. Тести підставляють синтетичні списки методів і відповіді. [Hydrogen](https://aistudio.google.com/docs/models/gemini-4-hydrogen) · [Neon](https://aistudio.google.com/docs/models/gemini-4-neon) · [Carbon](https://aistudio.google.com/docs/models/gemini-4-carbon) · [Structured outputs](https://aistudio.google.com/docs/structured-output)

Документація Google описує stable, preview, latest і experimental як різновиди версій. Latest може перемикатися між випусками, включно з preview або experimental. Для discovery немає окремого надійного поля lifecycle або гарантії, що alias присутній у списку кожного ключа чи проєкту. [Версії моделей](https://aistudio.google.com/docs/models#model-versions) · [Models API](https://aistudio.google.com/api-reference/models)

## Design Decision

| Підхід | Надійність і сумісність | Ризик допуску або відсіву | Вартість |
| --- | --- | --- | --- |
| A. Розширити перелік маркетингових назв | Працює для перелічених сімейств і зберігає старі збіги | Пропускає збіги за назвою без перевірки методу й відкидає наступну нову назву | Малий diff, повторний супровід назв, 0 додаткових HTTP або залежностей |
| B. Перевіряти тільки метод | Стійкий до перейменувань за повних metadata | Допускає TTS та image, якщо вони теж використовують `generateContent`. Вимога metadata в каскаді ускладнила б роботу зі збереженими ID під час збою discovery | Один предикат для каталогу. Поширення metadata на каскад потребувало б зберігання, передачі стану або нових запитів |
| C. Метод у каталозі та спільні виключення | Відкриває нові текстові сімейства, зберігає локальний вибір і порядок | Відхиляє записи без оголошеного методу в каталозі. Невідома спеціалізація або несумісність JSON Schema може проявитися в запиті | Спільний предикат і чинний SDK list, 0 додаткових HTTP, кешів або залежностей |

Обрано C. Для discovery явний `generateContent` обов’язковий. Для локально заданих ID метадані не підвантажуються. Чинний каскад пробує модель, якщо її ім’я проходить спільні виключення.

## Implementation

- [app.go](../../app.go) використовує спільну політику в каталозі та у fallback `GetAIModels`. При звірці з каталогом короткий і повний ID збігаються. Збережений ID повертається у вихідній формі.
- [gemini.go](../../internal/ai/gemini.go) застосовує спільний кандидатний фільтр до конфігурації й snapshot. Збережено виключення preview, embeddings, audio/TTS, image, robotics, computer-use. Додано явне виключення сегментів `live` і `video`. Для experimental окремої заборони немає, як і в попередній політиці. Назва `-latest` не розгортається в інший ID.
- [Go App fixtures](../../app_getaimodels_test.go), [AI fixtures](../../internal/ai/gemini_test.go) та [UI fixtures](../../frontend/src/model-tables.test.mjs) покривають каталог, збереження в SQLite й читання новим App, вибір і порядок, результат SDK та відмови. Зміни frontend обмежені тестом.

## A/B Results

A виконано до правок production-коду на вказаному HEAD. B виконано з виправленням. Початковий і виправлений варіант отримали однакові fake HTTP payloads. Адресний запуск A/B відтворюється командою `go test . ./internal/ai -run 'TestGemini(DiscoveryCompatibility|ConfiguredCompatibility|SnapshotCompatibilityOnWire)$' -count=1 -v`. Для повторного A без підміни робочих файлів можна підставити `app.go` і `internal/ai/gemini.go` з `git show 7ca36707:<path>` через Go overlay. Очікування тестів задані для B.

| Метрика | A — 3.1.0 | B — виправлення | Delta |
| --- | --- | --- | --- |
| Записи в сирій відповіді каталогу | 20 | 20 | 0 |
| Відсортований каталог | 11. Список B плюс `gemini-fixture-video`, `gemini-flash-computer-use`, `gemini-flash-robotics` | 8. Flash, Pro, Carbon, Hydrogen, Neon, `gemini-fixture-future`, `gemini-flash-exp`, `gemini-flash-lite-latest` | 3 спеціалізовані записи відсіяно |
| Відхилені каталогом записи | 9 | 12 | +3 |
| Збережений вибір і fallback за недоступності discovery | Neon → Hydrogen → Carbon → fixture-future → Flash | Neon → Hydrogen → Carbon → fixture-future → Flash | 0 |
| Каскад із того самого порядку та спеціалізованими домішками | Flash → `gemini-flash-live` | Neon → `models/gemini-4-hydrogen` → Carbon → fixture-future → Flash | 4 допущено, 1 спеціалізовану модель відсіяно |
| Виконаний модельний запит, snapshot Hydrogen → Flash | `/v1beta/models/gemini-2.5-flash:generateContent` | `/v1beta/models/gemini-4-hydrogen:generateContent` | Виконано першу модель користувача |
| HTTP, успішний + невдалий discovery | 1 + 1 | 1 + 1 | 0 |
| HTTP генерації та логічні `GeminiGenerate` у штатному сценарії | 1 і 1 | 1 і 1 | 0 |
| Groq і Grok inference у штатному сценарії | 0 і 0 | 0 і 0 | 0 |

`gemini-fixture-future` та спеціалізовані ID, створені для матриці, є виключно фікстурами. Для каталогу й inference використовувалися окремі тести з одним офлайн оракулом конфігурації та шляху HTTP.

## Verification

| Перевірка | Статус | Доказ |
| --- | --- | --- |
| Відтворення на A | FAIL очікувано | Три адресні тести відтворили відсів сумісних моделей і розбіжність каталогу |
| Адресні B | PASS | Шість тестів, зокрема шлях повного ID, 404 і відновлення після refresh, 503 і повтор у новій операції, 429 і fallback |
| AI provider suite | PASS | `go test ./internal/ai -count=1` |
| Повний Go suite | PASS | `go test ./... -count=1`, 10 пакетів із тестами, root 153,748 с |
| Go vet | PASS | `go vet ./...` |
| Frontend suite | PASS | `npm --prefix frontend test`, з реальним модулем таблиці й підставним Wails API |
| Wails production build | PASS | `./build.ps1 -WailsArguments @('-m','-o','movielist-gemini-compatibility.exe')`. Go 1.27.1, Wails 2.16.0, Node 24.19.0, npm 11.17.0. Окремий EXE зберігає попередню збірку, `-m` пропускає mod tidy |
| Git, формат, залежності | PASS | `git status --short --branch`, `git diff --check`, звірка HEAD, UTF-8 без BOM і LF. Маніфести та lockfiles без змін |
| Реальні дані, live Gemini та нативні дії WebView2 | SKIP | Офлайн scope. Застосунок не запускався |

Перший запуск Go був заблокований ACL стандартного `GOCACHE`. Прогони виконано з тимчасовим кешем і `GOPROXY=off`. Початкова фікстура 404 пропускала JSON-поле `error.code`, тож SDK не передавав класифікатору числовий код. Фікстуру приведено до форми відповіді API, production-класифікацію не редагували.

## Model Lifecycle

- `gemini-2.5-flash` вилучено з вибору в AI Studio. Google документує серверне перенаправлення запитів на `gemini-3.5-flash-lite` з 1 грудня 2026 року. Для старого ID MovieList серіалізує `thinkingBudget=0` і задає temperature. Google рекомендує `thinking_level` і вилучення deprecated sampling-параметрів при переході на цільову модель. Серверна маршрутизація підтверджена документацією, а прийнятність саме цього payload після перенаправлення лишається відкритою. Якщо приймання підтвердить відмову, кандидат для окремого погодженого оновлення — явний `gemini-3.5-flash-lite` із перевіреним контрактом запиту. [Deprecations](https://aistudio.google.com/docs/deprecations#gemini-2.5-flash-deprecated-models) · [Керівництво з міграції](https://aistudio.google.com/docs/whats-new-gemini-3.6#migrate-to-gemini-3-5-flash-lite) · [Thinking у MovieList](../../internal/ai/thinking.go)
- `gemini-flash-lite-latest` — рухомий alias. Окремого оголошення про його припинення у таблиці deprecations не знайдено. Точний поточний target і доступність із конкретним ключем не підтверджено. [Aliases](https://aistudio.google.com/docs/models#latest) · [Deprecations](https://aistudio.google.com/docs/deprecations)
- Обидва ID пройшли спільний фільтр у заданому порядку без discovery. В офлайн-тесті Flash-Lite alias прийняв fallback після 404/503. Резервні ID у конфігурації та їхні параметри запиту залишено за чинним правилом.

## Remaining Risks

Модель з невідомою спеціалізацією може оголосити `generateContent`, а вручну заданий ID може не підтримувати цей метод. Без capability metadata обмеження визначаються спільним списком виключень і фактичним результатом робочого запиту. Помилкова або відсутня інформація про метод у каталозі приховує модель із нових варіантів вибору. Каталог показує короткі ID. UI порівнює рядки буквально, тому вручну заданий повний ID може відображатися як відсутній у каталозі, хоча SDK приймає його, а backend звіряє обидві форми.

Live-доступність, structured output та витрати на нові моделі з реальним ключем і на реальній медіатеці залишаються неперевіреними. Кількість HTTP та inference порівняно для конкретних фікстур. За помилки щойно допущеної моделі чинний каскад може звернутися до наступної.

## Final Verdict

**Офлайн — ACCEPT.** Відтворено першопричину, зафіксовано A/B на тих самих фікстурах, повні перевірки та production build пройшли.

**Загалом — CONDITIONAL ACCEPT.** Live-сумісність нових моделей і резерву лишається непідтвердженою. Версія збірки 3.1.0.
