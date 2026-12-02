# Закриття експерименту зі зворотною транслітерацією

## Рішення

**REJECT для автоматичного розпізнавання.** На 26 контрольних файлах B знайшла еталонного кандидата у видачі для 16 файлів проти 7 у A. Обидві ревізії дали 4 правильні автоматичні ID без `NeedsReview` і ті самі 20 файлів у черзі AI. Кількість логічних TMDB HTTP-запитів зросла зі 191 до 223 (+32, або 16,8%). [Реальне A/B](REVERSE_TRANSLITERATION_LIVE_AB.md)

## Вибіркове повернення

Між стабільною ревізією `b43a60e27e7dc1bf46274733397ba682ee2cb826` і експериментальною `d298c01b12d194c18fb4b29a64a384f3f3304f21` production diff обмежувався двома файлами.

- У `internal/tmdb/client.go` вилучено доданий в `FetchFromParsed` контекст обліку пошукових спроб. У `searchExactAfterMiss` вилучено відстеження помилки опційного пошуку для експериментальної гілки, запам’ятовування спроби з м’яким знаком та виклик `searchReverseSpellings`. Відновлено безпосереднє повернення результату штатної спроби з м’яким знаком.
- З пакета `internal/tmdb` вилучено `reverse_search.go` із генератором варіантів, обмеженим typed-пошуком і спеціальною перевіркою кандидатів. Порівняння всіх production Go-файлів із A дало порожній diff.
- У робочому наборі тестів збережено повне ім’я релізу Masterplan із ревізії B. Тести неоднозначності Oculus, захисту TV-переможця та розпізнавання Guarding Stars збережено.

## Дослідницькі матеріали

- Збережено обидва історичні звіти та їхні результати. Посилання на переміщений код і команду відтворення актуалізовано. [Початкове дослідження](REVERSE_TRANSLITERATION_IMPROVEMENT.md) · [Реальне A/B](REVERSE_TRANSLITERATION_LIVE_AB.md)
- Генератор і fallback, golden-тест та синтетичні тести TMDB і координатора перенесено у файли `.go.txt`. Байти відповідають B. Історичні тести запускаються з незміненими assertions. [Генератор](testdata/reverse-transliteration-live-ab/reverse_search.go.txt) · [Golden-тест](testdata/reverse-transliteration-live-ab/reverse_golden_test.go.txt) · [Синтетичний пошук](testdata/reverse-transliteration-live-ab/reverse_recognition_test.go.txt) · [Синтетичний скан](testdata/reverse-transliteration-live-ab/app_reverse_recognition_test.go.txt)
- Збережено `reverse_titles.tsv`, 26 контрольних випадків, 218 відповідей TMDB і Go-стенд. SHA-256 розпакованих відповідей збігається з опублікованим значенням `ef2b6b737c66a3184fc844217ee68ce5226acde9ee99767da66c5a620f3476c0`. [Корпус назв](../../internal/tmdb/testdata/reverse_titles.tsv) · [26 випадків](testdata/reverse-transliteration-live-ab/cases.json) · [Записані відповіді](testdata/reverse-transliteration-live-ab/responses.json.gz)

## Відтворення

З кореня репозиторію запустити одну з команд. Потрібні Python 3.10 або новіший, локальні історичні ревізії, Go та вже завантажені залежності.

```powershell
python docs/reports/testdata/reverse-transliteration-live-ab/replay.py
python docs/reports/testdata/reverse-transliteration-live-ab/replay.py --compare-current
```

Перша команда розпаковує точні ревізії `b43a60e27e7dc1bf46274733397ba682ee2cb826` (A) і `d298c01b12d194c18fb4b29a64a384f3f3304f21` (B) через `git archive` в окремі тимчасові каталоги. Overlay додає тільки тестовий стенд. Мінімальний вміст `frontend/dist` потрібен для компіляції `go:embed`. Стенд запускає штатний координатор із записаним TMDB-транспортом і порожньою тимчасовою SQLite, зберігає `results-A.json`, `results-B.json` і `spellings.json`. Та сама команда запускає golden-тест і синтетичні тести на точній B. Для синтетичних A та I підміни з попереднього звіту застосовуються до розпакованого каталогу B. [Скрипт](testdata/reverse-transliteration-live-ab/replay.py) · [Синтетичні A/I/B](REVERSE_TRANSLITERATION_IMPROVEMENT.md#відтворення)

Команда з `--compare-current` додатково запускає стенд на поточному робочому дереві, пише `results-current.json` і звіряє його з A по кожному файлу. Для цього запуску потрібен наявний `frontend/dist` робочого дерева. Протягом усіх запусків скрипт вимикає завантаження Go-залежностей і підставляє записані відповіді. Відсутній ключ відповіді завершує перевірку помилкою.

## Приймальна перевірка

| Метрика | A | B | Поточне дерево |
| --- | ---: | ---: | ---: |
| Правильні автоматичні ID без `NeedsReview` | 4 | 4 | 4 |
| Хибні ID без `NeedsReview` | 0 | 0 | 0 |
| Правильні ID з `NeedsReview` | 1 | 1 | 1 |
| Хибні ID з `NeedsReview` | 1 | 1 | 1 |
| Unresolved | 20 | 20 | 20 |
| Файли в AI-черзі | 20 | 20 | 20 |
| Логічні TMDB HTTP-запити | 191 | 223 | 191 |
| Зовнішні запити під час відтворення | 0 | 0 | 0 |

За кожним із 26 файлів поточний результат збігся з A за типом та ID, `NeedsReview`, причиною перевірки, потраплянням у чергу AI і послідовністю TMDB HTTP-запитів. Повний JSON поточного дерева має той самий SHA-256, що й A, `8cbde0213d07335ce1f035770a6cf6dbda4e29e807002eb3df0228299fd1c11d`. SHA-256 відтворених A і B збіглися з історичним звітом. [Результат кожного файла](REVERSE_TRANSLITERATION_LIVE_AB.md#результат-кожного-файла)

Oculus відтворив хибний `movie:385938` із `ambiguous_exact` за еталона `movie:157547`. Annihilation відтворив правильний `movie:300668` із `ambiguous_exact`. Masterplan і Guarding Stars відтворили правильні `movie:1561726` та `movie:1551025` без review.

## Перевірки

- `go test ./... -count=1` пройшов у всіх 10 пакетах із тестами під час повтору поза Windows sandbox. Кореневий пакет виконався за 331,825 с, `internal/tmdb` за 7,329 с. У sandbox повний і адресний прогони відтворили відомий збій `TestPagesProcessTreeCancellation` з повідомленням `child process survived cancellation`. Після помилки доступу до системного Go-кешу прогони виконували з тимчасовим кешем.
- Адресний прогін `go test . ./internal/tmdb -run '^(TestOculusAmbiguityCanBeResolvedManually|TestFileMovieAmbiguityDoesNotFlagTVWinner|TestAutomaticExactFallback.*|TestR13A.*)$' -count=1` пройшов.
- Офлайн-відтворення A і B та порівняння поточного дерева з A пройшли. Golden-тест і синтетичні тести пройшли на історичній B. Для A та I пройшли `TestReverseRecognition` і `TestReverseScanAIQueue` з історичними підмінами за методикою початкового звіту.
- `go vet ./...` і `go build ./...` пройшли з локальними залежностями. `gofmt -l` дав порожній вивід для 120 робочих та архівних Go-файлів. `git diff --check` пройшов.

## Межі

Висновок про відновлену поведінку спирається на 26 зафіксованих шляхів та відповіді TMDB від 2 грудня 2026 року. Стенд перевіряє потрапляння в чергу AI, для її файлів зберігає unresolved у тимчасовій SQLite. Якість відповідей AI та нову видачу TMDB не вимірювали. Хибний попередній ID Oculus потребує ручної перевірки, яку вже позначає `ambiguous_exact`. Production SQLite та медіатека залишилися поза межами прогонів.

## Вердикт закриття

**ACCEPT.** Результати A відтворено, попередні регресійні перевірки пройшли, дослідницькі матеріали доступні для офлайн-повтору. Зміни залишено в робочому дереві. `HEAD` залишився на `c3bb16da44582753b2f0f78c3d7a3a761fba15cf`.
