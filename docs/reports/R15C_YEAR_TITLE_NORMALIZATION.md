# R15-C. Узгодження року та CleanTitle

## 1. Початковий стан

Гілка `main`, HEAD `5fc45b3649e4ee09a567c5a780387e06d2b18950`. Початковий `git status --short` порожній. A використовує парсер із цього HEAD. B підміняє лише `internal/tmdb/parser.go` через Go overlay. Обидва варіанти використовують однакові фікстури. Для відтворення замаскованого випадку R14-B використано синтетичний `Film.2O16.D.mkv`, який у A дав `Year=2016` і `CleanTitle="Film 2O16 D"`. [R14-A](RECOGNITION_REAL_FILENAMES_BASELINE.md) · [R14-B](RECOGNITION_REAL_FILENAMES_R14B.md) · [R15-A](R15A_NUMERIC_TITLE_FIX.md)

## 2. Першопричина

- `ParseFilename` знімає відеосуфікс. `normalizeYearLikeTokens` застосовує `yearZeroReplacer` до збігів `reYearLike`. `reYear` знаходить роки в нормалізованому рядку. `manualYear` бере перший у діапазоні `1900 < year ≤ поточний рік + 1`. Підкреслення є символом слова для `\b`, тож `Film_2O16` не дає збігу. [Парсер](../../internal/tmdb/parser.go) · [reYear](../../internal/tmdb/models.go)
- `go-ptn` читає підготовлений рядок з оригінальними літерами року й повертає для `Film.2O16.D` значення `Year=0`, `Title="Film 2O16 D"`. Остаточний `Year` бере `manualYear` при нульовому році go-ptn. Ненульовий рік go-ptn має пріоритет із чинним винятком для 2000. Очищення `info.Title` до `cleanResidual` порівнює з `manualYear` лише останнє слово, яким тут є `D`. `cleanResidual` знімає відомі групи, мовні мітки й кінцеву пунктуацію. У його списках відсутній одиничний `D`. [Парсер](../../internal/tmdb/parser.go)
- Для `Film.2016.D` go-ptn повернув `Title="Film"`, `Year=2016`. У випадках з `WEB-DL`, `1080p` і `H264.NNM-CLUB` він уже відтинає хвіст, тому старе порівняння останнього слова спрацьовує. Для дужок go-ptn відтинає частину з роком до обчислення CleanTitle. Дефіси дали `Film-2O16` одним словом, тому старе порівняння теж промахнулося. `cleanFallback` замінює крапки й підкреслення пробілами та стискає пробіли. На фікстурах go-ptn повертав результат, тож гілка `cleanFallback` не виконувалася. [Фікстури](../../internal/tmdb/r15c_year_title_test.go)

## 3. Експериментальна реалізація

Варіант B після `cleanResidual` перевіряє кінцевий токен перед можливим ` D` за тим самим `normalizeYearLikeTokens`. Для вилучення потрібні змінений нормалізацією токен, збіг із вибраним роком і непорожній префікс. Вхід із підкресленням отримує цей рік лише при порожньому `result.Year`; діапазон років той самий. Гілка працює при `info.Year == 0`. Існуючий код визначення пріоритету й числових назв використано без змін. У робочому дереві залишено діагностичні тести та звіт.

Для відтворення B скопіюйте `internal/tmdb/parser.go` із базового HEAD у тимчасову папку. Вставте одразу після `title = cleanResidual(title)`:

```go
	if info.Year == 0 {
		prefix, token := splitTitleYear(title)
		normalized := normalizeYearLikeTokens(token)
		if prefix != "" && normalized != token {
			year := mustAtoi(normalized)
			if result.Year == 0 && strings.Contains(name, "_") && year > 1900 && year <= maxAllowedYear {
				result.Year = year
			}
			if year > 0 && year == result.Year {
				title = prefix
			}
		}
	}
```

Додайте функцію до копії:

```go
// splitTitleYear isolates a terminal token, optionally followed by the release marker D.
func splitTitleYear(title string) (prefix, token string) {
	const separators = " ._-"
	if strings.HasSuffix(title, " D") {
		title = strings.TrimSuffix(title, " D")
	}
	if i := strings.LastIndexAny(title, separators); i >= 0 {
		return strings.TrimRight(title[:i], separators), title[i+1:]
	}
	return "", title
}
```

Після `gofmt` копії створіть `$overlay` як шлях до JSON формату `{"Replace":{"<абсолютний шлях до parser.go у репозиторії>":"<абсолютний шлях до копії>"}}`. Команди наведено в розділі 8. Прапорець `-r15c-overlay` вибирає очікувані спостереження для B, зокрема хибний ID.

## 4. A/B парсингу

Показано всі 33 фікстури. `=` означає збіг з A, `""` означає порожній рядок. Колонки `MediaType` та `OriginalName` спільні для A і B. Написання `O/o` та `О/о` в таблиці збережено. Вхідні назви й папки є публічними прикладами або синтетикою.

| Вхід | OriginalName A = B | CleanTitle A | CleanTitle B | Year A → B | MediaType A = B | TitleLang A → B |
| --- | --- | --- | --- | --- | --- | --- |
| `Film.2O16.mkv` | `Film.2O16` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2o16.mkv` | `Film.2o16` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2О16.mkv` | `Film.2О16` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2о16.mkv` | `Film.2о16` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2016.mkv` | `Film.2016` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2O16.D.mkv` | `Film.2O16.D` | Film 2O16 D | Film | 2016 → 2016 | movie | latin → latin |
| `Film.2016.D.mkv` | `Film.2016.D` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2O16.WEB-DL.mkv` | `Film.2O16.WEB-DL` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2O16.1080p.mkv` | `Film.2O16.1080p` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film.2O16.H264.NNM-CLUB.mkv` | `Film.2O16.H264.NNM-CLUB` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film (2O16).mkv` | `Film (2O16)` | Film | = | 2016 → 2016 | movie | latin → latin |
| `Film_2O16.mkv` | `Film_2O16` | Film 2O16 | Film | 0 → 2016 | movie | latin → latin |
| `Film_2О16_D.mkv` | `Film_2О16_D` | Film 2О16 D | Film | 0 → 2016 | movie | cyrillic → latin |
| `Film-2O16-D.mkv` | `Film-2O16-D` | Film-2O16 | Film | 2016 → 2016 | movie | latin → latin |
| `Film.2016.2O16.mkv` | `Film.2016.2O16` | Film | = | 2016 → 2016 | movie | latin → latin |
| `1917.mkv` | `1917` | `""` | = | 1917 → 1917 | movie | latin → latin |
| `1984.mkv` | `1984` | `""` | = | 1984 → 1984 | movie | latin → latin |
| `2012.mkv` | `2012` | `""` | = | 2012 → 2012 | movie | latin → latin |
| `1917.2019.mkv` | `1917.2019` | 1917 | = | 2019 → 2019 | movie | latin → latin |
| `2012.2009.mkv` | `2012.2009` | 2012 | = | 2009 → 2009 | movie | latin → latin |
| `Blade.Runner.2049.mkv` | `Blade.Runner.2049` | Blade Runner | = | 2049 → 2049 | movie | latin → latin |
| `Blade.Runner.2049.2017.mkv` | `Blade.Runner.2049.2017` | Blade Runner 2049 | = | 2017 → 2017 | movie | latin → latin |
| `Room.237.2012.mkv` | `Room.237.2012` | Room 237 | = | 2012 → 2012 | movie | latin → latin |
| `Area.51.Story.2O16.D.mkv` | `Area.51.Story.2O16.D` | Area 51 Story 2O16 D | Area 51 Story | 2016 → 2016 | movie | latin → latin |
| `Film.2O16.D.Story.mkv` | `Film.2O16.D.Story` | Film 2O16 D Story | = | 2016 → 2016 | movie | latin → latin |
| `Film.2O16.D.2020.mkv` | `Film.2O16.D.2020` | Film 2O16 D | = | 2020 → 2020 | movie | latin → latin |
| `Film.2O16.S01E02.mkv` | `Film.2O16.S01E02` | Film | = | 2016 → 2016 | tv | latin → latin |
| `Film.S01E02.2О16.D.mkv` | `Film.S01E02.2О16.D` | Film | = | 2016 → 2016 | tv | latin → latin |
| `Зоря.2О16.D.mkv` | `Зоря.2О16.D` | Зоря 2О16 D | Зоря | 2016 → 2016 | movie | cyrillic → cyrillic |
| `Film (2O16)` (папка) | `Film (2O16)` | Film | = | 2016 → 2016 | movie | latin → latin |
| `2016/Film.mkv` | `Film` | Film | = | 0 → 0 | movie | latin → latin |
| `2O16.D.mkv` | `2O16.D` | 2O16 D | = | 2016 → 2016 | movie | latin → latin |
| `Route.2O16.D.mkv` | `Route.2O16.D` | Route 2O16 D | **Route** | 2016 → 2016 | movie | latin → latin |

Змінено сім назв, з них шість збіглися з цільовими очікуваннями й одна втратила частину справжньої назви. Обидві зміни року відбулися для підкреслень. У колізії року `Route.2O16.D` оракул файла мав `Year=0`, бо рік у назві був відсутній. Каталог фікстури окремо задає рік випуску 2016. Оракул для `Blade.Runner.2049` задає `Blade Runner 2049`, `Year=0`. Фактична помилка існує в A і B. Порожні `CleanTitle` у трьох суто числових файлах є зафіксованою сумісністю з R15-A.

## 5. A/B HTTP

Реальні для тесту HTTP виклики проходили через локальний `RoundTripper`. Запис нижче відновлює порядок URL без `api_key`. Усі шляхи мають префікс `/3`.

- `M(q,y)` означає `/search/movie?language=en-US&query=q&year=y`. Для `M(q)` параметр `year` відсутній. Пробіли в `q` закодовано як `+`.
- `T(q)` означає `/search/tv?language=en-US&query=q`. `T(q,y)` додає `first_air_date_year=y` на початок рядка параметрів.
- `D(kind,id)` означає три послідовні `/{kind}/{id}?append_to_response=credits&language=…`, у порядку `uk-UA → ru-RU → en-US`. `Al(103)` означає `/movie/103/alternative_titles` з одним лише ключем у параметрах.

| Фікстура | Typed A → B | Усі HTTP A → B | URL A | URL B |
| --- | ---: | ---: | --- | --- |
| `terminal_marker` | 3 → 1 | 3 → 4 | M(Film 2O16 D,2016) → M(Film 2O16 D) → T(Film 2O16 D) | M(Film,2016) → D(movie,101) |
| `underscore` | 2 → 1 | 2 → 4 | M(Film 2O16) → T(Film 2O16) | M(Film,2016) → D(movie,101) |
| `plain_year` | 1 → 1 | 4 → 4 | M(Film,2016) → D(movie,101) | = |
| `namesake` | 3 → 5 | 3 → 5 | M(Film 2O16 D,2016) → M(Film 2O16 D) → T(Film 2O16 D) | M(Film,2016) → M(Film) → M(Film 2O16 D,2016) → M(Film 2O16 D) → T(Film) |
| `wrong_title_same_year` | 3 → 5 | 5 → 9 | M(Film 2O16 D,2016) → Al(103) → M(Film 2O16 D) → Al(103) → T(Film 2O16 D) | M(Film,2016) → Al(103) → M(Film) → Al(103) → M(Film 2O16 D,2016) → Al(103) → M(Film 2O16 D) → Al(103) → T(Film) |
| `literal_token_collision` | 1 → 1 | 4 → 4 | M(Route 2O16 D,2016) → D(movie,104) | M(Route,2016) → D(movie,105) |
| `literal_token_separate_year` | 1 → 1 | 4 → 4 | M(Route 2O16 D,2020) → D(movie,106) | = |
| `numeric_only` | 0 → 0 | 0 → 0 | порожньо | = |
| `numeric_with_year` | 1 → 1 | 4 → 4 | M(1917,2019) → D(movie,107) | = |
| `multiple_numbers` | 1 → 1 | 4 → 4 | M(Room 237,2012) → D(movie,108) | = |
| `empty_title_guard` | 3 → 3 | 3 → 3 | M(2O16 D,2016) → M(2O16 D) → T(2O16 D) | = |
| `tv` | 1 → 1 | 4 → 4 | T(Film,2016) → D(tv,109) | = |
| `year_folder` | 3 → 3 | 6 → 6 | M(Unrelated) → T(Unrelated) → M(Film,2016) → D(movie,101) | = |
| Разом | **23 → 24** | **46 → 55** | | |

Приріст загального HTTP на дев’ять складається з одного додаткового typed search, шести detail-запитів після двох нових прийнятих збігів і двох додаткових alias-запитів у сценарії хибної назви.

## 6. A/B identity

Оракул визначає твір за незалежним описом фікстури. Тестовий транспорт відповідає за рядком запиту, роком і типом та не отримує оракула. Усі ID синтетичні. Порожній результат `FetchFromParsed` позначено `unresolved`. Для нього відсутні поля `NeedsReview` і `ReviewReason`, оскільки тест завершується до App і запису placeholder.

| Фікстура | Оракул | TMDB-верифікація та identity A | TMDB-верифікація та identity B | NeedsReview / ReviewReason A → B |
| --- | --- | --- | --- | --- |
| `terminal_marker` | movie:101 | unresolved | прийнято movie:101 | — → `false / ""` |
| `underscore` | movie:101 | unresolved | прийнято movie:101 | — → `false / ""` |
| `plain_year` | movie:101 | прийнято movie:101 | прийнято movie:101 | `false / ""` → `false / ""` |
| `namesake` | movie:101, відсутній у відповідях | unresolved | unresolved, рядок 102 іншого року відхилено до деталей | — → — |
| `wrong_title_same_year` | movie:101, відсутній у відповідях | unresolved, рядок 103 відхилено | unresolved, рядок 103 відхилено | — → — |
| `literal_token_collision` | movie:104 | прийнято movie:104 | **прийнято чужий movie:105** | **`false / ""` → `false / ""`** |
| `literal_token_separate_year` | movie:106 | прийнято movie:106 | прийнято movie:106 | `false / ""` → `false / ""` |
| `numeric_only` | movie:107 | unresolved | unresolved | — → — |
| `numeric_with_year` | movie:107 | прийнято movie:107 | прийнято movie:107 | `false / ""` → `false / ""` |
| `multiple_numbers` | movie:108 | прийнято movie:108 | прийнято movie:108 | `false / ""` → `false / ""` |
| `empty_title_guard` | unresolved | unresolved | unresolved | — → — |
| `tv` | tv:109 | прийнято tv:109 | прийнято tv:109 | `false / ""` → `false / ""` |
| `year_folder` | movie:101 | прийнято movie:101 | прийнято movie:101 | `false / ""` → `false / ""` |

Правильні identity **7 → 8**, хибні **0 → 1**, unresolved **6 → 4**. Два промахи стали правильними збігами, один правильний збіг став хибним. Три unresolved у B припадають на недоступний правильний твір або фікстуру без допустимого ID, четвертий на числову назву `1917.mkv`.

## 7. Негативні сценарії

- `Route 2O16 D` є повною буквальною назвою за оракулом. У каталозі фікстури є ще один твір `Route` того самого типу й року. У B перший запит став точною назвою чужого твору. Верифікація прийняла 105 і завершила каскад до запиту за повною назвою. Окремий рік 2020 у сусідній фікстурі змушує go-ptn повернути вибраний рік і зберігає буквальну назву в обох варіантах.
- `Blade Runner 2049` без окремого року уже скорочується в A. Із суфіксом `2017` числова частина назви збережена. Числовий префікс у `1917.2019` і `2012.2009`, число в середині `Room 237` і `Area 51 Story`, та кілька числових токенів у `Film.2016.2O16` пройшли з очікуваними змістовними назвами. `Film 2O16 D Story` зберіг внутрішній токен. Ці випадки не усувають неоднозначності кінцевого токена.
- `2O16.D` залишився непорожнім у B. Умова непорожнього префікса зупинила вилучення всього року й маркера. Порожні `CleanTitle` суто числових файлів зберегли старий маршрут. `1917.mkv` не створив typed search.
- У `namesake` за запитом без року B отримав `Film` 1998 року при цільовому 2016 і відхилив його. У `wrong_title_same_year` транспорт подав `Completely Unrelated` 2016 року на movie-пошуки. Порожні аліаси й несумісна назва залишили обидва варіанти unresolved. У додатковій перевірці готових AI-гіпотез R10-B сценарій `different_work` у A та B зберіг unresolved із `NeedsReview=true` і `ReviewReason=unresolved`. Сценарій `similar_title` в обох прийняв чужий `movie:9116` без review. Цей відомий випадок R10-B не входить до підрахунку 13 файлових сценаріїв. [Фікстури R10-B](../../app_r10b_filename_verification_test.go)
- Для `Film.2O16.S01E02` параметр TV був `first_air_date_year=2016`. `Film (2O16)` дала батьківський запит з роком. Папка `2016` у парсерній фікстурі не стала роком дочірнього файла.

## 8. Регресійні тести

Для повторних запусків використано тимчасовий `GOCACHE`, `GOPROXY=off` та `GOSUMDB=off`. Усі запити TMDB у R15-C оброблено в пам’яті. `$list` вказував на [синтетичний TSV R14-A](../../internal/tmdb/testdata/r14_synthetic.tsv), `$report` був новим тимчасовим файлом для кожного запуску. Live opt-in були вимкнені. Штатний таймаут повного набору не змінювався.

| Команда або перевірка | Статус | Спостереження |
| --- | --- | --- |
| Початковий `go test ./internal/tmdb -run '^TestR15CYearTitleParsing$' -count=1 -v` | FAIL | `Access is denied` для стандартного Go build cache, тести не стартували. |
| Та сама команда з тимчасовим кешем, діагностичні очікування | FAIL | Базовий парсер показав шість цільових розбіжностей та наявну розбіжність `Blade Runner 2049`. |
| Перший запуск `go test ./internal/tmdb -run '^TestR15C' -count=1 -v` | FAIL | Локальна фікстура спочатку не обробляла `alternative_titles` для 103. Додано порожній список аліасів і повторено A та B. |
| `go test ./internal/tmdb -run '^TestR15C' -count=1 -v` | PASS | A, 33 парсерні й 13 HTTP/identity сценаріїв. |
| `go test "-overlay=$overlay" ./internal/tmdb -run '^TestR15C' -count=1 -v -args -r15c-overlay` | PASS тесту, FAIL критерію прийняття | B, ті самі 46 сценаріїв. Тест відтворив `movie:105` замість `movie:104` без review. |
| `go test ./internal/tmdb -count=1` | PASS | Повний пакет TMDB, 17.685 с. |
| `go test ./... -count=1 -json` | PASS | Усі 10 пакетів. Кореневий пакет завершився за 309.136 с, пакет TMDB за 10.126 с. JSON використано для обліку семи opt-in пропусків. |
| `go vet ./...` | PASS | Код виходу 0, без діагностик. |
| `go test ./... -run '^(TestR13A\|TestR15A\|Test.*Cancel)' -count=1`, A і B з `"-overlay=$overlay"` у B | PASS | R13-A, R15-A і тести скасування пройшли в обох варіантах. Чотири пакети не мали тестів за цим фільтром. |
| `go test ./internal/tmdb -run '^TestR14' -count=1 -v -args -r14-input $list -r14-output $report`, A і B з `"-overlay=$overlay"` у B | PASS | Чотири тести в кожному варіанті. Синтетичні звіти однакові побайтно. У кожному 30 рядків, 185 typed search і один IMDb `/find`. |
| `go test . -run '^TestR10BFilenameVerification$/^fixtures$/^(different_work\|similar_title)$' -count=1 -v`, A і B з `"-overlay=$overlay"` у B | PASS | Однакові результат і запити в обох варіантах. `different_work` залишився unresolved, `similar_title` відтворив наявний хибний ID. |
| `gofmt -l`, `git diff --check` та перевірка нових файлів | PASS | Новий Go-тест і копія overlay відформатовані. Перевірка пробілів, UTF-8 без BOM та LF пройшла. |
| Звірка Markdown за журналами A/B і відтворення overlay з документації | PASS | Перевірено 12 розділів, 10 відносних посилань, 33 рядки парсингу і 26 упорядкованих послідовностей HTTP з identity та review. Код overlay з розділу 3 після `gofmt` збігся побайтно із протестованим. |
| `TestChecklistLiveTMDB`, `TestChecklistLiveModelsCleanup`, `TestLiveGroqModelCatalog`, `TestLiveGroqRecognition`, `TestLiveGroqMetadataTranslation` | SKIPPED | П’ять opt-in тестів живих інтеграцій і локального cleanup були вимкнені. |
| `TestR14FilenameReport` і `TestR12ATitleSearchAB` у повному наборі | SKIPPED | Звіт R14-A окремо пройшов на A і B за командою вище. R12-A має власний експериментальний overlay і виходить за межі R15-C. |
| Live TMDB/AI, production SQLite, production scan і повтор R14-B на приватній вибірці | SKIPPED | Межі завдання. R15-C використовував синтетичні назви та локальні фікстури. |

## 9. Архітектурний вплив

Експеримент додав 25 рядків у копії `parser.go`. Повторно використав `normalizeYearLikeTokens`, `mustAtoi` та верхню межу року. Нова функція розділяла хвіст рядка, а розпізнавання формату року виконувала чинна нормалізація. Нових залежностей, пакетів, структур збереження чи кешів було нуль. У робочому дереві нуль змінених рядків production Go. Діагностичні тести використовують локальні утиліти HTTP з R2. Архітектурна документація описує чинний маршрут і лишається актуальною.

## 10. Залишкові ризики

У production залишається відтворений дефект `2O16 D`, зокрема для дефісів, і пропуск року біля підкреслення. Частка таких файлів, відповіді живого TMDB і якість скану поза синтетикою невідомі. Кінцівка `2O16 D` сама по собі допускає два змісти. A/B підтверджує, що видалення за формою кінцівки та збігом із `manualYear` недостатнє для безпечного підтвердження ID. Потенційні критерії з незалежним доказом року або назви не перевірялися.

## 11. Git

Гілка `main`, HEAD `5fc45b3649e4ee09a567c5a780387e06d2b18950`. Тест і звіт є новими файлами без індексації. Commit, push і PR не виконувалися.

```text
 M docs/reports/RECOGNITION_REFACTOR_EXPERIMENTS.md
?? docs/reports/R15C_YEAR_TITLE_NORMALIZATION.md
?? internal/tmdb/r15c_year_title_test.go
```

Звичайний `git diff --stat` показує чотири додані рядки в журналі експериментів. `git diff --exit-code -- internal/tmdb/parser.go` завершився з кодом 0.

## 12. Рішення

**REJECT.** Експеримент узгодив прибирання токена з чинною нормалізацією, зберіг типи та відновив два правильні збіги. Він також вилучив частину буквальної назви, втратив раніше правильну identity та підтвердив одну нову хибну без `NeedsReview`. Production-парсер залишено на A.
