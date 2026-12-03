# Алгоритм розпізнавання MovieList AS-IS

| Параметр | Значення |
| --- | --- |
| Версія | MovieList **3.0.5** |
| Контрольна ревізія | `cac0da9b248a52c8fca2140344072218cfbcd444` |
| Дата дослідження | 3 грудня 2026 року |
| Метод | Статичне трасування production-гілок і констант, звірка з регресіями, записаними відповідями, журналами та офіційною документацією TMDB |
| Межі | Офлайн. Історичні спостереження мають власні версії й межі. Серверне ранжування TMDB, нова видача і якість моделей потребують окремого доказу |

Джерела коду наведено біля правил. [RECOGNITION.md](RECOGNITION.md) слугує картою контрактів. Архіви R1–R15 і B2/B3 описують випробувані варіанти. Чинними є лише гілки, досяжні з коду цієї ревізії. [ROADMAP](../../ROADMAP.md) · [Архів експериментів](../reports/RECOGNITION_REFACTOR_EXPERIMENTS.md) · [Stage 2.1](../reports/MANUAL_CANDIDATE_RECOVERY.md#stage-21)

Файловий ключ `filename` визначає запис каталогу. Твір визначає пара `media_type + tmdb_id`. Автоматичний скан шукає перший результат, який пройшов правила свого каскаду та перевірку typed details. Після чистого промаху AI пропонує назву, яку знову перевіряє TMDB. `NeedsReview` може супроводжувати і відомий ID, і unresolved. Українські метадані збираються під час завантаження деталей і можуть доповнюватися після збереження. [Модель каталогу](../../internal/storage/storage.go#L19) · [Координатор](../../recognition_coordinator.go#L45)

## 1. Маршрути від файла до каталогу

```mermaid
flowchart TD
    D["GetDiskFiles"] --> W{"Обхід і worklist"}
    W -->|"Помилка або STOP"| X["Завершення операції"]
    W -->|"Нові або unresolved"| P["ParseFilename + grouped TV + омогліфи"]
    W -->|"Немає нових або unresolved"| L["Локалізація розпізнаних записів за потреби"]
    P --> I{"IMDb ID у шляху?"}
    I -->|"Так"| F["/find → typed details"]
    I -->|"Ні"| T["Основний TMDB-каскад: назви, типи, папка, транслітерація"]
    F -->|"Підтверджено"| C["Пакетне збереження TMDB"]
    F -->|"Промах або помилка"| T
    T -->|"Ранжування і деталі пройдено"| C
    T -->|"Чистий промах, доступний exact fallback"| E["Exact fallback із перевіркою року"]
    E -->|"Прийнято"| C
    T -->|"Істотна помилка"| U["Unresolved через batch commit"]
    T -->|"Чистий промах без fallback"| A["Первинна AI-пачка"]
    E -->|"Промах або необов'язковий збій"| A
    A --> V["Exact → резервний TMDB-пошук або folder rescue для порожньої EN-назви"]
    V -->|"Прийнято"| S["Транзакція AI-пачки"]
    V -->|"Чистий неприйнятий результат"| R["Один semantic retry підмножини скану"]
    V -->|"Помилка"| S
    A -->|"Помилка пачки"| S
    R -->|"TMDB і перевірку файла пройдено"| S
    R -->|"Лише filename_title_unverified, валідний об'єкт"| B["Сформувати B1"]
    B --> S
    R -->|"Інший неприйнятий результат"| S
    C -->|"Commit"| L
    S -->|"Commit з ID"| L
    S -->|"Commit без ID"| U
    M["Редактор"] -->|"Варіанти"| K["Легкий список, поточний ID або B1"]
    K -->|"Окреме уточнення"| J["UK preview"]
    K -->|"Підтвердити"| H["Повні деталі → запис"]
    M -->|"Явний IMDb, TMDB ID або назва"| H
    M -->|"Без підказки"| Q["Локальне підтвердження або AI-уточнення"]
    M -->|"Repair"| Z["Оновлення деталей збереженого ID"]
    H --> L
    Q --> L
```

Стрілки між стадіями позначають залежність. TMDB обробляє до 10 файлів паралельно, AI-пачки йдуть послідовно після TMDB batch. Скасування перериває наступні виклики та незавершений запис. Commit, що вже відбувся, може залишитися в каталозі. [RunScan](../../app.go#L626) · [recognizeAutomaticScan](../../recognition_coordinator.go#L45) · [runTMDBScan](../../recognition_coordinator.go#L118)

| Крок | Вхід → результат | Умова, зупинка та помилка | Код |
| --- | --- | --- | --- |
| 1. Інвентар | Налаштовані джерела → відеофайли верхнього рівня й найбільше придатне відео з кожної підпапки першого рівня | Виключення застосовуються при обході. Порожні/недоступні джерела, неповний обхід і захист F1 обмежують cleanup | [GetDiskFiles](../../internal/scanner/scanner.go#L26), [RunScan](../../app.go#L626) |
| 2. Worklist | Диск і каталог → нові або `TmdbID=0` | Відомий ID пропускається навіть із review. Локалізація і backfill мають свої відбори | [filterUnprocessed](../../app.go#L1635) |
| 3–5. Парсинг, очищення, тип | Шлях, за потреби сусіди → `ParsedFile` | Помилка бібліотеки парсингу дає мінімальне очищення. Порожній заголовок після IMDb-гілки пропускає пошук | [ParseFilename](../../internal/tmdb/parser.go#L38), [detectGroupedTV](../../recognition_coordinator.go#L223), [FetchFromParsed](../../internal/tmdb/client.go#L242) |
| 6. IMDb | ID із шляху → typed details першого movie або TV | Успіх завершує пошук. Промах і збій допускають пошук за назвою. Збережений збій блокує AI, якщо результат так і не знайдено | [tryFindByIMDB](../../internal/tmdb/client.go#L372) |
| 7–9. Пошук і scoring | Назви, роки, тип → переможці відповідей | Порядок у §3. Неприйнята відповідь дає наступну спробу або чистий промах. Істотна помилка зберігається до успіху або кінця каскаду | [SearchWithFallbacks](../../internal/tmdb/search.go#L447), [rankResults](../../internal/tmdb/search.go#L867) |
| 10. Деталі | Typed ID → повні локалізовані дані | Помилка окремого переможця допускає іншого переможця/спробу. Постперевірка року може обірвати поточний каскад. Валідний ID/тип перевіряється до merge локалей | [searchAndFetchInLocales](../../internal/tmdb/search.go#L662), [detailsIdentity.verify](../../internal/tmdb/details.go#L28) |
| 11–12. AI і TMDB | Чистий промах → гіпотеза → прийнятий typed ID або причина відмови | Технічний збій первинного TMDB минає AI. Порожня зіставлена EN-назва первинної спроби може запустити folder rescue | [processScanResults](../../recognition_coordinator.go#L315), [verifyQueueHypothesis](../../recognition_coordinator.go#L632) |
| 13. Semantic retry | Підмножина первинної пачки → до одного другого inference | Лише авто, без ID і помилки TMDB. Нове підтвердження каталогу виключає файл. Збій повторного inference завершує повтор | [processGeminiQueueWithRetry](../../recognition_coordinator.go#L399), [RetryRecognition](../../internal/ai/gemini.go#L323) |
| 14–15. Commit і B1 | Typed movie або placeholder + опційна підказка → SQLite | B1 формується до commit і зберігається атомарно. Rollback не підтверджує новий стан. Лише збережені AI ID потрапляють у наступну чергу | [verifyAIHypothesis](../../recognition_coordinator.go#L690), [saveMoviesBatch](../../internal/storage/storage.go#L486) |
| 16. Локалізація | Підтверджена identity й текст → оновлені поля каталогу | Непридатний snapshot пропускається. Помилка API або невалідна відповідь допускає майбутній повтор. Перевірка актуальності перед записом | [localizeStoredMovies](../../app.go#L1787), [saveLocalizationUpdates](../../app_localization.go#L64) |
| 17. Редактор і Repair | Ключ, назва, typed ID або збережений запис → вибір або оновлення | Явні підказки, «Варіанти», підтвердження і Repair мають окремі контракти (§7) | [Редактор](../../app.go#L918), [RepairMetadata](../../app_repair.go#L24) |

## 2. Парсинг і пошуковий текст

1. `ParseFilename` бере basename, видаляє один кінцевий `.mkv/.mp4/.avi/.mov` незалежно від регістру, зберігає stem як `OriginalName` і basename батьківського каталогу як `ParentDir`. Перший `tt` із 7–10 цифрами шукає в усьому вхідному шляху, приводить до нижнього регістру. [ParseFilename](../../internal/tmdb/parser.go#L38)
2. Для пошуку року виправляє `O/o/О/о` у токені року, бере перший валідний збіг понад 1900 і до поточного року +1. Початковий `SxxEyy` переносить у кінець, окремо фіксує `Sxx` з опційним епізодом, `Season N` або `сезон`. Перед `go-ptn` прибирає мовні групи в дужках і лічильники на кшталт `2xUkr`. Технічний хвіст після року й quality-маркера обрізається, якщо там немає захищуваного сезонного маркера. `AMZN` між роком і якістю та окремі релізні хвости обробляються контекстно. [Парсер](../../internal/tmdb/parser.go#L55) · [trimTechnicalReleaseTail](../../internal/tmdb/search.go#L1261)
3. TV встановлюється при `!info.IsMovie`, `info.Season > 0` або сезонному маркері. Номери сезону/епізоду допомагають класифікувати і чистити назву. `ParsedFile` їх окремо не зберігає. Рік `go-ptn` пріоритетний, крім підозрілого 2000 за наявності іншого вручну знайденого року. З назви знімаються кінцевий токен розпізнаного року, сезонні маркери й залишкові релізні/мовні теги. Якщо назва спорожніла і є два рокоподібні токени, початковий рік може відновитися як назва, коли відрізняється від року твору. Збій `go-ptn` дає тип movie, ручний рік і мінімальне очищення `._`. [Парсер](../../internal/tmdb/parser.go#L87) · [ParsedFile](../../internal/tmdb/models.go) · [Регресії парсера](../../internal/tmdb/parser_test.go)
4. `TitleLang` означає наявність підтримуваної кирилиці або гілку Latin за замовчуванням. `runTMDBScan` може встановити TV і замінити назву на очищену назву змістовної папки. Сильний епізодний маркер діє самостійно. Слабкий номер потребує суміжного номера в тій самій папці з однаковою основою. Технічні числа, `part/pt`, `часть/частина`, `x/h` і короткі десяткові аудіомаркери відсікаються. Групова заміна не переобчислює `TitleLang` чи рік. `FetchFromParsed` потім замінює відомі омогліфи змішаної абетки на домінантну, при нічиїй на латиницю. Це теж не переобчислює `TitleLang`. Абетку HTTP-запиту визначає вже сам query. [detectGroupedTV](../../recognition_coordinator.go#L223) · [resolveHomoglyphs](../../internal/tmdb/client.go#L1040) · [HasCyrillic](../../internal/utils/lang.go)
5. `generateTitleCandidates` додає в порядку очищену назву парсера, суворішу назву з basename без технічних тегів, дужок і року, її варіант без кінцевого `1` за наявності релізного контексту, частину перед ` - `, м'який варіант без року зі збереженням змісту дужок. Лишає унікальні непорожні рядки понад дві руни. Маркер `by` і групові хвости обрізає лише з релізними доказами. `buildAttempts` може змінити movie на TV за кириличними маркерами серії. [generateTitleCandidates](../../internal/tmdb/search.go#L1309) · [buildAttempts](../../internal/tmdb/search.go#L534)
6. Латиниця → кирилиця потребує суми ознак ≥4. Унікальні `shch/sch` дають по 4, маркери `zh/kh/ts/lja/lju/lje/njo/nja/nju/nje/lj/nj/ja/ju/je/jo/ej` по 3, `j`, `ya/yu/yo/ye` і встановлені суфікси по 2. Перетворення читає найдовшу послідовність 4→2, далі окремі літери й кінцеві заміни. Для файла джерела впорядковано за довжиною, до двох різних варіантів. Для «Варіантів» є один базовий і спеціальний `-alnyj → -al'nyj`, коли базовий трансліт доступний. Кирилиця → латиниця використовує таблицю заміни й збереження регістру. Це транслітерація, мовна ідентифікація та переклад твору лишаються окремими операціями. [Транслітерація](../../internal/tmdb/client.go#L559) · [Варіанти файла](../../internal/tmdb/client.go#L705)

Спостережувані дані — basename, суфікс, токени року/IMDb/епізоду, сусідні імена. Належність токена до metadata, очищена назва, значення року, тип твору й мовна оцінка є евристиками. TMDB отримує підготовлений query, locale, typed endpoint і опційний HTTP-рік або ID. AI отримує окремий контекст, зібраний повторним парсингом початкового шляху, без групових замін і без омогліфної корекції з `FetchFromParsed`. [searchTyped](../../internal/tmdb/search.go#L198) · [FileRecognitionContextFromPath](../../internal/ai/gemini.go#L54)

## 3. Матриця пошукових стратегій

M = `/search/movie`, T = `/search/tv`, P = переважний typed endpoint, O = протилежний, Y = рік від відповідного джерела. `∅` означає відсутність параметра року в URL або відсутність цільового року. URL використовує `year` для M і `first_air_date_year` для T. Для TV документація розрізняє `first_air_date_year` (рік старту) і `year` (також роки епізодів). MovieList читає першу сторінку за API default. `A` означає scoring §5, `E` його exact-режим, `X` ручне exact-ранжування, `V` порядок «Варіантів». Стрілка між локалями або endpoint задає порядок HTTP-пошуків усередині логічної спроби. TMDB JSON URL має до 3 транспортних спроб із паузами 1 і 2 с. 404 виходить без повтору, STOP перериває очікування. Облік `tmdb.logical_search` ведеться по typed search, окремо від `search_attempt` для запланованої спроби й фактичних `api_request_completed`. [searchTyped](../../internal/tmdb/search.go#L190) · [HTTP retry](../../internal/tmdb/client.go#L189) · [TV Search](https://developer.themoviedb.org/reference/search-tv)

### Автоматичний пошук латиницею і кирилицею

| № | Умова / джерело / query | Endpoint | Language | Query year | Target year | Оцінка / early exit | NO_MATCH / API error | Код |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| L1 | Кожний кандидат basename за §2, рік відомий | P | en-US для Latin query | Y | Y | A → typed details → перший підтверджений | L2. Помилка запам'ятовується | [buildAttempts](../../internal/tmdb/search.go#L534) |
| L2 | Той самий кандидат одразу після L1 або без L1 | P | en-US | ∅ | Y/∅ | A | Наступний кандидат з L1/L2 або L3. Помилка так само | [pipelineLatin](../../internal/tmdb/client.go#L455) |
| L3 | Перша назва після всіх кандидатів | O | en-US | ∅ | Y/∅ | A | Папка → латиниця→кирилиця, якщо допустима → exact fallback після чистого промаху | [SearchWithFallbacks](../../internal/tmdb/search.go#L447) |
| C1 | Кожний кириличний query за §2, рік відомий | P | uk-UA → ru-RU | Y | Y | A. UK може зупинити каскад після деталей | C2. Помилка UK допускає RU, істотний збій запам'ятовується | [searchAndFetchInLocales](../../internal/tmdb/search.go#L662) |
| C2 | Той самий кандидат одразу після C1 або без C1 | P | uk-UA → ru-RU | ∅ | Y/∅ | A, те саме правило UK | Наступний кандидат C1/C2 або C3 | [buildAttempts](../../internal/tmdb/search.go#L534) |
| C3 | Перша назва після всіх кандидатів | O | uk-UA → ru-RU | ∅ | Y/∅ | A, те саме правило UK | Папка → кирилиця→латиниця → exact fallback після чистого промаху | [pipelineCyrillic](../../internal/tmdb/client.go#L499) |

У рядках L/C локаль визначається для кожного фактичного тексту. Кандидат, отриманий із початкового basename під час транслітераційного проходу, може мати іншу абетку. За відсутності визначеного типу внутрішня функція шукає M → T у межах кожної локалі. `claimSearchAttempt` в основному каскаді та його транслітераційних проходах спільний для файла. Ключ складають lower/trim query, query year, target year, тип і набір локалей. Це дедуплікація запланованої спроби. Exact fallback, окремі AI-гіпотези, ручні маршрути й інші файли мають власні виклики. [claimSearchAttempt](../../internal/tmdb/search_attempts.go) · [runPipeline](../../internal/tmdb/client.go#L437)

### Папка й транслітерація

| № | Умова / джерело / query | Endpoint | Language | Query year | Target year | Оцінка / early exit | NO_MATCH / API error | Код |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| P1 | Після O. Очищений parent відрізняється від `CleanTitle`, довжина >2 байти, папка змістовна й поза коренем | Тип із розбору папки | За абеткою P1 | Рік папки / ∅ | Рік папки / ∅ | A, постперевірка за розбором файла, а не року папки | P2 для кирилиці, інакше кінець поточного каскаду. Звичайна помилка допускає P2 | [buildAttempts](../../internal/tmdb/search.go#L534) |
| P2 | P1 кириличний, не підтвердився, трансліт змінює текст і ще не заявлений | Той самий | en-US для Latin query | Той самий | Той самий | A | Кінець поточного каскаду з першою істотною помилкою, якщо є | [folder_en_fallback](../../internal/tmdb/search.go#L492) |
| LC1–2 | Після L1–P2 без прийнятого ID. До двох кириличних варіантів із release-кандидатів, по одному повному каскаду для кожного | P, O, далі тип папки | Перший кириличний query UK → RU, решта за текстом | За L/C/P | За L/C/P | A. Змінюється `CleanTitle`, basename і папка знову доступні генератору | Наступний варіант. Перший збій лишається до підтвердження або завершення | [pipelineLatin](../../internal/tmdb/client.go#L455) |
| CL1 | Після C1–P2, коли трансліт змінює `CleanTitle`. Один повний каскад | P, O, далі тип папки | Перший латинський query EN, решта за текстом | За L/C/P | За L/C/P | A | Кінець основного каскаду. Exact fallback лише без істотної помилки | [pipelineCyrillic](../../internal/tmdb/client.go#L499) |

### IMDb та автоматичний exact fallback

| № | Умова / джерело / query | Endpoint | Language | Query year | Target year | Оцінка / early exit | NO_MATCH / API error | Код |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| I1 | IMDb зі шляху або явної підказки. ID у URL, `external_source=imdb_id` | `/find/{imdb}` | uk-UA | ∅ | ∅ | Перший movie, за відсутності перший TV. Далі typed details, без scoring і перевірки року файла | Авто → основний пошук і збереження помилки. Ручний → помилка. Другий результат `/find` не використовується | [tryFindByIMDB](../../internal/tmdb/client.go#L372) |
| E1 | Чистий промах основного пошуку. Очищена кирилична назва або по черзі кириличні варіанти латинського файла | P | en-US | ∅ | Y/∅ файла | E приймає exact через назву, оригінал, аліас або переклад. Відомий рік вимагає ±1 у search і details. Однакова відстань іншого ID відхиляє переможця в цій відповіді | Наступний варіант або E2. Необов'язкову помилку логує і зберігає чистий промах | [searchExactAfterMiss](../../internal/tmdb/client.go#L308) |
| E2 | Для латинського файла є кириличні варіанти й доступний додатковий м'який знак | P | uk-UA → ru-RU → en-US | ∅ | Y/∅ файла | E. UK може завершити пошук перед RU й EN | Чистий промах → AI. Необов'язкова помилка логується. STOP повертає скасування | [searchExactAfterMiss](../../internal/tmdb/client.go#L336) |

Для `searchYearRejection` в основному пошуку діє окремий вихід, описаний у §5. Якщо каскад повернув `(nil, nil)`, наступний зовнішній маршрут усе ще можливий. `FetchByCleanTitle` запускає `runPipeline` без IMDb і завершального `searchExactAfterMiss`. [FetchFromParsed](../../internal/tmdb/client.go#L242) · [FetchByCleanTitle](../../internal/tmdb/client.go#L405)

### AI → TMDB, semantic retry і folder rescue

| № | Умова / джерело / query | Endpoint | Language | Query year | Target year | Оцінка / early exit | NO_MATCH / API error | Код |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| A1 | Придатна первинна або друга EN-назва AI | M → T, один endpoint у strict | en-US навіть для кириличного тексту | ∅ | AI-рік, інакше рік файла | X → деталі одного переможця → post-verify. Відхилення після post-verify завершує гіпотезу | Лише чистий промах і non-strict → A2. Помилка search/details → TMDB_ERROR | [verifyAIHypothesis](../../recognition_coordinator.go#L690) |
| A2 | Та сама AI-назва через `FetchByCleanTitle` | Початковий тип AI, O та допустима транслітерація за L/C | За фактичним текстом | AI/підставлений рік, потім ∅ | Той самий | A → post-verify | За початкового movie й відсутності ID → A3 навіть після нескасованої помилки | [FetchByCleanTitle](../../internal/tmdb/client.go#L405) |
| A3 | Та сама AI-назва з TV preference | T, O та транслітерація | За текстом | Як A2 | Як A2 | A → post-verify | Промах залишає UNVERIFIED, збій → TMDB_ERROR. Якщо обидві резервні гілки помилилися, пріоритет помилки TV | [verifyAIHypothesis](../../recognition_coordinator.go#L771) |
| R1 | Semantic retry після чистого неприйнятого первинного результату, один inference для підмножини | Повторює A1 → A2 → A3 для нової назви | Як A1–A3 | Як A1–A3 | Як A1–A3 | Додатково JW файла ≥0,85. Результат лише після транзакції | Промах/відмова → unresolved, B1 лише за спеціальної причини. Помилка завершить спробу | [R10-A](../../recognition_coordinator.go#L399) |
| F1 | Порожня зіставлена первинна назва й допустима папка. По черзі очищена назва, її латиниця, обмежені варіанти `Sk→Sc` | `FetchByCleanTitle` із movie preference | За L/C | Рік файла, інакше папки, з повтором без року | Той самий | A → JW від одного з TMDB title-полів ≥0,85 і без `AmbiguousExact` | Чистий промах → F2. Помилка → наступний текст, перша істотна помилка зберігається | [rescueEmptyGeminiWithFolder](../../recognition_coordinator.go#L921) |
| F2 | Той самий текст після чистого F1 | `FetchByCleanTitle` із TV preference | За L/C | Як F1 | Як F1 | Як F1 | Наступний текст або кінець rescue. Пізній успіх перекриває попередню помилку | [folder rescue](../../recognition_coordinator.go#L978) |

### Ручні маршрути

| № | Умова / джерело / query | Endpoint | Language | Query year | Target year | Оцінка / early exit | NO_MATCH / API error | Код |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| V1 | Наступна назва з порядку в §7, кирилична | M → T або strict | uk-UA → ru-RU → en-US | ∅ | Збережений додатний рік відомого запису або рік файла | V. Після всіх endpoint поточної мови досить exact ±1 або exact без відомого року | Локалі вичерпано → повернути зібране. API error негайно повертається, навіть після часткових результатів | [SearchCandidates](../../internal/tmdb/search.go#L25) |
| V2 | Та сама процедура, латинська назва | M → T або strict | en-US | ∅ | Як V1 | V | Без надійного exact → V3 за доступності. Помилка як V1 | [SearchCandidates](../../internal/tmdb/search.go#L88) |
| V3 | Кирилична транслітерація латинського тексту, потім умовний м'який знак | M → T або strict | uk-UA → ru-RU → en-US для кожного варіанта | ∅ | Як V1 | V. Вихід після локалі з надійним exact серед отриманих | Якщо нових typed кандидатів після фільтра немає, зовнішній маршрут пробує наступне джерело. Помилка завершує всю дію | [SearchCandidates](../../internal/tmdb/search.go#L88) · [SearchTMDBCandidates](../../app.go#L936) |
| X1 | Явна назва в `UpdateMovie/FixSelected` | M → T або strict | en-US | ∅ | Рік файла лише для вибору | X. Усі дозволені endpoint → один найкращий exact → typed details | Немає exact → помилка для користувача. Помилка search/details завершує маршрут | [SearchExactTitle](../../internal/tmdb/search.go#L230) |
| I2 | Явний IMDb ID/URL | Як I1 | uk-UA | ∅ | ∅ | Як I1 | Промах чи помилка → завершення дії | [FetchByIMDB](../../internal/tmdb/client.go#L392) |
| ID | TMDB URL або число від п'яти цифр. Тип із URL або movie для числа | `/movie/{id}` або `/tv/{id}` | Деталі §4 | ∅ | ∅ | Typed details → збереження | Збій деталей → помилка | [extractTMDBID](../../app.go#L1690) · [GetDetails](../../internal/tmdb/details.go#L341) |

## 4. Мовні каскади TMDB і локалізація

| Властивість | Що це означає в MovieList |
| --- | --- |
| Мова назви файла | Походження слів у назві релізу. Парсер не встановлює її надійно. |
| Абетка файла | Ознака `TitleLang`, фактично кириличний детектор із Latin-гілкою за замовчуванням. |
| Мова query | Мова конкретного тексту, який може походити з файла, папки, транслітерації, редактора чи AI. |
| HTTP `language` | Окремий параметр бажаної локалі TMDB. Може відрізнятися від мови query. |
| `original_language` | Код мови твору з відповіді search. Впливає на A-scoring. |
| `original_title/original_name` | Оригінальна назва твору, одна з основ scoring. У повних деталях стає `TitleEN` навіть для неангломовного оригіналу. |
| `title/name` | Відображувана назва конкретної search/details відповіді. Її зміна може змінити exact, contains або JW. |
| Alternative titles і translations | Два набори, доступні за ID. Код вибирає текстовий доказ лише в окремих гілках (§6). |
| Мова в каталозі | `TitleUA`, опис і жанри мають власні правила вибору, перекладу й валідації. Назва поля `TitleUA` сама по собі не доводить український текст. |

[Парсер](../../internal/tmdb/parser.go#L178) · [Search fields](../../internal/tmdb/search.go#L148) · [Деталі](../../internal/tmdb/details.go#L124) · [Локалізація](../../app_localization.go)

### Що гарантує зовнішній API і що показують записи

Офіційний довідник описує текстовий пошук за оригінальними, перекладеними й альтернативними назвами. Іншомовний текст можна передати разом з іншою бажаною локаллю. `/find` знаходить за зовнішнім ID, а не за текстом. Для search і find `language` є параметром відповіді з типовим `en-US`, якщо його не передано. Документація не встановлює інваріантності множини або порядку результатів між локалями і не описує три незалежні індекси. [Finding Data](https://developer.themoviedb.org/docs/finding-data) · [Search movie](https://developer.themoviedb.org/reference/search-movie) · [Search TV](https://developer.themoviedb.org/reference/search-tv) · [Find](https://developer.themoviedb.org/reference/find-by-id)

Деталі `/movie/{id}` та `/tv/{id}` читають локалізовані поля конкретного твору. В офіційному прикладі пошуку оригінальна назва та original language подані окремо від display title. Публічні сторінки описують підтримку перекладених метаданих із винятками. З цих сторінок не випливає універсальний порядок підстановки відсутньої назви чи опису для всіх endpoint. Альтернативні назви та переклади мають окремі typed endpoint. [Languages](https://developer.themoviedb.org/docs/languages) · [Приклад відповіді](https://developer.themoviedb.org/docs/search-and-query-for-details) · [Movie details](https://developer.themoviedb.org/reference/movie-details) · [TV details](https://developer.themoviedb.org/reference/tv-series-details) · [Movie aliases](https://developer.themoviedb.org/reference/movie-alternative-titles) · [TV aliases](https://developer.themoviedb.org/reference/tv-series-alternative-titles) · [Movie translations](https://developer.themoviedb.org/reference/movie-translations) · [TV translations](https://developer.themoviedb.org/reference/tv-series-translations)

Записані відповіді A/B від 2 грудня містять 218 HTTP-ключів. Успішні search згруповано за endpoint та всіма збереженими параметрами, крім `language`. У 28 групах є відповіді щонайменше двох локалей. У 27 видачі порожні, в одній непорожній упорядковані ID збігаються, а display title змінюється. `movie:1561726` у details повернув `Masterplan` без опису для UK, «Гениальный план» з описом для RU і `Masterplan` з описом для EN. Оригінальна назва в усіх трьох однакова. Для `movie:385938` назва `Oculus` однакова, опис є тільки в EN. Архів підтверджує різницю полів і окремі випадки порожнього перекладу. Питання про зміну множини або порядку кандидатів під впливом лише `language` **UNRESOLVED**. Потрібна ширша парна вибірка з непорожніми видачами й однаковими query, endpoint, параметрами року і сторінки. [Записані відповіді](../reports/testdata/reverse-transliteration-live-ab/responses.json.gz) · [Методика запису](../reports/REVERSE_TRANSLITERATION_LIVE_AB.md)

### Локалі, які обирає клієнт

| Маршрут | Початок | Далі | Умова переходу | Зупинка |
| --- | --- | --- | --- | --- |
| Основний Latin query, зокрема прямий трансліт | en-US | Новий query за своєю абеткою | Промах або відновлювана помилка каскаду | Прийняті typed details або кінець маршруту |
| Основний кириличний query, трансліт Latin→Cyrillic і кирилична папка | uk-UA | ru-RU | Немає підтвердженого UK-переможця, крім термінальної перевірки року/STOP | UK score ≥140 після проходження власного порога й деталей або пізніший перевірений переможець |
| IMDb авто/ручний | uk-UA | Повні деталі | Перший movie, інакше перший TV | Підтверджений ID або завершення lookup |
| Автоматичний exact fallback | en-US для кириличного тексту | За окремим м'яким знаком uk-UA → ru-RU → en-US | Основний чистий промах, доступний наступний query | Exact, сумісний рік і деталі. UK може завершити раніше |
| Явна назва редактора та AI exact | en-US | Дозволений другий endpoint тієї ж локалі | Non-strict після M | Один exact-переможець після всіх дозволених відповідей. Помилка негайно завершує |
| AI резерв, semantic retry і folder rescue | За правилами відповідного A/X/L/C | За §3 | Власні умови маршруту | Після перевірки гіпотези або вичерпання |
| «Варіанти» Latin | en-US | Кириличний варіант UK → RU → EN, далі м'який знак за доступності | Після локалі немає надійного exact | Exact після всіх endpoint локалі, вичерпання або перша помилка |
| «Варіанти» Cyrillic | uk-UA | ru-RU → en-US | Після локалі немає надійного exact | Те саме |
| Повні details, manual ID, confirm, Repair, backfill | uk-UA | ru-RU → en-US | UK title або plot не пройшли перевірку. Звичайна помилка допускає наступну локаль | Якісний український title і непорожній якісний plot, вичерпання, identity mismatch або STOP |
| Preview | uk-UA | — | Один typed ID | Перша придатна відповідь або помилка |
| Alternative titles / translations | Параметр відсутній | — | Доказ за ID згідно з §6 | Відповідь або HTTP retry/error |

[Автокаскад](../../internal/tmdb/search.go#L645) · [Варіанти](../../internal/tmdb/search.go#L25) · [Exact](../../internal/tmdb/search.go#L230) · [Деталі](../../internal/tmdb/details.go#L124) · [Preview](../../internal/tmdb/details.go#L382)

Пошук і верифікація мають різні межі. Search спершу обирає кандидата, далі повні details перевіряють ID і тип, заповнюють метадані та повертають рік для постперевірки. Для AI після цього ще застосовуються правила назви, року, типу й, у retry, збігу з файлом. Відсутність українського тексту спонукає додаткові details для **тієї самої identity**. Сам стан перекладу не є підставою перейти до іншого кандидата. Водночас locale визначає, яку search-відповідь із display title отримує клієнт. Ранній вихід UK визначає, чи буде RU-запит для порівняння. Технічна помилка або mismatch деталей може змінити прийнятий ID через fallback. [searchAndFetchInLocales](../../internal/tmdb/search.go#L662) · [verifyAIHypothesis](../../recognition_coordinator.go#L690)

Поля details перевіряються до об'єднання: позитивний ID має дорівнювати запитаному, форма movie/TV має відповідати loader, явний `media_type`, якщо є, теж звіряється. Перша успішна відповідь є основою для оригіналу, року, рейтингу, cast і постера. Порожні жанри можна доповнити пізніше. Для остаточного вибору тексту UK-поле лишається, якщо `needsInternetTranslation` повертає false. Інакше назва бере перший непорожній EN → RU, опис RU → EN. Обидва можуть лишитися порожніми. Ранній вихід використовує окрему `IsGoodUkrainian`. Звичайні збої окремої локалі допускають часткові метадані, якщо інша відповідь придатна. Mismatch identity завершує завантаження. `GetDetails` може завантажити постер, preview повертає CDN URL. Деталі можуть повторитися для того самого ID між спробами, операціями, preview та confirm. Спільного кешу або `singleflight` немає. [details.go](../../internal/tmdb/details.go#L28) · [preferredLocalizedText](../../internal/tmdb/details.go#L312) · [Мовні евристики](../../internal/utils/lang.go)

AI-локалізація працює після commit для збереженої typed identity. Раніше оброблений незмінний snapshot пропускається автоматично. Backfill також пропускає випадок, коли бракує тільки опису за валідної української назви. У локалізаційний запит потрапляють лише поля до перекладу. Перед записом перевіряється поточна identity, валідна українська назва захищена, точний оригінал допускається. Помилки або непридатна відповідь зберігають можливість повтору. Явна локалізація редактора і Repair мають власний відбір. [localizeStoredMovies](../../app.go#L1787) · [Локалізаційний commit](../../app_localization.go#L19) · [Repair](../../app_repair.go#L166)

## 5. Scoring і вибір переможця

`normalizeForCompare` приводить до нижнього регістру, лишає ASCII a–z, цифри й Unicode Cyrillic, замінює інше на один пробіл і прибирає крайні пробіли. `ё` лишається окремою літерою. Порівнюються нормалізовані query, display і original. JW — `smetrics.JaroWinkler(a,b,0.7,4)`, для порожнього аргументу 0. Закріплена версія бібліотеки зіставляє **байти UTF-8** в межах вікна `max(0, floor(max(lenA,lenB)/2)-1)`. Якщо збігів `m=0`, результат 0. Інакше `Jaro = (m/lenA + m/lenB + (m-t)/m)/3`, `t` — половина кількості незбігів у зіставленій послідовності, округлена вниз. За `Jaro > 0,7` додається `0,1 × p × (1-Jaro)`, де `p` — спільний префікс до чотирьох байтів. [normalizeForCompare](../../internal/tmdb/search.go#L1358) · [TitleSimilarity](../../internal/tmdb/search.go#L1194) · [Закріплена залежність](../../go.mod#L10)

| Компонент A/E | Умова | Бонус/штраф | Обмеження | Код |
| --- | --- | --- | --- | --- |
| Exact display/original | Будь-яка нормалізована назва дорівнює query | +200 | Один title score, збіги не сумуються | [matchScore](../../internal/tmdb/search.go#L1168) |
| Diamond | Exact original і відомий точний target year | +300 | Додається до title score | [scoreResult](../../internal/tmdb/search.go#L988) |
| Contains | Query всередині display або original | +70 | Для query від 4 рун, лише A | [matchScore](../../internal/tmdb/search.go#L1168) |
| Reverse contains | Display всередині query | +35 | Display понад 3 руни, лише після провалу прямого contains, лише A | [matchScore](../../internal/tmdb/search.go#L1168) |
| Fuzzy | Максимум JW display і original після попередніх перевірок | >0,95 → 150, >0,90 → 120, >0,85 → 80, решта 0 | Суворе >. Прямий fuzzy лише для query від 4 рун | [fuzzyMatchScoreJW](../../internal/tmdb/search.go#L1204) |
| Аліас / переклад | Поліпшує title score за правилами §6 | A: JW-шкала. E: exact +200 | Позиції 0–2 за слабкого direct score | [scoreResult](../../internal/tmdb/search.go#L1043) |
| Рік | Обидва роки відомі | Точний +150, ±1 +80, від ±2 −400 | Рік відповіді з `release_date`, інакше `first_air_date` | [Константи](../../internal/tmdb/models.go#L84) |
| Невідомий target | Рік результату відомий | ≥2000 +15, <1980 −30, решта 0 | Якщо невідомий рік результату, 0 | [scoreResult](../../internal/tmdb/search.go#L1089) |
| Тип | Typed результат відповідає preference | +30 | Інший тип у A не отримує бонусу | [scoreResult](../../internal/tmdb/search.go#L1108) |
| Original language | `uk`, `en`, `ru` | UK +20, EN +10, RU +10 для кириличного query, інакше −300 до 2010 за відомого року, −50 для решти RU | Інші 0. HTTP locale окремого бонусу не має | [scoreResult](../../internal/tmdb/search.go#L1115) |
| Popularity | Популярність TMDB | `min(int(popularity/5), 50)` | Округлення Go до нуля, лише верхня межа | [scoreResult](../../internal/tmdb/search.go#L1135) |
| Hard rejection | Нульовий title score, E і несумісний search-рік | −1000 | `person` пропускається. E також відкидає явно чужий endpoint type до ранжування | [rankResults](../../internal/tmdb/search.go#L867) · [E-фільтр](../../internal/tmdb/search.go#L741) |
| Поріг переможця | Залежить від target і search-року вибраного результату | 170 без target, 150 exact, 190 ±1, 220 решта | Рівність проходить. Перевіряється лише обраний результат | [Константи](../../internal/tmdb/models.go#L99) · [rankResults](../../internal/tmdb/search.go#L910) |

`identityScore = diamond + title + year + type`, `score = identityScore + originalLanguage + popularity`. Усередині однієї відповіді `rankResults` проходить початковий порядок TMDB. Новий результат витісняє попередній, якщо identity score більший більш ніж на 30 або різниця identity score ≤30 і повний score строго вищий. Повна рівність лишає першого. Це послідовне порівняння, а не сортування всіх за identity score. Після вибору перевіряється поріг. Друге місце не підставляється, якщо обраний результат його не пройшов. Для діагностики ранжовані альтернативи сортуються за повним score ↓, ID ↑. Серед перших двох альтернатив з іншим числовим ID близькість identity ≤30 і score ≤10 встановлює `AmbiguousExact`, навіть якщо title score був fuzzy. E перед цим відхиляє результат за іншого ID з такою самою відстанню до року. Без заданого року достатньо іншого ID. [rankResults](../../internal/tmdb/search.go#L867)

Між endpoint і локалями зберігається один переможець кожної відповіді. Серед уже отриманих переможців порядок повного score ↓ стабільний при рівності. UK score ≥140, який уже пережив поріг відповіді, запускає деталі негайно. У чинних порогах ≥140 виконується для кожного переможця, що дійшов до цієї гілки. Успіх UK може пропустити решту endpoint цієї локалі та RU. Після помилки деталей пробуються інші переможці, але в межах однієї логічної спроби пара тип/ID деталей завантажується максимум раз. Між логічними спробами попередні scores не переносяться. Перша підтверджена спроба завершує каскад. [searchAndFetchInLocales](../../internal/tmdb/search.go#L662)

Постперевірка `verifySearchYear` користується роком файла, тоді як scoring папки може брати рік папки. За відсутності року файла пропускає перевірку. Порожній details-рік заповнює роком файла. Приймає непозитивний/нерозібраний рік, різницю до двох років або раніший/рівний рік старту за TV-розбору файла. За більшої розбіжності `searchYearRejection` обриває **поточний** `SearchWithFallbacks` одразу, без перевірки наступного winner цієї спроби. Назовні повертається збережена істотна помилка або чистий промах, отже зовнішні транслітерація, автоматичний exact fallback чи AI за своїми умовами ще можливі. E спочатку відхиляє details-рік поза ±1 щодо target і може спробувати наступного вже наявного winner. [verifySearchYear](../../internal/tmdb/client.go#L534) · [SearchWithFallbacks](../../internal/tmdb/search.go#L447)

Автоматичний `VerificationScore = clamp(score/200,0,1)`. Пріоритет review у details: `media_type_conflict`, потім `year_conflict` для відомого search-року поза ±1, потім `low_verification_score` при <0,90. `AmbiguousExact` конвертується в review при формуванні запису. Окремий `fileMovieMatches` пам'ятає різні movie ID з exact display/original щодо назви самого файла й відомими роками в ±1. Він може позначити movie-переможця як `ambiguous_exact` незалежно від різниці балів. Grouped TV, коли парсер спершу дав movie, може додати `grouped_tv_type_conflict`. Після скану duplicate audit може додати `duplicate_tmdb_id` до різних назв одного movie ID, з винятком окремих ручних джерел та вже поясненого review. [fetchRankedDetails](../../internal/tmdb/search.go#L823) · [fileMovieMatches](../../internal/tmdb/search.go#L618) · [movieFromTMDB](../../recognition_coordinator.go#L1158) · [Duplicate audit](../../app.go#L1059)

X-scoring додає до 1000 за exact display, original або підтверджений exact alias: `min(int(popularity*10),100)`, +30 за preference, +100 за точний рік або +50 за ±1. Рік і тип допомагають вибирати, коли endpoint дозволений. Контекст filename і змістовної папки додає `int(175*bestJW)`, якщо максимум ≥0,72. Він бере прямий JW і середнє найкращих зіставлень токенів контексту з токенами назви/оригіналу. Вибирає найбільший сумарний score по всіх дозволених endpoint, при рівності менший ID. Близькість двох верхніх різних ID ≤10 дає `AmbiguousExact`. Деталі читаються для одного winner. V-scoring не використовує цю формулу. [SearchExactTitle](../../internal/tmdb/search.go#L230) · [Контекст filename](../../internal/tmdb/search.go#L385)

## 6. Alternative titles і translations

| Маршрут | Коли і скільки | Використання / помилка |
| --- | --- | --- |
| Звичайний A | Direct title score <100, індекс 0–2 у **порядку TMDB**, до 3 логічних alias lookup на відповідь | Порівнює всі повернуті тексти до першого поліпшення з балом ≥150. Найкраще поліпшення замінює title score й записує `MatchedAlias`. Збій запам'ятовується як істотна помилка, якщо каскад не підтвердив ID |
| E | Спочатку відсікається несумісний рік, direct non-exact обнуляється. Позиції 0–2 після відсікання явно чужого endpoint type | Exact alias дає +200. Після успішного alias-запиту без exact робиться `/translations` для того ж typed ID. Відповідь translations має мати правильний ID і список, береться перший exact із `data.title/name`. Необов'язкові збої фіксує зовнішній exact fallback |
| X, включно з AI exact | Прямий збіг відсутній, індекс 0–2 кожного дозволеного endpoint | Лише exact alias, без translations. Відмова alias lookup означає відсутність цього доказу. Exact display, відмінний від original, записується в `MatchedAlias` і без HTTP alias |
| V, preview, typed ID, Repair | Немає alias/translation lookup у цих маршрутах | Preview/details отримують свої поля, короткий список використовує лише search-відповіді |

Movie декодує `titles`, TV `results`. Клієнт бере лише поле `title` з цих масивів, без фільтрів країни, локалі або типу аліаса. Немає загальної межі на кількість різних alias lookup на файл, крім скінченних каскадів. Ті самі typed ID можуть повторюватися в різних локалях/запитах. Дедуплікація запланованих search-спроб не поширюється на alias lookup. Один alias URL також може мати до трьох HTTP-спроб. У пам'яті далі йде лише вибраний `MatchedAlias` переможця, він може підвищити JW у AI-перевірці й R10-A. Повний список не зберігається в каталозі й не передається до AI. [Alias decoder](../../internal/tmdb/client.go#L1061) · [scoreResult](../../internal/tmdb/search.go#L988) · [SearchExactTitle](../../internal/tmdb/search.go#L230) · [AI verify](../../recognition_coordinator.go#L799)

Скан production 3.0.5 зафіксував **122** успішні `tmdb.alternative_titles` у 61 одиниці розпізнавання, максимум 12 на файл. Це **23,3%** від 523 HTTP-подій TMDB API без постерів і **19,5%** від 625 із постерами. У окремому скані 3.0.4 було **129** із 531 події без постерів, 24,3%. Журнал HTTP не містить target ID alias lookup. У production-скані також немає DEBUG-подій `candidate_score_breakdown`, потрібних для підрахунку підвищень title score. Число унікальних ID, повтори URL й внесок кожного виклику в прийняття з цих агрегатів невідомі. Можливість повтору тієї самої typed пари випливає з коду. [Категоризація HTTP](../../internal/tmdb/client.go#L922) · [Аналізатор](../../tools/analyze_logs.py) · [Регресії аліасів](../../internal/tmdb/alias_identity_test.go)

## 7. AI fallback і редактор

### Первинний inference, повтори й перевірка

1. `processScanResults` ставить файл у чергу тільки після чистого автоматичного NO_MATCH. TMDB_ERROR дає placeholder, STOP припиняє операцію. AI-пачки по **10** файлів (хвіст коротший), послідовно. На вході `id`, `request_id`, basename `original_file`, `parsed_title`, `parsed_media_type`, опційні `parsed_year`, `transliterated_hint`, `parent_folder`, `imdb_id`. Повний `FilePath` лишається локально. Prompt просить TMDB-пошукову назву й порожнє значення за невпевненості. Оригінальна назва, запропонована AI, не є джерелом каталожних даних. [Координатор](../../recognition_coordinator.go#L399) · [Контекст](../../internal/ai/gemini.go#L36) · [buildPrompt](../../internal/ai/gemini.go#L745)
2. Використовується snapshot налаштованого порядку моделей для операції. Defaults Gemini — `gemini-2.5-flash` → `gemini-flash-lite-latest`. Помилка клієнта, моделі або декодування допускає наступну модель. Недоступні моделі позначаються для пропуску. Вичерпання каскаду використовує Groq, коли він налаштований, інакше legacy Grok. Defaults — `openai/gpt-oss-120b` і `grok-3-mini` відповідно. Помилка налаштованого Groq сама по собі не перекидає на Grok. Квотна помилка Gemini встановлює lock. Поточний цикл моделей може дійти до наступного кандидата, а наступний `requestWithRetry` обходить Gemini через резерв. `RunScan` скидає lock перед AI. Діють спільні лімітери й контекст. [Default config](../../internal/config/config.go#L125) · [requestWithRetry](../../internal/ai/gemini.go#L509) · [Quota](../../internal/ai/gemini.go#L587) · [Provider fallback](../../internal/ai/gemini.go#L938)
3. Кореляція віддає пріоритет точному `request_id`. Legacy `id` можливий лише для рядка без request ID і за унікального вхідного числового ID. Непорожній неправильний basename або різні дублікати дають конфлікт. Однакові дублікати прийнятні. Пропущений слот може отримати один singleton-запит тим самим провайдерним каскадом. Конфлікт займає слот без singleton-повтору. Порожня, але зіставлена назва переходить до folder rescue первинної черги. Технічна помилка всієї первинної пачки веде до unresolved за умов збереження, без semantic retry. [RecognizeBulk](../../internal/ai/gemini.go#L276) · [retryMissingRecognitions](../../internal/ai/gemini.go#L407) · [matchRecognition](../../internal/ai/gemini.go#L469)
4. `verifyAIHypothesis` допускає непорожню EN-назву, status порожній або `resolved`, confidence ≥**0,55**. Для відсутнього AI-року підставляється рік файла. Значно інший AI-рік журналюється до запиту. Тип `tv` зберігається, решта → movie. Після A1–A3 strong JW = `max(JW(en_title, TitleEN), JW(en_title, MatchedAlias))` має бути ≥**0,85**. Localized JW є діагностикою, хоча exact display може вже бути підтвердженим alias. Тип має збігатися або strong JW ≥**0,99**. Відомий TMDB-рік потрібен у межах ±1 від кожного заданого року файла й AI. Невідомий TMDB-рік проходить лише за відсутності обох вхідних років. Це правило діє і для TV. Відмова після отримання деталей завершує гіпотезу. `VerificationScore` записується як strong JW, `RecognitionConfidence` як AI confidence. Ambiguous або strong JW <0,90 може встановити/перевизначити review. [verifyAIHypothesis](../../recognition_coordinator.go#L690) · [geminiTMDBYearCompatible](../../recognition_coordinator.go#L1139)
5. Folder rescue для порожньої зіставленої первинної EN-назви перевіряє назву папки поза коренем і відкидає generic. Використовує F1–F2 з JW до `TitleEN`, `TitleUA`, `SearchTitle`, `MatchedAlias`. Потрібні typed ID і відсутність `AmbiguousExact`. Рік контролюється всередині `FetchByCleanTitle`. Прийнятий результат має джерело `tmdb`. [rescueEmptyGeminiWithFolder](../../recognition_coordinator.go#L921) · [maxTitleSimilarity](../../recognition_coordinator.go#L1106)
6. Semantic retry скану збирає неприйняті слоти без істотної помилки TMDB, зокрема відсутні/конфліктні відповіді, чистий промах і відхилені гіпотези. Пропускає збережені typed ID за знімком і повторною перевіркою перед inference. `RetryRecognition` виконує до одного додаткового model call: перша доступна модель із перевагою тій, якої немає серед попередніх відповідей підмножини. За недоступного Gemini діє Groq → legacy Grok за відсутності налаштованого Groq. Немає singleton-повторів або переходу до наступної моделі після збою. Повтор зберігає початкові поля, зокрема транслітераційну підказку та IMDb, але прибирає `parent_folder`. Додає `previous_rejection` і за наявності `previous_en_title`. Попередня модель лишається локально для вибору. [RetryRecognition](../../internal/ai/gemini.go#L323) · [Складання підмножини](../../recognition_coordinator.go#L399)
7. R10-A додає після спільної перевірки окреме правило `max(JW(F,TitleEN), JW(F,TitleUA), JW(F,MatchedAlias)) ≥0,85`, де `F = parsed.CleanTitle`. Folder rescue для порожнього retry не запускається. Confidence 1 — заявлена впевненість моделі, а валідний typed ID підтверджує існування твору в TMDB. Зв'язок із файлом може не пройти перевірки назви, року або типу. Первинний прохід цього додаткового filename gate не має. Перед commit для ID, прийнятого через retry, транзакційно перевіряється відсутність іншої збереженої identity. [R10-A і B1](../../recognition_coordinator.go#L828) · [Транзакція](../../internal/storage/storage.go#L486)

### «Варіанти» та B1

- `SearchTMDBCandidates` читає поточний запис і підказку разом. Джерела запиту: явна допустима назва → збережений `TitleEN` → `TitleUA` за відомого ID → очищений basename → очищена батьківська назва. Відкидаються `unresolved:`, збіг із файловим placeholder, порожні/коротші за три руни та дублікати ключа. Відомий збережений рік має пріоритет над роком файла. Якщо є хоч один запит, `currentReviewCandidate` може зайняти першу позицію за позитивного ID, валідного типу й `NeedsReview=true`. Ця локальна вставка сама по собі не зупиняє пошук і не застосовує фільтр типу форми. У remote-результатах поточна typed identity завжди відфільтрована. Зовнішній каскад зупиняється після першого джерела, що додало щонайменше один новий typed ID. [SearchTMDBCandidates](../../app.go#L936) · [currentReviewCandidate](../../app.go#L1010) · [Джерела](../../app.go#L1108)
- `SearchCandidates` збирає lightweight search-відповіді відповідно до V1–V3. Точність конкретного кандидата перевіряється при додаванні, за нормалізованими текстами, вже введеними у каскад. Локальна зупинка після всієї локалі потребує exact і сумісного року. Підсумкове сортування: exact першими, відстань від заданого року ↑, popularity ↓, TV перед movie, ID ↑. Стабільний порядок зберігає перше представлення при повній рівності. Дедуплікація за типом та ID, максимум п'ять. Додані раніше локальні позиції займають місце в загальній межі. Перша помилка завершує дію, зокрема коли є локальна підказка. Порожній список можливий через порожні або відфільтровані запити/відповіді, недоступність правильного написання в запланованому каскаді або відсутність придатного локального кандидата. Неточний кандидат може бути показаний. [SearchCandidates](../../internal/tmdb/search.go#L25)
- B1 формується лише з typed TMDB-об'єкта, коли повторна AI-гіпотеза пройшла спільну перевірку й зупинилася на `filename_title_unverified`. Тип B1 має точно збігатися зі встановленим типом гіпотези, потрібні позитивний ID і назва. Зберігаються тип, ID, display назва з fallback на оригінал і рік. Підказка лежить у `movies.review_candidate` лише для unresolved. За успішного завершеного повторного циклу стара підказка може замінитися або очиститися, технічний зрив сам по собі її не замінює. Будь-який збережений positive ID очищає поле транзакційно. Відображення B1 відбувається в кінці штатного списку за вільної позиції, сумісного фільтра, відсутності дубліката та **порожнього сирого ручного вводу**. Якщо список порожній, B1 перша. Автоматичний пошук, scoring і переклад не читають підказку. [Формування](../../recognition_coordinator.go#L828) · [SQLite](../../internal/storage/review_candidate.go) · [Відбір](../../app.go#L936)
- Перевірений об'єкт може бути невидимим, якщо відхилення виникло поза B1-гілкою, тип/назва не пройшли валідацію підказки, список заповнено, користувач ввів текст, фільтр інший, зірвався штатний search або commit. Ручний точний пошук має інші пороги, тому може знайти ID, який автоматика відхилила. Попередня автоматична відмова не є блокуванням typed ID у «Варіантах». [Контроль B1](../../app_review_candidate_test.go) · [Звіт Stage 2.1](../reports/MANUAL_CANDIDATE_RECOVERY.md#stage-21)

### Дії, які змінюють або уточнюють запис

| Дія | Прийняття, запис і помилка |
| --- | --- |
| `GetTMDBCandidateDetails` | Перевіряє typed request, читає UK details для preview без credits, локального постера чи запису в SQLite. [App entry point](../../app.go#L1243) |
| `ConfirmTMDBCandidate` | Читає повні typed details. Записує вибір як manual ID, очищає review і B1. Після commit може дозавантажити постер і локалізацію у фоні з перевіркою поточних ID/типу. Невдалі деталі/запис повертають помилку. [Confirm](../../app.go#L1163) |
| `ConfirmMovieReview` | Підтверджує вже збережену пару з очікуваним ID/типом, очищає review локально. Зміна identity між показом і дією відхиляє застарілий запит. TMDB search відсутній. [SQLite guard](../../internal/storage/storage.go#L434) |
| `UpdateMovie` | Прямий маршрут. Пріоритет IMDb → TMDB URL/число → точна назва → AI за відсутності підказки. Явний ID/назва з чистим промахом чи збоєм повертає помилку. Однотипне підтвердження відомого ID без підказки чистить review. Пряма AI-верифікація за strict типом вимикає резерв A2/A3. Режим non-strict зберігає відомий контекст, конфліктна заміна лишає ID й додає `identity_conflict`. Технічна помилка верифікації зупиняє запис. [UpdateMovie](../../app.go#L1393) · [Розгалуження](../../app.go#L1417) |
| `FixSelected` | Без підказки та явного типу unresolved ідуть у первинну AI-чергу, без semantic retry. Решта йдуть прямим маршрутом. Локалізація належить до окремого наступного кроку для підтверджених записів. [FixSelected](../../app.go#L1259) |
| `RepairMetadata` | Потребує збереженого typed ID. `RefreshDetails` читає свіжі деталі за цією парою. Оновлює метадані, може перекласти окремі поля й оновити постер. Помилки доповнення можуть бути частковими попередженнями. Транзакція захищає від конкурентної зміни й зберігає identity/review. [Repair](../../app_repair.go#L24) · [SaveRepairedMovie](../../internal/storage/storage.go#L405) |

## 8. Стани запису і виконання

```mermaid
flowchart TD
    N["Новий файл: запису ще немає"] -->|"Автоматичний пошук, commit"| K["Typed identity"]
    N -->|"Unresolved, commit"| U["ID 0 + NeedsReview"]
    U -->|"B1 сформовано і записано"| B["ID 0 + NeedsReview + review_candidate"]
    U -->|"Наступний скан або ручний commit"| K
    B -->|"Підтвердження, успішний скан або ручна заміна"| K
    B -->|"Завершений цикл, підказку очищено"| U
    K -->|"Оцінка/аудит/конфлікт"| R["Typed identity + NeedsReview"]
    R -->|"Підтвердити поточний ID"| K
    R -->|"Підтвердити інший typed ID"| K
    K -->|"Repair або локалізація"| K
    R -->|"Repair або локалізація"| R
    N -.->|"STOP або невдалий commit"| E["Стан виконання без нового commit"]
    U -.->|"STOP або невдалий commit"| E
    K -.->|"Збій ручного оновлення або Repair до commit"| E
```

Це проєкція полів і commit-подій. `movies` зберігає поля, а події операції мають власні outcomes. Стрілки до typed identity допускають встановлення review у тому ж commit. [Модель](../../internal/storage/storage.go#L19) · [Лог результату](../../app_recognition_log.go)

| Стан або подія | Фактичне представлення та перехід |
| --- | --- |
| Новий файл | Немає рядка за ключем. Скан відбирає його у worklist |
| Unresolved | `tmdb_id=0`, нормалізований `NeedsReview=true`. Scan placeholder має `review_reason=unresolved`. Придатний до повторного скану |
| Unresolved із B1 | Те саме з nullable `review_candidate`. Відображення не змінює стан |
| Авто з ID | `tmdb_id>0` + `media_type`, джерело TMDB або провайдер AI, метадані й scores. Відомий ID пропускає повторне автоматичне розпізнавання |
| Typed ID із review | Той самий запис із `NeedsReview=true` і причиною. Ручне підтвердження знімає review без зміни identity |
| Вручну підтверджений / замінений | Поля тієї ж таблиці, нова або та сама typed identity. Джерело залежить від manual ID, manual title, IMDb чи AI-гілки. Історію заміни видно в події, окремого SQLite-стану «замінений» немає |
| API error | Стан виконання. Авто може зберегти unresolved за успішного batch commit. Прямий ручний TMDB_ERROR повертається до запису |
| STOP | Стан виконання. Подальші спроби зупиняються, незавершений запис не стає підтвердженим. Уже збережені batch лишаються |
| Невдалий persistence | Стан виконання, rollback транзакції. Кандидат із пам'яті та його review ще не є рядком каталогу |
| Повторний скан | Новий відбір станом на поточний каталог. Старі positive ID захищені від unresolved upsert. Semantic retry має додатковий транзакційний guard |
| Repair | Подія оновлення метаданих підтвердженої identity, review зберігається за успіху |

[Нормалізація та merge upsert](../../internal/storage/storage.go#L92) · [SaveRecognitionRetries](../../internal/storage/storage.go#L401) · [Транзакція](../../internal/storage/storage.go#L486) · [Відбір](../../app.go#L1635)

## 9. Випадки і межі доказів

Джерела журналів — `logs/app.jsonl` у робочому репозиторії (**3.0.4 dev**, 2 грудня, скан `d0721c0d-deef-4861-9ed1-19b8fce60c3f`, рядки 7–3442, SHA unknown) і в каталозі production-збірки (**3.0.5**, 3 грудня, скан `a315d3b1-6816-4ea6-8750-925ea0d8ca3f`, рядки 1591–3518). Production-журнал повідомляє базовий коміт `b3c32bc88694cfce2dbbce1d1521861143590390` і `build_dirty=true`. Звіт релізу пояснює цей прапорець підготовкою версії. `git diff` від бази збірки до контрольної ревізії показав лише документацію, версію й похідні файли пакування. [Звіт релізу](../reports/RELEASE_3_0_5.md)

`tools/analyze_logs.py` відокремив ручні дії від сканів. Кожен із двох досліджених сканів має 102 заплановані, завершені й збережені записи, 81 прийнятий через TMDB, 20 через AI, 1 unresolved і 21 позицію в AI-черзі. У 3.0.5 зафіксовано три первинні AI-пачки, чотири inference-виклики з одним 503, один semantic retry і один виклик локалізації. Спільні AI-виклики не приписано кожному члену пачки. Для production-скану аналізатор не показав розбіжностей лічильників і заповнив `scan.anomalies` порожнім об'єктом. На рівні всього багатосесійного журналу `duplicate_json_keys=2`. Для хешованих імен використано basename з відповідного архіву або старішого журналу. [Аналізатор](../../tools/analyze_logs.py) · [Архівні імена й еталони](../reports/testdata/reverse-transliteration-live-ab/cases.json)

Позначення `M/T@UK/RU/EN(q:y→t)` відповідає endpoint, locale, query, query year → target year. У стовпці витрат `S/D/A/Tr` означає search/details/alternative titles/translations. `unknown` позначає відсутню частину свідчення.

| Випадок і вихідний filename | Парсинг та впорядковані запити | Прийняття, AI, збережена identity та review | Витрати й джерело |
| --- | --- | --- | --- |
| Taking Chance · `Zabiraja.Chjensa.2009.P.DVDRip.avi` | `Zabiraja Chjensa / 2009 / movie`. EN: M з 2009→2009 і ∅→2009 для бази й `Zabiraja Chjensa P`, далі T бази без року. Потім «Забирая Чйенса» і «Забирая Чйенса П», для кожного M UK/RU з роком, M UK/RU без, T UK/RU без. Exact M EN без року для обох. Retry `Taking Chance` M→T EN без року, target 2009 | Первинна AI-пачка мала 503 і резервну порожню EN-назву, папка відсутня для rescue. Retry дістав `movie:25405`, JW файла 0,5801282 <0,85. Commit ID 0, `NeedsReview=true`. У 3.0.4 «Варіанти» втратили перевірений об'єкт. Пізніше ручне «забирая чэнса» через M→T для UK→RU→EN і підтвердження дало `movie:25405`, review=false. B1 на 3.0.5 відтворює збереження й очищення підказки в окремому офлайн-тесті | Авто 21/1/2/0 = 24. Перше відкриття «Варіантів» 8 search. Журнал 1756–2508, 3221–3266, 3443–3547. [Stage 2.1](../reports/MANUAL_CANDIDATE_RECOVERY.md#stage-21) · [B1 regression](../../app_review_candidate_test.go) |
| The Banshees of Inisherin · `Banshi.Inisherina.2022.WEB-DLRip.avi` | У 3.0.5 `Banshi Inisherina / 2022 / movie`. M EN 2022→2022 → M EN ∅→2022 → T EN ∅→2022. Retry `The Banshees of Inisherin` M→T EN ∅→2022. «Варіанти» після скану: `Banshi Inisherina` M→T EN ∅→2022, обидві відповіді порожні | Первинна Gemini 3.5 Flash отримала 503. Резервна пачка Gemini 2.5 Flash завершилася, але файл не мав придатного зіставленого слота. Причина на рівні рядка **unknown**. Retry Gemini 3.5 Flash із confidence 1 дістав `movie:674324`, JW файла 0,6941176 <0,85. Скан зберіг ID 0, `NeedsReview=true` і B1. «Варіанти» показали B1 єдиною позицією. У тій самій сесії підтверджено `movie:674324`, review=false, підказку очищено | Авто 5/1/1/0 + 1 постер = 8. «Варіанти» 2 search, confirm 1 details + 1 постер. Рядки 1601–1685, 3073–3079, 3199–3217, 3450, 3548–3565. У 3.0.4 ті самі 5 search, 1 details, 1 alias завершилися первинним AI-успіхом, JW=1, review=false (рядки 2611–2625, 2871) |
| Oculus · `Oculus 2013 BDRip.avi` | `Oculus / 2013 / movie`, один M EN 2013→2013 | `385938` (680, з них +300 diamond) випередив `157547` (321). Скан 3.0.4 зберіг `movie:385938` із `ambiguous_exact`, AI не потрібен. Пізніше ручне підтвердження зберегло еталон `movie:157547`. У старішому скані той самий хибний ID мав review=false | 1/3/0/0 = 4. Журнал 756–973, 2545, 3346, 3592. [Oculus](../reports/OCULUS_AMBIGUITY_FIX.md) |
| Rick and Morty · `S07E05. Rick and Morty (2023) WEBRip-AVC [5xUKR_ENG] [Hurtom].mkv` із журналу 3.0.0 | `Rick and Morty / 2023 / tv`, grouped TV. T EN 2023→2023, далі ∅→2023 | У другій відповіді 3.0.4 `tv:60625` за 2013 отримав −134, `tv:202282` за 2024 отримав 241 і пройшов допуск ±2 деталей. Commit `tv:202282`, review=false, AI не викликали. У 3.0.5 та сама послідовність і стан. Аудит ідентифікує результат як `Rick and Morty: The Anime`. Рік епізоду і старт серіалу мають різний зміст | 3.0.4: 2/3/1/0 = 6, рядки 1018–1428, 2560, 3368. 3.0.5: той самий обсяг + 1 постер, рядки 2193, 2215, 3022, 3462. [TV-аудит](../reports/TMDB_AI_FALLBACK_AUDIT.md) |
| Futurama S8 · `Futurama.S8E04.1080p.WEB.mkv` із журналу 3.0.0 | Після grouped TV `Futurama S8 / 0 / tv`. T EN `Futurama S8` → T EN `Futurama S8E04 WEB` → M EN `Futurama S8`. Усі ∅→∅. AI exact `Futurama`, M→T EN ∅→∅ | Авто промах. Первинна AI-назва в 3.0.4 пройшла JW=1, commit `tv:615`, review=false. Той самий маршрут і стан є в 3.0.5. Інша позиція з `Futurama` без `S8` пройшла прямий T EN | 3.0.4: 5/1/3/0 = 9, рядки 191–306, 2626–2648, 2872, 3291. 3.0.5: той самий обсяг + 1 постер, рядки 1716–1765, 3080–3087, 3218, 3400. [Історичний аудит](../reports/TMDB_AI_FALLBACK_AUDIT.md) |
| Masterplan · `Genialnyj.plan.2026.AMZN.WEB-DLRip.AVC.mkv` | `Genialnyj plan / 2026 / movie`. Записані ключі A: M EN із роком і без → T EN без року, далі «Гениалный план» M UK/RU із роком і без → T UK/RU без року → M EN exact без року → M UK «Гениальный план» без року. Target 2026 | На replay записаних відповідей спрацювала форма з м'яким знаком. Alias і translations дали окремі перевірки, typed details підтвердили `movie:1561726`, review=false, AI не потрібен. Старіший реальний скан лишив unresolved і мав окреме ручне підтвердження | Replay 11/3/1/1 = 16. [Записи й A/B](../reports/REVERSE_TRANSLITERATION_LIVE_AB.md) · [Старіший скан](../reports/REAL_RECOGNITION_VALIDATION.md) · [Mock regression](../../internal/tmdb/automatic_exact_fallback_test.go) |
| Guarding Stars · `Охрана звёзд.2026.DUB.WEB-DLRip.x264.seleZen.mkv` | `Охрана звёзд / 2026 / movie`. У 2.9.1 шість логічних спроб: «Охрана звёзд», потім `Okhrana zvyozd`, для кожної M з 2026→2026, M без року, T без року. HTTP-локалі цього файла в старому trace **unknown**. У 3.0.5 один M UK 2026→2026 | У 2.9.1 Gemini дав порожню EN-назву, rescue пропущено, збережено ID 0 із review. Ручний `Guarding Stars` знайшов і підтвердив `movie:1551025`. Причина старого промаху і вплив `ё` **unknown**. У 3.0.5 та на replay прямий результат `movie:1551025`, review=false, без AI | 2.9.1: HTTP **unknown**, рядки 458–489, автоматичний файловий trace `3fc28074`. 3.0.5: 1/1/1/0 + 1 постер = 4, рядки 2775–2777, 3047. Replay 1/1/1/0. [A/B](../reports/REVERSE_TRANSLITERATION_LIVE_AB.md) |
| Sekretnyi Agent · `Sekretnyi.Agent.2017.DUAL.BDRip.NNM-CLUB.mkv` | `Sekretnyi Agent / 2017 / movie`. EN M із роком і без для бази та `Sekretnyi Agent DUAL), T без року для бази. Потім «Секретний Агент» і «Секретний Агент ДУАЛ», кожна M UK/RU з роком, M UK/RU без, T UK/RU без. Exact M EN для обох без року. Target 2017. AI `Unlocked`, M→T EN ∅→2017 | Перші 19 search не дали прийнятого ID. AI exact пройшов із JW=1, commit `movie:291276`, review=false. У standalone A/B без inference еталонний ID лишився неприйнятим | 21/1/2/0 = 24 у журналі 1075–2137, 3097–3150, 3216, 3327. [A/B](../reports/REVERSE_TRANSLITERATION_LIVE_AB.md) |
| Англомовний контроль · `Annihilation 2018 WEBRip 1080p-LQ.mkv` | `Annihilation / 2018 / movie`. M EN 2018→2018 | Перший пошук і details дали правильний `movie:300668`, review=`ambiguous_exact` за однойменного кандидата. Без AI. Ручне підтвердження того самого ID було пізніше | 1/1/1/0 = 3. Журнал 24–188, 2517, 3308, 3553. [A/B](../reports/REVERSE_TRANSLITERATION_LIVE_AB.md) |
| IMDb-контроль · `Vrag.2013.mkv`, явна підказка `tt2316411` (mock) | Назва й 2013 є у filename, для вибору не використовуються. `/find/tt2316411` UK → `/movie/103663` UK з credits, query/target year ∅ | Mock повертає `movie:103663`, `Enemy`, 2014, типовий ручний запис без review. Тест перевіряє збережений ID/назву й відсутність текстового пошуку. Реальний контрольний скан із цим IMDb **unknown** | 1 find + 1 details у mock. [Явний IMDb](../../app_updatemovie_test.go#L463) · [IMDb в автоматичному каскаді](../../internal/tmdb/search_independence_test.go#L291) |

Послідовність і витрати Taking Chance в обох сканах збігаються до набору TMDB-категорій, однак у 3.0.5 тільки первинна AI-гіпотеза вже пройшла перевірку й зберегла `movie:25405` без review (рядки 2579–2976, 3383–3397, 3425), із одним додатковим HTTP постера проти 3.0.4. Для Oculus, Sekretnyi Agent і Annihilation у 3.0.5 підтверджено ті самі запити search, ID і review, що в 3.0.4, із одним додатковим постером на випадок (рядки 2039/3009, 2234–2806/3339–3376, 1612/2981 відповідно). Витрати по різних запусках не є A/B із контрольованими відповідями.

Для Taking Chance у 3.0.4 і для Banshees у 3.0.5 фінальна `recognition_completed` повідомила review=false при ID 0, а `recognition_saved` засвідчила review=true. У таблиці стан SQLite наведено за committed snapshot. **B1 ACCEPT** за офлайн-регресіями й зафіксованою production-послідовністю Banshees: сформовано → збережено → показано → підтверджено → очищено. Це одна сесія. Перезапуск доведено окремо тестом Taking Chance із повторним відкриттям SQLite. [Stage 2.1](../reports/MANUAL_CANDIDATE_RECOVERY.md#stage-21) · [ROADMAP](../../ROADMAP.md)

## 10. Складність, суперечності й відкриті питання

| Класифікація | Спостереження | Питання для обговорення |
| --- | --- | --- |
| Підтверджена властивість | Мовний шар одночасно впливає на кількість HTTP, display title і ранній вихід. Спочатку оцінюється тільки доступна відповідь. UK може прийняти ID до RU | Які локалі мають бути частиною identity search, а які потрібні для деталей? |
| Підтверджена властивість | A, E, X і V ділять typed HTTP, але по-різному трактують exact, рік, аліаси, помилки й переможців. A2/A3 можуть повторювати HTTP-ключі між каскадами. `claimSearchAttempt` враховує target year, навіть коли його немає в URL | Яка асиметрія потрібна редактору та AI-верифікації? |
| Підтверджений дефект на записаному випадку | У Rick and Morty TV-рік файла впливає на фільтр року старту й штраф до того, як постперевірка дозволить старіший старт. Історичний commit зберіг anime без review | Яке значення має рік у TV filename, якщо є сезон/епізод? |
| Підтверджений дефект на записаному випадку | Для Oculus еталон програє diamond і року. Прапорець `ambiguous_exact` у пізнішій реалізації сигналізує про проблему, але сам ID лишається попереднім хибним вибором | Що має бути результатом автоматичного вибору при доведеній неоднозначності? |
| Обґрунтована підозра | Alias lookup до трьох на відповідь множиться на локалі й різні запити. Локалізовані details читаються до постперевірки року й R10-A. Частину викликів може бути зроблено для кандидатів, які зрештою відхилені | Який внесок кожного класу lookup у правильні typed ID, review і вартість на репрезентативній вибірці? |
| Підтверджена властивість | Коментарі в `searchAndFetch` та `pipelineCyrillic` говорять про індекси. Код задає `language` HTTP. Теза про незалежні серверні індекси доказу не має | Чи змінює локаль множину або порядок TMDB search за однакових інших параметрів? **UNRESOLVED**, потрібен окремий контрольований експеримент |
| Суперечність із коротким описом | `RECOGNITION.md` називає фінальний ID «підтвердженим» перед локалізацією, що справедливо для AI-перекладу. Повні локалізовані TMDB details фактично отримуються до остаточної перевірки кандидата. «Перші три зі слабким збігом» означає слабкі кандидати тільки серед перших трьох позицій оригінальної видачі, як у §6 | В обговоренні розрізняти ранню перевірку identity, читання TMDB metadata й фоновий AI-переклад |
| Суперечність із коротким описом | Узагальнення про збереження першої істотної помилки діє для звичайного каскаду. Optional E поглинає нескасований збій, X ігнорує alias error, а V повертає першу помилку негайно. Вихід UK ≥140 формально окремий, але фактичні пороги A/E вже не нижчі за 150 | Які збої мають вважатися чистим промахом у кожному маршруті? |
| Підтверджена властивість | R10-A перевіряє зв'язок із файлом тільки для другої гіпотези. B1 повертає частину таких об'єктів редактору. Архівні B2/B3 та відхилене розширення транслітерації відсутні в production-гілках | Де потрібен обов'язковий доказ зв'язку з файлом і які дані можуть слугувати таким доказом? |

## 11. Перевірки та статус

Звірено релевантні ділянки 22 файлів застосунку, від Wails entry points і інвентаризації до parser, TMDB, AI, SQLite та редактора. Архівні відповіді проаналізовано офлайн за endpoint, параметрами та typed ID. У цільовому прогоні пройшли **32 тести верхнього рівня** у чотирьох Go-пакетах. Покрито exact fallback, пошукові пороги й порядок, IMDb, ambiguous identity, кореляцію AI, R10-A, B1 і SQLite, Repair та локалізацію. Перший запуск мав помилку доступу до стандартного Go-кешу. Повтор із тимчасовим кешем пройшов. Перевірено відносні посилання і їхні цілі, UTF-8/LF, переходи обох Mermaid-схем і `git diff --check`. Mermaid перевірено структурно та за текстовими гілками.

Stage 1 **ACCEPT**, B1 **ACCEPT**, B2/B3 **PARTIAL**, призупинені. Stage 2.2 передано на приймання власнику. Під час дослідження використано існуючі журнали й архіви. Нових production-запусків або live API-викликів не виконували.
