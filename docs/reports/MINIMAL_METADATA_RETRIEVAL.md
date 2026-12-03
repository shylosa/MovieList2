# Stage 2.4.3 · Minimal Metadata Retrieval

**PARTIAL.** Один typed Details GET із `append_to_response=alternative_titles,translations` є документованим способом запросити основні метадані й обидва підресурси. Архів підтверджує окремі джерела доказів, але не містить комбінованої відповіді для жодного із дев’яти контролів. Для Stage 2.5 рекомендовано проєктувати гібрид C. Його вплив на typed ID, `NeedsReview`, повноту каталогу й сумарні HTTP-витрати залишається **UNRESOLVED**. Окрему дослідницьку фазу завершено за скороченим roadmap, а можливий ручний збір лишається в межах Stage 2.4.3. [Append To Response](https://developer.themoviedb.org/docs/append-to-response) · [Roadmap](../../ROADMAP.md)

База `e3f08edc94af795498cc6eb798b54ac252095a09`, MovieList 3.0.5. Методика зіставляє контракт TMDB, чинний Go-клієнт, записані TMDB-відповіді та невелику фіксовану вибірку. Stage 2.4.1 використано для покриття Search, історичну касету для Details та підресурсів. Відповіді різних дат збережено як незалежні джерела. Live TMDB API й AI викликів 0. Скоринг, production-код, SQLite, frontend і версію не змінено. [AS-IS](../architecture/RECOGNITION_ALGORITHM.md) · [TO-BE](../architecture/RECOGNITION_ALGORITHM_TO_BE.md) · [H1](TMDB_LANGUAGE_IMPACT_RESEARCH.md) · [H2/H3](UNICODE_AND_ALTERNATIVE_TITLES_RESEARCH.md)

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

Це один клієнтський GET і до трьох наборів доказів. Внутрішня робота TMDB та фактична наявність кожного підоб’єкта з контракту не випливають. Потрібно перевірити root ID і typed shape, а вкладені секції перевіряти окремо. Порожній список, відсутній ключ, некоректний підоб’єкт і транспортний збій мають різну доказову вагу. Якщо потрібна секція недоступна в append, окремий typed endpoint лишається резервом. `credits` можна спробувати додати третім підресурсом. Без credits у першому GET вони потребуватимуть окремого запиту, якщо каталог їх потребує. Poster path надходить у JSON, а файл постера має окремий CDN GET. Пропущені або непридатні українські поля можуть потребувати чинного locale fallback. [Чинний loader](../../internal/tmdb/details.go)

## Дев’ять контролів

`H1 / історичні Search` показує кількість успішних записаних сторінок із цим typed ID, без оцінки повторного пошуку. Джерело Details — історична касета, `uk-UA + credits`. Пропуск означає відсутність відповідного архівного доказу. [H1 журнал](testdata/tmdb-language-impact/attempts.json) · [Історична касета](testdata/reverse-transliteration-live-ab/responses.json.gz) · [Маніфест](testdata/minimal-metadata-retrieval/manifest.json)

| Typed ID | H1 / історичні Search | Runtime, production / origin | Доказ назви або контроль |
| --- | ---: | --- | --- |
| Oculus `movie:157547` | 6 / 1 | — | Search знаходить повний метр. Typed runtime відсутній у касеті. |
| Oculus `movie:385938` | 6 / 1 | 14 хв, BE / NL | `Oculus` відображається в усіх трьох записаних Details. |
| Taking Chance `movie:25405` | 6 / 0 | — | Відомий typed ID. Details у B1 є mock, ручний архів B2/B3 порожній. [Stage 2.1](MANUAL_CANDIDATE_RECOVERY.md) |
| Guarding Stars `movie:1551025` | 12 / 1 | 109 хв, US / US | UK Details «Охоронниця», оригінал `Guarding Stars`. Серед 7 аліасів є «Охрана звёзд». |
| Masterplan `movie:1561726` | 6 / 1 | 110 хв, FR + US / FR + US | УК/EN Details `Masterplan`, RU Details «Гениальный план». Окремий translations містить цю назву в `ru-RU`, аліаси її не містять. |
| Rick and Morty `tv:60625` | 12 / 0 | — | TV Search містить `origin_country`, масив runtime та production потребують Details. |
| Leviathan (2014) `movie:265180` | 0 / 0 | — | Суто російське виробництво за фестивальним каталогом. [Посилання на ID](https://letterboxd.com/film/leviathan-2014/) · [Cannes](https://www.festival-cannes.com/en/f/leviathan/) |
| Dovlatov (2018) `movie:493655` | 0 / 0 | — | Росія, Польща, Сербія за Berlinale. [Посилання на ID](https://letterboxd.com/film/dovlatov/details/) · [Berlinale](https://www.berlinale.de/en/2018/programme/201816008.html) |
| Solaris (1972) `movie:593` | 0 / 0 | — | Радянський фільм. Кодування країни в TMDB очікує перевірки. [Архів каталогу з ID](https://pages.cs.wisc.edu/~wcai/784files/tmd_Repository/593.html) · [Архів виробника](https://www.mosfilm.ru/about/news/sozdanie-filma-solyaris-andreya-tarkovskogo-arkhivnye-materialy-chast-1/) |

Для відомого Masterplan translations дає прямий доказ «Гениальный план» без ще одного Search. Серед 49 записів 27 мають непорожню назву. Рядок `en-US` має опис і порожню назву, рядка `uk-UA` немає. Наявна оригінальна назва лишається окремим доказом. Guarding Stars демонструє внесок аліаса, а достатність його translations лишається невідомою. Збіг із назвою з Details або підресурсу доводить відповідність тексту конкретному ID. Пошук конкурентів, результат за відсутнього в першій видачі ID та можливість безпечно прибрати повторний locale Search потребують перевірки окремих маршрутів. [H1](TMDB_LANGUAGE_IMPACT_RESEARCH.md) · [H2/H3](UNICODE_AND_ALTERNATIVE_TITLES_RESEARCH.md)

## FLPR, країни й доступність

- **H4 · PARTIAL.** Архів підтвердив runtime 14, 109 і 110 хв. За погодженим FLPR для movie менше 40 хв є сильним негативним сигналом, 40–59 хв позначає підозру, від 60 хв тривалість нормальна, невідома тривалість нейтральна. Для Oculus short це був би сильний негативний сигнал. Вибір повного метра, гілку 40–59, невідомий runtime і ручний вибір short ще потрібно перевірити під час реалізації. Поточний preview має окреме правило `0 < Runtime <= 40`. TV `episode_run_time` є масивом тривалостей епізодів, а preview бере перший елемент. FLPR для movie до цього масиву не застосовується. [Preview](../../internal/tmdb/details.go#L382)
- **H5 · PARTIAL.** Обидва типи мають `production_countries` в Details, а `origin_country` окремо описує походження. Для short Oculus TMDB повернув BE у першому полі та NL у другому. `original_language` описує мову. Для політики країн потрібен увесь задокументований склад `production_countries`. Суто RU до 2000 означає негативний пріоритет, 2000–2009 сильний негативний, від 2010 заборону автоматичного прийняття. За міжнародної копродукції спеціального штрафу немає. СРСР розглядається окремо із загальною перевагою сучасності. Порожні, відсутні чи невідомі дані нейтральні. Перевірка кодів і повноти за трьома виробничими контролями лишається відкритою. [OpenAPI](https://developer.themoviedb.org/openapi/tmdb-api.json)
- **H10 · PARTIAL.** Підтверджено контракт HTTP-об’єднання та наявність `credits` у записаних movie Details. Уже одержані root-поля того самого перевіреного `type:id` придатні для повторного використання в одній операції за умови відповідності каталожному контракту. Комбінований декодер, економія передачі даних, паритет каталогу й локалізації та виграш на маршрутах **UNRESOLVED**. Якщо root-поля вже прийняті, для відсутнього cast можна отримати тільки credits. Решта локалізованих полів підлягає чинним вимогам до якості, а повторне використання обмежено поточною операцією. [Контракт Details](../architecture/RECOGNITION_ALGORITHM.md#4-мовні-каскади-tmdb-і-локалізація)

## Вартість і вибір для Stage 2.5

Є 10 записаних відповідей за дев’ятьма контролями. Розміри нижче є байтами тіл із касети після base64-декодування, без HTTP-заголовків і без оцінки стиснення чи latency. `uk-UA + credits` має 953 B для Oculus short, 22 552 B для Guarding Stars і 40 820 B для Masterplan. Окремі aliases і translations Masterplan мають 225 і 33 270 B. Сума трьох його записаних тіл становить 74 315 B. Для порівняння з combined потрібні тіла plain, combined, combined + credits і відповідні окремі відповіді з одного ручного збору. Вже видимий ризик полягає в тому, що translations пересилає описи багатьма мовами навіть за потреби лише в назві. [Касета](testdata/reverse-transliteration-live-ab/responses.json.gz)

Модель нижче рахує клієнтські TMDB GET для одного вже обраного typed endpoint, першої сторінки, без retry, AI, постера чи нової пошукової гілки. Для A `D=1–3` означає чинний водоспад Details на одного кандидата з credits. Для B/C `k` означає число кандидатів з одним lookup кожному. `F` додає фактичні резервні search/details, якщо вони потрібні. `E` додає окремі запити для досі відсутніх полів після прийняття, наприклад credits або locale Details. Це розрахунок маршрутів, без виміряної швидкодії.

| Варіант | Простий успіх | Неоднозначність | Слабка назва | Дані, повтори та складність |
| --- | --- | --- | --- | --- |
| A · чинний | `1 + D = 2–4` без alias | Приклад `2 + 2 alias + D = 5–7` для двох locale Search, двох перевірок alias і одного завантаженого кандидата | `1 + 1 alias + 0–1 translations = 2–3` до рішення для одного кандидата. За прийняття додати `D` | Search дає окремі мовні проєкції. Слабкі докази можуть спричиняти lookup у різних спробах. Локалі повторюють основні поля й credits. Реалізований і перевірений за чинними контрактами. |
| B · один Search, вибірковий combined | `1 + 1 = 2` з одним combined для вибраного ID, плюс `E` | `1 + k + E + F`, з двома кандидатами 3 перед доповненням | `2` для одного кандидата або `1 + k` для кількох, плюс `F` за потреби | Root можна використати після прийняття. Дає всі види доказів одразу, але translations збільшує тіло кожного такого lookup. Вимагає typed decoder і правил обробки неповних секцій. |
| C · гібрид | `1 + D = 2–4` з чинним маршрутом Details і прямим доказом назви | `1 + k + E + F` з combined за неоднозначності. Для двох кандидатів 3 перед доповненням | `2` з одним combined, `1 + k` для кількох, плюс `F` лише коли потрібен резерв | Менше нагод завантажити зайві translations на простій гілці. Повтор root-полів можна уникнути за придатної відповіді. Складніший за B через умови ескалації та резерв. |

Для Stage 2.5 пріоритет **C**. Початковий typed Search дає кандидатів. За сильного прямого доказу звичайний Details дає підтвердження ID, runtime та країни. За неоднозначності combined дає докази за обмеженим набором ID. Рішення щодо credits після відбору залежить від ціни додаткового GET і байтів зайвого cast у відхилених кандидатів. Повторний locale Search має сенс, якщо він додає потрібний ID або доказ, недоступний через typed ID. Один Search на кожен дозволений тип у сумнівному випадку вже означає два GET. Під час реалізації потрібні порівняння typed ID, review/unresolved, ручного вибору, джерел локалізації, повних HTTP-витрат і request storm. Склад фінального алгоритму й пороги Stage 2.4.3 не визначає.

## Відтворення

З кореня репозиторію PowerShell-команди виводять фіксований план і офлайн-звіт. Другий запуск `analyze` автоматично врахує локальний журнал ручного збору, якщо він з’явиться.

```powershell
$probe = 'docs/reports/testdata/minimal-metadata-retrieval/probe.py'
python -B $probe plan
python -B $probe analyze
```

Після окремого погодження нового бюджету власник може запустити поза Codex наступну команду з тим самим `$probe`. Використовується штатне джерело `TMDB_API_KEY` із Stage 2.4.1.

```powershell
python -B $probe collect --approve-new-budget
```

Фіксований план має 21 GET. Для Masterplan і Rick and Morty порівнюються plain, combined, combined + credits, чинний Details + credits і три окремі підресурси. Для решти семи контролів є combined. Ліміт 30 включає повтори, перервані зарезервовані спроби та помилки. Журнал записується до кожного GET, зберігає відповіді, статус і розмір тіла. Збір послідовний із паузою щонайменше секунду, обмеженим retry та зупинкою за 401/403, стійкого 429 або трьох послідовних транспортних збоїв. Секрет не входить у ключі журналу, а тіло, яке його повертає, відкидається. Бюджети H1 (9) і B2/B3 (491) залишаються окремими.

### Виконані перевірки

- `plan` видав 21 унікальний GET для дев’яти typed ID. `analyze` прочитав 10 історичних відповідей за цими ID. Ручний журнал відсутній. Запуск `collect` без прапорця завершився кодом 2 і журналу не створив.
- `python -B -m unittest discover -s docs/reports/testdata/minimal-metadata-retrieval -p test_probe.py -v` пройшов 5 офлайн-тестів. Перевірено ліміт із retry, зупинки, захист ключа, typed секції та облік відсутніх пар.
- `go test ./internal/tmdb -run '^(TestR3DetailsResponse|TestR3AliasCollision|TestGetCandidateDetailsShortFilmAndFreshReads|TestAutomaticExactFallback)$' -count=1` пройшов чинні перевірки Details, aliases, preview і exact fallback з підставними відповідями.
- Локальні посилання, UTF‑8 без BOM, LF і `git diff --check` перевірено. HEAD збігається з базою.
