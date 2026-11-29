# R15-A. Чотиризначні назви файлів

## 1. Початковий стан

Гілка `main`, HEAD `e91a7d56bd3d89fa17ab1af252b219bb451265b2`. Початковий `git status --short` порожній. Файл `1917.mkv` дав порожній `CleanTitle`, `Year=1917` і 0 typed search. A використовує parser.go із HEAD, B підміняє його через Go overlay. Тести й фікстури однакові.

## 2. Першопричина

- `ParseFilename` знімає `.mkv` через `reExt`. `normalizeYearLikeTokens` залишає `1917` без змін. `reYear` знаходить весь токен, тому `manualYear=1917`. [Парсер](../../internal/tmdb/parser.go#L38), [reYear](../../internal/tmdb/models.go#L5)
- У `go-ptn v1.0.0` шаблон року захоплює весь рядок. `ptn.Parse` встановлює `startIndex=4` при `endIndex=4` і повертає `info.Year=1917`, `info.Title=""`, `info.IsMovie=true` без помилки. Перевірку прямого виклику додано до тесту. [Залежність](../../go.mod#L8), [Тест](../../internal/tmdb/r15a_numeric_title_test.go#L16)
- Парсер бере ненульовий `info.Year`. `cleanFallback` викликається лише при помилці або `nil` від `go-ptn`. Відновлення числового префікса після `cleanResidual` потребує щонайменше двох токенів року. Тут є один. [Результат парсингу](../../internal/tmdb/parser.go#L87)
- `FetchFromParsed` після можливої спроби IMDb виходить при порожній назві до `runPipeline`. Навіть без раннього виходу fallback із сирого імені вилучив би `1917` через `reYear`. У B кандидат приходить через перший `add(cleanReleaseTitle(ptnTitle, filename))`, який приймає чотири символи. [Ранній вихід](../../internal/tmdb/client.go#L270), [Кандидати](../../internal/tmdb/search.go#L1172)

## 3. Реалізовані зміни

Експериментальний B після виділення `OriginalName`, `ParentDir` та IMDb ID перевіряє, що `reExt` зняв відеосуфікс, а решта basename складається з рівно чотирьох ASCII-цифр. Він повертає цю назву з `Year=0`, типом `movie` та `TitleLang=latin`. Код B відхилено після A/B. У репозиторії залишено діагностичний тест і звіт.

Зміни лише ручного року недостатньо, бо `go-ptn` усе ще повертає порожню назву. Відновлення будь-якого порожнього числового заголовка охопило б також голі рядки, зокрема папки-роки. Зміна загального `reYear` чи генерації fallback розширила б вплив на штатні релізи. Для цих альтернатив окремий A/B не виконувався.

Для відтворення B скопіюйте `internal/tmdb/parser.go` з базового HEAD до тимчасової папки. Перед `ParseFilename` додайте декларацію:

```go
var reNumericTitle = regexp.MustCompile("^[0-9]{4}$")
```

На початку `ParseFilename` виділіть basename перед зняттям суфікса:

```go
base := filepath.Base(fullPath)
name := reExt.ReplaceAllString(base, "")
```

Після блоку з `reIMDB.FindString` вставте:

```go
if name != base && reNumericTitle.MatchString(name) {
	result.CleanTitle = name
	result.MediaType = MediaTypeMovie
	result.TitleLang = TitleLangLatin
	return result
}
```

Виконайте `gofmt` копії. Створіть `$overlay` як шлях до Go overlay JSON з однією заміною `{"Replace":{"<абсолютний шлях до internal/tmdb/parser.go>":"<абсолютний шлях до копії>"}}`.

## 4. A/B — парсинг

`""` означає порожню назву. `OriginalName` та `MediaType` збіглися в A і B.

| Вхід | OriginalName A = B | Тип A = B | CleanTitle A | Year A | CleanTitle B | Year B |
| --- | --- | --- | --- | ---: | --- | ---: |
| `1917.mkv` | `1917` | movie | `""` | 1917 | `1917` | 0 |
| `1984.mp4` | `1984` | movie | `""` | 1984 | `1984` | 0 |
| `2012.avi` | `2012` | movie | `""` | 2012 | `2012` | 0 |
| `2000.mov` | `2000` | movie | `""` | 2000 | `2000` | 0 |
| `1917.MKV` | `1917` | movie | `""` | 1917 | `1917` | 0 |
| `1917` | `1917` | movie | `""` | 1917 | `""` | 1917 |
| `1917.txt` | `1917.txt` | movie | `txt` | 1917 | `txt` | 1917 |
| `3000.mkv` | `3000` | movie | `3000` | 0 | `3000` | 0 |
| `1917.2019.mkv` | `1917.2019` | movie | `1917` | 2019 | `1917` | 2019 |
| `Room.237.2012.mkv` | `Room.237.2012` | movie | `Room 237` | 2012 | `Room 237` | 2012 |
| `Signal.2016.1080p.WEB-DL.x264.mkv` | `Signal.2016.1080p.WEB-DL.x264` | movie | `Signal` | 2016 | `Signal` | 2016 |
| `Signal.2O16.mkv` | `Signal.2O16` | movie | `Signal` | 2016 | `Signal` | 2016 |
| `Signal.S01E02.mkv` | `Signal.S01E02` | tv | `Signal` | 0 | `Signal` | 0 |
| `2019/Signal.mkv` | `Signal` | movie | `Signal` | 0 | `Signal` | 0 |
| `tt1234567/1917.mkv` | `1917` | movie | `""` | 1917 | `1917` | 0 |

В обох версіях `ParentDir=2019` для `2019/Signal.mkv`. Для останнього рядка `ParentDir=tt1234567` та `IMDBID=tt1234567`.

## 5. A/B — HTTP

Фактичний порядок GET до `/3` наведено без ключа фікстури. `D(id)` означає три послідовні GET `/movie/{id}?append_to_response=credits&language=...` для `uk-UA`, `ru-RU`, `en-US`.

| Фікстура | Typed A → B | Усі HTTP A → B | Послідовність A | Послідовність B |
| --- | ---: | ---: | --- | --- |
| `1917.mkv`, правильний результат | 0 → 1 | 0 → 4 | порожньо | `/search/movie?language=en-US&query=1917` → D(101) |
| `1917.mkv`, тільки чужий однойменний | 0 → 1 | 0 → 4 | порожньо | `/search/movie?language=en-US&query=1917` → D(102) |
| `1917.mkv`, обидва однойменні | 0 → 1 | 0 → 4 | порожньо | `/search/movie?language=en-US&query=1917` → D(102) |
| `1917.mkv`, порожня відповідь | 0 → 2 | 0 → 2 | порожньо | `/search/movie?language=en-US&query=1917` → `/search/tv?language=en-US&query=1917` |
| `1917.2019.mkv`, окремий рік | 1 → 1 | 4 → 4 | `/search/movie?language=en-US&query=1917&year=2019` → D(101) | як A |
| `2019/Signal.mkv`, папка-рік | 2 → 2 | 2 → 2 | `/search/movie?language=en-US&query=Signal` → `/search/tv?language=en-US&query=Signal` | як A |
| `tt1234567/1917.mkv`, IMDb знайдено | 0 → 0 | 4 → 4 | `/find/tt1234567?external_source=imdb_id&language=uk-UA` → D(101) | як A |
| Разом | **3 → 8** | **10 → 24** | | |

## 6. A/B — identity

ID 101 і 102 синтетичні. Клієнт не отримує оракул фікстури. Значення стану знято з `MovieInfo`. Тире означає, що клієнт повернув `nil`.

| Фікстура | Оракул | ID A | ID B | NeedsReview / ReviewReason A | NeedsReview / ReviewReason B |
| --- | --- | --- | --- | --- | --- |
| Правильний результат | movie:101 | unresolved | movie:101 | — | `false / ""` |
| Тільки чужий однойменний | movie:101 | unresolved | **movie:102** | — | `false / ""` |
| Обидва однойменні | movie:101 | unresolved | **movie:102** | — | `false / ""` |
| Порожня відповідь | movie:101 | unresolved | unresolved | — | — |
| Окремий рік | movie:101 | movie:101 | movie:101 | `false / ""` | `false / ""` |
| Папка-рік | unresolved | unresolved | unresolved | — | — |
| IMDb знайдено | movie:101 | movie:101 | movie:101 | `false / ""` | `false / ""` |

Правильно встановлені identity **2 → 3**, хибні **0 → 2**, unresolved **5 → 2**, з них один очікуваний в обох версіях. Жоден повернутий ID не мав `NeedsReview` або `AmbiguousExact`. За кодом координатор ставить додатний ID у чергу збереження та переносить прапорці огляду. R15-A вимірював клієнт, запис цих фікстур у SQLite не запускався. [Обробка результату](../../recognition_coordinator.go#L302), [Перенесення прапорців](../../recognition_coordinator.go#L1067)

## 7. Негативні сценарії

- Обидва твори мають точні `title` та `original_title` `1917`, тип `movie` та різні роки випуску. Файл не має незалежного року. При `Year=0` перевірка року одразу пропускає кандидата. Єдиний чужий результат проходить за точною назвою. Коли повернуто обидва твори, бали 245 і 265, бо чужий результат популярніший. Різниця 20 перевищує вікно 10 для позначки неоднозначності. [Перевірка року](../../internal/tmdb/client.go#L469), [Неоднозначність](../../internal/tmdb/search.go#L848), [Популярність](../../internal/tmdb/search.go#L1008)
- Контракт B вимагає рівно чотири цифри перед підтримуваним відеосуфіксом. Голий рядок `1917` може означати назву або папку-рік і проходить чинний розбір. `.txt` виходить за межі відеосуфіксів. Папка `2019` не додає запиту та не надає року файлу. IMDb ID у шляху зберігає пріоритет. Окремий рік у `1917.2019.mkv` зберігає штатний фільтр. `2O16`, технічні та TV-маркери проходять штатний розбір.
- Виявлені регресії B стосуються двох хибних identity. У контрольних фікстурах розбору та маршрутизації інших відмінностей поза запланованою зміною не зафіксовано.

## 8. Регресійні перевірки

Усі відповіді TMDB надійшли з локального транспорту. Змінні live opt-in були відсутні. Після відмови доступу до стандартного `GOCACHE` команди повторено з кешем Go в тимчасовій папці та `GOPROXY=off`. Для R14 `$list` вказує на [синтетичний TSV](../../internal/tmdb/testdata/r14_synthetic.tsv), `$report` на окремий новий тимчасовий JSON.

| Команда чи перевірка | Статус | Фактичний результат |
| --- | --- | --- |
| `go test ./internal/tmdb -run '^TestR15A' -v -count=1`, A, перша спроба | FAIL | Go не отримав доступу до стандартного кешу. Тести не стартували. |
| Та сама команда з тимчасовим `GOCACHE`, перший запуск тестів | FAIL | Початкові очікування для `1917.txt` та одноразового запиту деталей розійшлися з чинним контрактом A. Для контрольного `.txt` зафіксовано `CleanTitle=txt`, для числових деталей повний мовний водоспад. Оракул identity лишився той самий. |
| `go test ./internal/tmdb -run '^TestR15A' -v -count=1`, A, фінальний прогін | PASS | 15 парсерних і 7 HTTP/identity-фікстур. |
| `go test "-overlay=$overlay" ./internal/tmdb -run '^TestR15A' -v -count=1 -args -r15a-parser-fix`, B | PASS | Ті самі 22 фікстури. Тест відтворив два хибні ID в B, тому перевірка безпеки зміни має результат FAIL. |
| `go test ./internal/tmdb -count=1` | PASS | `ok movielist-app/internal/tmdb 7.753s`. |
| `go test "-overlay=$overlay" ./internal/tmdb -count=1 -args -r15a-parser-fix`, B | PASS | `ok movielist-app/internal/tmdb 6.353s`. |
| `go test -v -count=1 -timeout=75s`, діагностичний прогін кореневого пакета | FAIL | Додатковий короткий запуск вичерпав власний ліміт під час `TestR10ASemanticRetryAB/8_plus_2`. Стек показав очікування лімітера на локальних фікстурах. |
| `go test ./... -count=1` | PASS | 10 пакетів. Кореневий пакет завершився за 304.415 с зі штатним таймаутом. |
| `go vet ./...` | PASS | Код виходу 0, без діагностик. |
| `go test "-overlay=$overlay" . ./internal/tmdb -run '^(TestR13A\|Test.*Cancel)' -v -count=1`, B | PASS | Обидва тести R13-A і 17 тестів скасування. |
| `go test ./internal/tmdb -run '^TestR14' -v -count=1 -args -r14-input $list -r14-output $report`, A | PASS | Усі чотири тести R14-A, включно з генерацією JSON. |
| Та сама команда R14 з `"-overlay=$overlay"` після `go test`, B | PASS | Усі чотири тести R14-A, включно з генерацією JSON в окремий файл. |
| `gofmt -w` і `gofmt -l` для нового тесту та копії парсера | PASS | Після форматування список порожній. |
| `git diff --check` і перевірка нових файлів поза індексом | PASS | Без помилок пробілів. |
| Перевірка звіту за журналами A/B | PASS | Заповнено 12 розділів. Перевірено 14 посилань, 15 рядків парсингу і 14 спостережень identity. Усі три файли мають UTF-8 без BOM і LF. |
| Live TMDB, live Groq та локальний cleanup БД | SKIPPED | Opt-in вимкнені за межами завдання. Це `TestChecklistLiveTMDB`, `TestLiveGroqModelCatalog`, `TestLiveGroqRecognition`, `TestLiveGroqMetadataTranslation` і `TestChecklistLiveModelsCleanup`. |
| `TestR12ATitleSearchAB` | SKIPPED | Окремий експеримент R12-A потребує свого overlay та `MOVIELIST_R12A_VARIANT`. |
| Production scan і production SQLite | SKIPPED | За межами завдання. |

## 9. Вплив на архітектуру

B додавав один регулярний вираз і одну ранню гілку. Diff експерименту мав **11 доданих і 1 вилучений рядок** у `parser.go`. Поля назви, типу й мови присвоювалися ранньою гілкою окремо від загального розбору. У робочому дереві **0 змінених рядків production Go**. Тести повторно використовують локальний транспорт та утиліти R2. Кешів, пакетів і нових production-абстракцій експеримент не додавав.

## 10. Залишкові ризики

Підтверджено, що B відновлює пошук, а одинична точна TMDB-відповідь може вказувати на чужий фільм. Через відхилення B дефект A для `1917.mkv` залишається. Частота таких колізій на реальних даних, поведінка живого TMDB та якість повного скану лишаються невідомими.

## 11. Git

HEAD `e91a7d56bd3d89fa17ab1af252b219bb451265b2`, гілка `main`. Нові файли залишено без індексації. Звичайний `git diff --stat` охоплює редагований журнал. Commit, push і PR не виконувалися.

```text
 M docs/reports/RECOGNITION_REFACTOR_EXPERIMENTS.md
?? docs/reports/R15A_NUMERIC_TITLE_FIX.md
?? internal/tmdb/r15a_numeric_title_test.go
```

`git diff --stat` показав 1 редагований файл і 4 додані рядки в `docs/reports/RECOGNITION_REFACTOR_EXPERIMENTS.md`. Два записи з `??` вище є новими файлами.

## 12. Рішення

**REJECT.** B відновив штатний typed search за `1917` без року й додав одну правильну identity, але також автоматично повернув дві нові хибні identity без прапорця огляду. Виправлення парсера достатньо для формування запиту. Для безпечного автоматичного підтвердження потрібна додаткова перевірка identity.

Мінімальна пропозиція для окремої перевірки має зберегти числову назву для пошуку та вимагати незалежний доказ перед записом ID для чотиризначного відеофайла без року. Явний IMDb/TMDB ID або ручний вибір кандидата можуть надати такий доказ. За браку даних файл лишається unresolved, а кандидати доступні для ручного підтвердження. Підняття `NeedsReview` саме по собі залишає додатний ID у каталозі. Пропозиція залишилася неперевіреною.
