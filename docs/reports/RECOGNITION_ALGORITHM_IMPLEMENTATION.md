# Stage 2.6 · Реалізація детермінованого розпізнавання

**Офлайн-вердикт — PARTIAL.** Маршрут інтегровано в автоматичний скан. У 21 повній парі немає нової прихованої хибної identity або втрати правильного ID. Для 53 із 74 сценаріїв бракувало щонайменше одного HTTP-ключа. Контрольна ревізія `2c7dd57c820e7c2a15568e35f28e5376b60846c6`, версія 3.0.5. Live TMDB 0, live AI 0, SQLite тимчасова. [DESIGN](../architecture/RECOGNITION_ALGORITHM_DESIGN.md) · [Історичний AS-IS](../architecture/RECOGNITION_ALGORITHM.md)

## Реалізація

- Парсер виділяє IMDb за пріоритетом basename, зіставляє окремі сезонні та епізодні маркери, зберігає числові назви, розрізняє роль року. NFC, case folding і rune-based JW діють також у порівнянні назв після AI. Групу слабких номерів у самому корені джерела вважаємо недостатнім доказом strict TV. [Парсер](../../internal/tmdb/parser.go) · [Нормалізація](../../internal/tmdb/title_similarity.go) · [Координатор](../../recognition_coordinator.go)
- Автоматичний скан об’єднує typed ID з одного початкового Search і допустимих резервів. Ієрархію формують доказ назви, тип, movie year, FLPR, `production_countries` та неоднозначність. Вилучено стару filename-гілку з глобальним scoring, окремий «exact after miss», застарілий облік однойменних movie та старе отримання перекладу для цього резерву. Пороги legacy scoring і Diamond ще використовує резервний пошук для AI-гіпотез. Зміна Go production-коду становить **+1 617 / −433 рядки** за Git diff та підрахунком нових файлів, без тестів, документації й Go manifests. [Каскад](../../internal/tmdb/file_recognition.go) · [Ранжування](../../internal/tmdb/recognition_rank.go) · [Резерв AI](../../internal/tmdb/search.go)
- Typed root і вкладення декодуються окремо. Відсутня, `null`, некоректна або чужа секція може викликати потрібний standalone GET. Валідний порожній масив завершує перевірку ресурсу. UK root переможця повторно використовується для каталогу. Водоспад RU/EN завантажує локалізовані поля без повторного credits. Деталі, ручне preview та Repair мають незалежні запити. [Верифікація секцій](../../internal/tmdb/recognition_metadata.go) · [Деталі](../../internal/tmdb/details.go)
- AI отримує чистий семантичний промах або неоднозначність. Істотна помилка, terminal country rule і cancellation мають окремі гілки. Автоматична AI-верифікація враховує strict TV, підтверджену країну і рік. За відомого короткого метра з одноіменним конкурентом exact AI-шлях утримується від запису. Для суто RU під забороною файл не входить до semantic retry. R10-A та B1 збережені для семантичних промахів. [Координатор](../../recognition_coordinator.go) · [Тести ручного підтвердження](../../app_candidates_test.go) · [B1](../../app_review_candidate_test.go)
- Консервативне уточнення для цифрового basename без надійного року дає review за єдиного movie exact і AI за кількох рівних exact. За єдиного підставного однойменного результату `1917` стенд відтворив неправильний `movie:102` із review. Для іншого movie-контролю без року погоджений вибір новішого дав `movie:104` із review, тоді як еталоном був `movie:101`. Обидва ризики видно в регресіях. [Числові назви](../../internal/tmdb/r15a_numeric_title_test.go) · [Однойменність](../../internal/tmdb/file_movie_ambiguity_test.go)

## A/B

Штатний контроль на ревізії A відтворив 26 файлів і 191 TMDB GET. Було 4 правильні identity без review, 1 правильна та 1 неправильна з review, 20 unresolved і 20 у черзі AI. Ізольований Go overlay замінив лише parser і Unicode-порівняння на A. На тих самих 26 файлах identity, review, AI-черга та 191 GET збіглися.

Композиційний replay використовує 218 тіл Reverse, 135 додаткових ключів H1 і 18 додаткових ключів Minimal Metadata Retrieval. За однакових ключів перевага належить Reverse. Касета Stage 2.1 має 0 нових raw відповідей. Реконструкції з логів і H2 синтетика не заповнюють пропуски записаного маршруту. H2/H3 використано окремо для перевірки rune-based JW за архівними парами. Різні дати збору означають композицію касет. Відсутній ключ зберігається явно, його тіло не імітується. Синтетичний набір запускається окремо і містить власні mocks. Автоматичний результат і AI-черга вимірюються до inference. [Відтворення](testdata/recognition-algorithm-implementation/replay.py) · [Результати й missing-ключі](testdata/recognition-algorithm-implementation/results.json)

| Метрика | Записані A | B | Δ | Синтетичні A | B | Δ |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Парні сценарії | 21 | 21 | 0 | 6 | 6 | 0 |
| Правильні identity без review | 1 | 1 | 0 | 2 | 4 | +2 |
| Правильні identity з review | 0 | 0 | 0 | 0 | 1 | +1 |
| Приховані неправильні identity | 0 | 0 | 0 | 0 | 0 | 0 |
| Неправильні identity з review | 0 | 0 | 0 | 1 | 0 | −1 |
| Unresolved | 20 | 20 | 0 | 3 | 1 | −2 |
| AI-черга | 20 | 20 | 0 | 3 | 0 | −3 |
| Search GET | 147 | 77 | −70 | 10 | 8 | −2 |
| Details GET, включно з combined | 1 | 1 | 0 | 3 | 7 | +4 |
| Alias GET | 1 | 0 | −1 | 0 | 0 | 0 |
| Translation GET | 0 | 0 | 0 | 0 | 0 | 0 |
| Credits GET | 0 | 0 | 0 | 0 | 1 | +1 |
| Combined GET, підмножина Details | 1 | 1 | 0 | 3 | 7 | +4 |
| Усі фізичні TMDB API-спроби | 149 | 78 | −71 | 13 | 16 | +3 |
| Логічні TMDB API-запити | 149 | 78 | −71 | 13 | 16 | +3 |
| Retry | 0 | 0 | 0 | 0 | 0 | 0 |
| CDN posters, окремо | 1 | 1 | 0 | 0 | 0 | 0 |
| Байти відомих тіл API | 31 943 | 27 606 | −4 337 | 1 324 | 3 173 | +1 849 |

Записані результати мають по одному тілу з невідомою довжиною. Синтетичний B отримав 2 вкладення aliases, 2 translations та 5 credits у складі 7 combined GET. Записані A і B отримали по одному вкладеному credits. Рахунки підресурсів не додаються до фізичних спроб. Синтетичні байти відображають розмір mock JSON. [Артефакт](testdata/recognition-algorithm-implementation/results.json)

## Змінені рішення та контрольні випадки

| Сценарій | Рішення або межа доказу |
| --- | --- |
| Oculus | У повній синтетичній парі `movie:385938` з review → `movie:157547` без review. Записані roots підтвердили 14 і 105 хв. Для повного записаного B бракує Search без року. Ручна дія підтверджує short і зберігає його при повторному скані. |
| Rick and Morty S07E05 (2023) | У синтетичній парі AI → `tv:60625` без review. Записаний B підтвердив `tv:60625` за 2 GET. Для парного A бракує частини маршруту до `tv:202282`. |
| Futurama S8 | Синтетично AI → `tv:615` без review. Записаний Search дає `tv:615`, відсутній UK root із credits. |
| `1917` | Синтетично AI → `movie:530915` з review. Відокремлений рік або IMDb дає додатковий доказ. |
| Сучасне суто RU | Синтетично `movie:9102` → unresolved без AI. На окремому App-контролі `movie:265180` заборона діє і після AI; ручне підтвердження проходить. |
| Taking Chance | `Zabiraja Chjensa` лишився в AI-черзі обох версій. Для кириличного «Забирая Чэнса» B отримав `movie:25405` за alias, при цьому в касеті немає окремого credits. B1 і ручна доступність покриті тестами. |
| Guarding Stars | Англійський exact `movie:1551025` є повною парою. Кириличний B прийняв той самий ID за записаним alias «Охрана звёзд». Окремого credits у касеті немає. |
| Masterplan | B вибрав `movie:1561726` через `transliteration:translation`. Для парного підрахунку бракує RU/EN Details без credits. |
| The Banshees of Inisherin | Транслітерований B лишається у чинній AI-черзі. B1 та захист від запису без filename evidence перевірено з mock AI. |
| «40 свиданий, 40 ночей» | Записаний A приймає `movie:1431804`. B потребує відсутнього combined Details із aliases і translations. Один RU Search із повторним використанням того самого root пройшов контрактний тест. |
| Простий точний movie | У парі Signal ідентичність і review збіглися. Окремі контролі покривають IMDb, однаковий numeric ID movie/TV, роки ±1/±2/±3, невідомий рік, runtime 39/40/59/60, країни, однойменність TV і спіноф. |

Дані про відсутність відповіді не утворюють негативного production-результату для відповідного файла. Усі переходи парних сценаріїв є в таблиці або машинному файлі. [Артефакт A/B](testdata/recognition-algorithm-implementation/results.json) · [Тести](../../internal/tmdb/file_recognition_test.go) · [Записані Details](../../internal/tmdb/recognition_metadata_test.go)

## Credits і ліміт кандидатів

Вибрано варіант B для прямого унікального exact. Він потребує 2 GET замість 3 до локалізації й постера. Movie `1561726` дав 40 811 B у plain + credits та 40 809 B в combined. TV `60625` дав 13 411 B в обох варіантах. Root і cast мають повний JSON-паритет у двох парах. Обидва варіанти використовують ті самі typed і предметні правила. У шести синтетичних маршрутах один із п’яти Details із credits належав відхиленому суто RU кандидату. Компроміс зменшує число GET для простого exact і допускає зайве тіло credits за подальшого відсіву. Для комбінованих titles/aliases і IMDb credits лишаються окремими після вибору. [Тест паритету](../../internal/tmdb/recognition_metadata_test.go) · [DESIGN §4](../architecture/RECOGNITION_ALGORITHM_DESIGN.md#4-http-і-формування-каталогу)

Ліміт лишився **3 typed ID** на детерміновану операцію. У starvation-контролі перша сторінка дала три слабкі англомовні ID, пошук без року знайшов точний четвертий. Фізично перевірено лише четвертий ID і прийнято його за 3 GET. Для фільтрованого кириличного пошуку до двох слабких ID можуть отримати ранню перевірку aliases і translations. Третій слот доступний після резерву. Явний рівноправний exact без typed Details блокує прийняття. [Порядок верифікації](../../internal/tmdb/file_recognition.go) · [Starvation-тест](../../internal/tmdb/file_recognition_test.go)

## Перевірки й межі

```powershell
python -B docs/reports/testdata/recognition-algorithm-implementation/replay.py
python -B docs/reports/testdata/recognition-algorithm-implementation/replay.py --dataset synthetic
python -B docs/reports/testdata/recognition-algorithm-implementation/replay.py --dataset archive --unicode-only
```

- Штатний baseline replay, ізольований parser/Unicode replay, композитний replay і синтетичний A/B виконано з fake transport та незалежним typed oracle. Ці перевірки не оцінюють новий трафік AI inference або production latency.
- Go-регресії охоплюють STOP, відсутність AI після істотного HTTP-збою, порожнє сканування, SQLite, повторне сканування після підтвердження, незалежні Details, локалізацію, B1 та R10-A. У повному `go test ./...` базовий `TestPagesProcessTreeCancellation` повернув `child process survived cancellation`; решта тестів пройшла.
- `go vet ./...`, `go mod verify`, 10 тестів аналізатора та `npm --prefix frontend test` пройшли. `gofmt`, `git diff --check`, версію і незмінний HEAD перевірено. Wails 2.16.0 зібрав `build/bin/movielist-app.exe` для Windows amd64 через `build.ps1` з Go 1.27.1 і Node 24.19.0. EXE не запускався.
- Поля trace для typed evidence, року, FLPR, країни, cap і root reuse збережені в штатній схемі подій. Аналізатор розділяє combined і його вкладення та зберігає один фізичний запит. Усередині детермінованого маршруту є типізований набір доказів для майбутньої передачі кандидатів. Пункти 6 і 7 залишаються відкритими. [Аналізатор](../../tools/analyze_logs.py) · [Roadmap](../../ROADMAP.md)
