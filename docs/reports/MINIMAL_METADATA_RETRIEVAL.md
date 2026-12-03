# Stage 2.4.3 · Minimal Metadata Retrieval

**ACCEPT за критеріями збору й контракту Stage 2.4.3.** Ручний збір власника дав 21/21 успішну відповідь за 21/30 фізичних спроб без retry. Дев’ять combined Details містили запитані aliases і translations за відповідним typed ID. Для двох пар підтверджено повний паритет root-полів та вмісту підресурсів, включно з credits. Вплив гібриду C на кінцевий вибір identity, review і витрати повного скану перевіряється у Stage 2.6. [Журнал власника](testdata/minimal-metadata-retrieval/attempts.json) · [Stage 2.5](../architecture/RECOGNITION_ALGORITHM_DESIGN.md)

База `e3f08edc94af795498cc6eb798b54ac252095a09`, MovieList 3.0.5. Методика зіставляє контракт TMDB, чинний Go-клієнт, історичні касети та зафіксовану ручну вибірку власника. Stage 2.4.1 використано для покриття Search, історичну касету для попередніх Details та підресурсів. Відповіді різних дат збережено як незалежні джерела. Live TMDB API й AI викликів агента 0. Скоринг, production-код, SQLite, frontend і версію не змінено. [AS-IS](../architecture/RECOGNITION_ALGORITHM.md) · [TO-BE](../architecture/RECOGNITION_ALGORITHM_TO_BE.md) · [H1](TMDB_LANGUAGE_IMPACT_RESEARCH.md) · [H2/H3](UNICODE_AND_ALTERNATIVE_TITLES_RESEARCH.md)

## Контракт і межі доказів

| Дані | Movie | TV | Наслідок для клієнта |
| --- | --- | --- | --- |
| Typed Search | `id`, `title`, `original_title`, `release_date`, `original_language` | `id`, `name`, `original_name`, `first_air_date`, `original_language`, `origin_country` | Тип задає endpoint. Search також повертає поля списку на кшталт рейтингу, опису й poster path. Для конкретної назви доступні display та original. |
| Details | Ті самі основні назви, дата, `runtime` у хвилинах, `production_countries[].iso_3166_1` | Назви й дата, `episode_run_time[]` у хвилинах, `production_countries[].iso_3166_1`, `origin_country[]` | Runtime та склад країн виробництва беруться з Details. Деталі конкретного TV-епізоду мають власний маршрут, якщо потрібен runtime саме цього епізоду. |
| Alternative titles | `/movie/{id}/alternative_titles`, масив `titles[]` | `/tv/{id}/alternative_titles`, масив `results[]` | В append обидва масиви очікуються під `alternative_titles`. Елементи мають `title` і регіон. |
| Translations | `/movie/{id}/translations`, `translations[].data.title` | `/tv/{id}/translations`, `translations[].data.name` | В append очікується `translations.translations[]`. Рядок має мовний і регіональний коди та може містити опис і порожню назву. |
| Credits | `/movie/{id}/credits` | `/tv/{id}/credits` | Можуть додаватися під `credits`. Go-клієнт вже передає `append_to_response=credits` на кожному повному Details і використовує до п’яти імен із `cast`. TV `aggregate_credits` є іншим ресурсом і не входить до роботи. |

[Movie Search](https://developer.themoviedb.org/reference/search-movie) · [TV Search](https://developer.themoviedb.org/reference/search-tv) · [Movie Details](https://developer.themoviedb.org/reference/movie-details) · [TV Details](https://developer.themoviedb.org/reference/tv-series-details) · [OpenAPI, поля й приклади](https://developer.themoviedb.org/openapi/tmdb-api.json) · [Runtime окремих епізодів у TV Season Details](https://developer.themoviedb.org/reference/tv-season-details)

[Movie aliases](https://developer.themoviedb.org/reference/movie-alternative-titles) · [TV aliases](https://developer.themoviedb.org/reference/tv-series-alternative-titles) · [Movie translations](https://developer.themoviedb.org/reference/movie-translations) · [TV translations](https://developer.themoviedb.org/reference/tv-series-translations) · [Movie credits](https://developer.themoviedb.org/reference/movie-credits) · [TV credits](https://developer.themoviedb.org/reference/tv-series-credits) · [Go Details і preview](../../internal/tmdb/details.go) · [Декодери аліасів та перекладів](../../internal/tmdb/client.go)

TMDB документує до 20 підресурсів того самого namespace в одному HTTP-запиті. Підресурси враховують підтримувані ними query parameters. Для відомого `type:id` перевіряємо такі форми. [Посібник append](https://developer.themoviedb.org/docs/append-to-response)

```text
GET /3/movie/{id}?language=uk-UA&append_to_response=alternative_titles,translations
GET /3/tv/{id}?language=uk-UA&append_to_response=alternative_titles,translations
```

Це один клієнтський GET і кілька наборів доказів. Внутрішня робота TMDB залишається невідомою. Потрібно перевірити root ID і typed shape та окремо валідувати вкладені секції. Вкладені об’єкти в ручному зборі не повторювали поле `id`. Порожній список, відсутній ключ, некоректний підоб’єкт і транспортний збій мають різну доказову вагу. За потреби окремий typed endpoint є резервом. Poster path надходить у JSON, а файл постера має окремий CDN GET. Пропущені або непридатні українські поля допускають чинний locale fallback. [Чинний loader](../../internal/tmdb/details.go)

## Дев’ять контролів

`H1 / історичні Search` показує кількість записаних сторінок із цим typed ID. Runtime, країни й докази назв нижче взято з ручних combined `uk-UA` власника від 3 грудня 2026. Архівні Search не відтворюють повний маршрут із новими Details. [H1 журнал](testdata/tmdb-language-impact/attempts.json) · [Історична касета](testdata/reverse-transliteration-live-ab/responses.json.gz) · [Маніфест](testdata/minimal-metadata-retrieval/manifest.json)

| Typed ID | H1 / історичні Search | Runtime, production / origin | Доказ назви або контроль |
| --- | ---: | --- | --- |
| Oculus `movie:157547` | 6 / 1 | 105 хв, US / US | UK «Окулус», original `Oculus`, дата 2014-04-03. |
| Oculus `movie:385938` | 6 / 1 | 14 хв, BE / NL | `Oculus`, дата 2013-01-18. |
| Taking Chance `movie:25405` | 6 / 0 | 77 хв, US / US | UK «Останній шлях», original `Taking Chance`, точний alias «Забирая Чэнса». |
| Guarding Stars `movie:1551025` | 12 / 1 | 109 хв, US / US | UK Details «Охоронниця», оригінал `Guarding Stars`. Серед 7 аліасів є «Охрана звёзд». |
| Masterplan `movie:1561726` | 6 / 1 | 110 хв, FR + US / FR + US | УК/EN Details `Masterplan`, RU Details «Гениальный план». Окремий translations містить цю назву в `ru-RU`, аліаси її не містять. |
| Rick and Morty `tv:60625` | 12 / 0 | `episode_run_time: []`, US / US | TV Details містять незалежні поля `production_countries: [{iso_3166_1: "US", name: "United States"}]` та `origin_country: ["US"]`. Один збіг масивів нічого не доводить про їхню взаємозамінність. |
| Leviathan (2014) `movie:265180` | 0 / 0 | 141 хв, RU / RU | Суто російське виробництво. [Cannes](https://www.festival-cannes.com/en/f/leviathan/) |
| Dovlatov (2018) `movie:493655` | 0 / 0 | 126 хв, PL + RU + RS / RU | Копродукція. Origin із єдиним RU пропустив би дві країни виробництва. [Berlinale](https://www.berlinale.de/en/2018/programme/201816008.html) |
| Solaris (1972) `movie:593` | 0 / 0 | 167 хв, SU / SU | TMDB окремо кодує СРСР як `SU`. [Архів виробника](https://www.mosfilm.ru/about/news/sozdanie-filma-solyaris-andreya-tarkovskogo-arkhivnye-materialy-chast-1/) |

Точний текст «Забирая Чэнса» для Taking Chance та «Охрана звёзд» для Guarding Stars знайдено лише серед записаних aliases. «Гениальный план» для Masterplan знайдено лише серед записаних translations, у `ru-RU`. Для Masterplan серед 49 записів 27 мають непорожню назву. Рядок `en-US` має опис і порожню назву, рядка `uk-UA` немає. За вже відомого ID для кожного з трьох текстів достатньо одного combined GET без повторного locale Search. Доступність ID у конкретній першій видачі, якість транслітерації filename і повний паритет Search залишаються окремими питаннями. [H1](TMDB_LANGUAGE_IMPACT_RESEARCH.md) · [H2/H3](UNICODE_AND_ALTERNATIVE_TITLES_RESEARCH.md)

## FLPR, країни й доступність

- **H4.** Доступність runtime підтверджено для обох Oculus, 105 і 14 хв. FLPR може розрізнити цю пару. Коректність кінцевого вибору та межі 40/60 перевіряються в реалізації. TV-контроль повернув порожній масив тривалостей епізодів. [Поточний preview](../../internal/tmdb/details.go#L382)
- **H5.** Підтверджено отримання `production_countries` разом із Details для контрольних movie та TV. Ручні відповіді розрізнили `RU`, `PL + RU + RS` та `SU`. Політика спирається на цей склад, а неповнота каталогу TMDB за межами вибірки лишається можливою. [OpenAPI](https://developer.themoviedb.org/openapi/tmdb-api.json)
- **H10.** Підтверджено паритет записаних комбінованих відповідей і скорочення клієнтських GET на однаковий набір даних. Економія повного маршруту, паритет локалізації та виграш за часом лишаються відкритими до Stage 2.6. [Контракт Details](../architecture/RECOGNITION_ALGORITHM.md#4-мовні-каскади-tmdb-і-локалізація)

## Вартість і вибір для Stage 2.5

### Виміряні байти ручного збору

| Typed ID | Plain | Aliases | Translations | Credits | Plain + aliases + translations | Combined | Details + credits | Combined + credits |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Masterplan `movie:1561726` | 1 179 | 225 | 33 270 | 39 632 | 34 674 | 34 686 | 40 809 | 74 316 |
| Rick and Morty `tv:60625` | 6 033 | 903 | 26 172 | 7 378 | 33 108 | 33 124 | 13 411 | 40 502 |

Combined замінив 3 клієнтські GET одним і додав 12 та 16 B відповідно. Combined + credits замінив 4 GET одним і додав 10 та 16 B проти суми чотирьох тіл. Це розміри тіл із журналу, без HTTP-заголовків і оцінки продуктивності. Основні об’єкти combined, Details + credits і combined + credits після вилучення вкладених секцій повністю збігаються з plain. Усі поля та порядок елементів aliases, translations, cast і crew збігаються зі standalone після вилучення його верхнього `id`. Це включає імена, ролі та інші записані властивості, а також локалізовані описи в translations. Credits дорівнюють 24 cast / 122 crew для Masterplan і 5 / 22 для Rick and Morty. Паритет стосується двох пар у `uk-UA`. [Журнал власника](testdata/minimal-metadata-retrieval/attempts.json)

### Розрахункова модель з початкової оцінки

Модель нижче рахує клієнтські TMDB GET для одного вже обраного typed endpoint, першої сторінки, без retry, AI, постера чи нової пошукової гілки. Для A `D=1–3` означає чинний водоспад Details на одного кандидата з credits. Для B/C `k` означає число кандидатів з одним lookup кожному. `F` додає фактичні резервні search/details, якщо вони потрібні. `E` додає окремі запити для досі відсутніх полів після прийняття, наприклад credits або locale Details. Це розрахунок маршрутів, без виміряної швидкодії.

| Варіант | Простий успіх | Неоднозначність | Слабка назва | Дані, повтори та складність |
| --- | --- | --- | --- | --- |
| A · чинний | `1 + D = 2–4` без alias | Приклад `2 + 2 alias + D = 5–7` для двох locale Search, двох перевірок alias і одного завантаженого кандидата | `1 + 1 alias + 0–1 translations = 2–3` до рішення для одного кандидата. За прийняття додати `D` | Search дає окремі мовні проєкції. Слабкі докази можуть спричиняти lookup у різних спробах. Локалі повторюють основні поля й credits. Реалізований і перевірений за чинними контрактами. |
| B · один Search, вибірковий combined | `1 + 1 = 2` з одним combined для вибраного ID, плюс `E` | `1 + k + E + F`, з двома кандидатами 3 перед доповненням | `2` для одного кандидата або `1 + k` для кількох, плюс `F` за потреби | Root можна використати після прийняття. Дає всі види доказів одразу, але translations збільшує тіло кожного такого lookup. Вимагає typed decoder і правил обробки неповних секцій. |
| C · гібрид | `1 + D = 2–4` з чинним маршрутом Details і прямим доказом назви | `1 + k + E + F` з combined за неоднозначності. Для двох кандидатів 3 перед доповненням | `2` з одним combined, `1 + k` для кількох, плюс `F` лише коли потрібен резерв | Менше нагод завантажити зайві translations на простій гілці. Повтор root-полів можна уникнути за придатної відповіді. Складніший за B через умови ескалації та резерв. |

Stage 2.5 обрав **C**. За сильного прямого доказу використовується plain Details, за неоднозначності combined до трьох typed ID. Credits отримуються після прийняття, а повторний locale Search лишається резервом за відсутнього ID або доказу назви. Для Stage 2.6 вимірюються кінцеві identity, review/unresolved, ручний вибір, локалізація й повні HTTP-витрати. [Проєкт Stage 2.5](../architecture/RECOGNITION_ALGORITHM_DESIGN.md)

## Відтворення

З кореня репозиторію PowerShell-команди виводять фіксований план і офлайн-звіт. `analyze` автоматично враховує локальний журнал власника.

```powershell
$probe = 'docs/reports/testdata/minimal-metadata-retrieval/probe.py'
python -B $probe plan
python -B $probe analyze
```

Журнал завершився з `plan_finished`. Усі 21 ключі збіглися з фіксованим планом у тому самому порядку, відповіді мають статус 200 та ID запитаного типізованого маршруту. Залишок бюджету 9 спроб. Бюджети H1 (9) і B2/B3 (491) не використовувалися. У Stage 2.5 повторно виконано `analyze` і офлайн-порівняно повні JSON-поля з журналу, зокрема повні cast/crew. Live TMDB та AI виклики агента відсутні. SHA-256 журналу `86287ac26304c237887b914b252d0c3e1d316207b9a504b9c05da779debfb9bb`.

### Перевірки початкової офлайн-ітерації

- `plan` видав 21 унікальний GET для дев’яти typed ID. `analyze` прочитав 10 історичних відповідей за цими ID. Ручний журнал відсутній. Запуск `collect` без прапорця завершився кодом 2 і журналу не створив.
- `python -B -m unittest discover -s docs/reports/testdata/minimal-metadata-retrieval -p test_probe.py -v` пройшов 5 офлайн-тестів. Перевірено ліміт із retry, зупинки, захист ключа, typed секції та облік відсутніх пар.
- `go test ./internal/tmdb -run '^(TestR3DetailsResponse|TestR3AliasCollision|TestGetCandidateDetailsShortFilmAndFreshReads|TestAutomaticExactFallback)$' -count=1` пройшов чинні перевірки Details, aliases, preview і exact fallback з підставними відповідями.
- Локальні посилання, UTF‑8 без BOM, LF і `git diff --check` перевірено. HEAD збігається з базою.
