# Незалежна перевірка Stage 6/7.5

**REJECT за офлайн-критеріями.** На контрольованих даних B зберігає хибні identity без `NeedsReview`. На A обидва негативні сценарії залишаються без автоматичного прийняття. Реальне приймання ≥99/104 відкрите.

Перевірено 2026-12-04. A — `d9e41e150a2d7fbb84570a74d8c3b08ea6b628af`, B — робоче дерево Stage 6/7.5 поверх того самого HEAD, версія 3.0.5. Методика охопила аудит diff від Search до рішення, штатний A/B з наявним журналом, адресні mock-тести, штатні suites і Wails-збірку в тимчасовій копії. Live TMDB, live AI та доступ до production SQLite — 0.

## Знахідки

### P0. AI propose і post-AI recovery втрачають істотного конкурента за межами бюджету

`rankHypothesis` передає аргументи в `compareVotesDesc` у зворотному порядку. У mock-сценарії з рівними доказами Details для кандидата з 3 голосами ідуть перед кандидатом із 900. Той самий компаратор визначає, чи рівнозначний кандидат за межами бюджету. Різниці в голосах достатньо, щоб пропустити `overflow` без перевірки порогів 100 і 10×.

У другому тесті чотири однойменні результати AI Search мають 10, 11, 12 і 20 голосів. Typed Details для `movie:41` і oracle `movie:44` містять незалежний exact alias. A лишає неоднозначність. B запитує Details 41, 42, 43 і приймає `movie:41` без review. Виправлення порядку Details має супроводжуватися окремою перевіркою достатності доказів для рішення. [Ранжування AI](../../internal/tmdb/recognition_ai.go#L521) · [Виклик у post-AI recovery](../../internal/tmdb/recognition_recovery.go#L241)

### P0. Recovery приймає Search-збіг без незалежного підтвердження

`recoverTitle` реєструє очищений OCR basename як звичайний `basename`. Для нього в `prove` не діють перевірки `search_*` та OCR-сумісності, передбачені для transformed evidence.

Для `Iz.Tmy.2O16.D.mkv` mock Search повертає original title `Iz Tmy`. Details того самого ID повертають сторонню назву, 2010 рік і порожні aliases/translations. A залишає запис невирішеним. B приймає `movie:42` без review з `title_evidence=basename:search_original`. Очищений basename має перевірятися за незалежним джерелом назви з урахуванням OCR-сумісності. [Реєстрація basename](../../internal/tmdb/recognition_recovery.go#L51) · [Перевірка title evidence](../../internal/tmdb/recognition_rank.go#L88)

### P1. Статистичне рішення залежить від порядку Search

`choose` порівнює неперевіреного конкурента з `finalists[0]` до вибору статистичного лідера. За голосів `42=1000, 41=20, 43=15, 44=5` Details в обох прогонах запитуються в порядку 42, 41, 43. Якщо Search починається з 42, результат 42 без review. Якщо Search починається з 41, результат unresolved. Силу конкурентів поза бюджетом слід оцінювати відносно підтвердженого лідера. [Вибір першого фіналіста](../../internal/tmdb/recognition_rank.go#L484) · [Рання перевірка конкурента](../../internal/tmdb/recognition_rank.go#L511)

### P1. Стани голосів і діагностика пріоритету неповні

Для нового ID `mergeVote` відкидає `null` та `invalid`, тож у candidate pool вони збігаються з missing. Відомий нуль зберігається. Search log містить `row_vote_count_state`, але розрізнення губиться в наступних подіях. Search log також не містить фактичного original title рядка. Відкладений priority log читає вже оновлені Details votes і може позначати `vote_count_priority`, коли голоси не визначали порядок. У збереженій вибірці JSONL 36 записів, тоді як звіт вказує 488. [Merge](../../internal/tmdb/recognition_votes.go#L18) · [Search log](../../internal/tmdb/file_recognition.go#L480) · [Priority log](../../internal/tmdb/recognition_rank.go#L226) · [Збережена вибірка](testdata/stage675_diagnostics.jsonl)

## Штатне A/B

`python -B docs/reports/testdata/stage67_replay.py --prioritization --recorded-log logs/app.jsonl` завершився з кодом 0 із тимчасовим `GOCACHE`. Для recorded composite відтворено 8 із 74 повних пар, 66 без повного покриття. Обидві версії дали по 3 правильні автоматичні identity, 5 unresolved, 26 Search і 3 Details GET. На 20 synthetic парах правильні без review 13→14, правильні з review 2→2, unresolved 5→4, AI-черга 4→3 та Search/Details 29/52→28/53.

| Метрика | Quality 24, A → B | Stage 6/7.5 controlled 8, A → B |
| --- | ---: | ---: |
| Правильні identity без review | 18 → 19 | 1 → 6 |
| Правильні identity з review | 0 → 0 | 0 → 0 |
| Хибні identity без review | 0 → 0 | 0 → 0 |
| Хибні identity з review | 1 → 1 | 5 → 1 |
| Unresolved | 4 → 3 | 2 → 1 |
| Правильні / хибні B1 | 4/0 → 3/0 | 0/0 → 0/0 |
| Ручні дії за oracle | 5 → 4 | 7 → 2 |
| AI inference | 8 → 7 | 7 → 3 |
| Search / Details GET | 128/26 → 122/26 | 21/20 → 16/20 |
| Сумарний час mock-прогону | 7444 → 7151 мс | 300 → 238 мс |

B правильно розпізнав I See You з низькими або нульовими голосами неперевіреного конкурента, Runner і Spaceman без AI. The Guest залишився без review. За missing у конкурента I See You лишився хибний `movie:583584` з review. Dom konca vremjon дав `movie:207686` без review після одного AI inference. Позитивна фікстура Iz Tmy дала `movie:312831` без AI за незалежним alias. Master i Margarita лишився заблокованим за політикою країн. Даних для оцінки цілі ≥99/104 і часу реального сканування бракує. [Harness](testdata/stage67_replay.py) · [Звіт реалізації](EARLY_CANDIDATE_PRIORITIZATION.md)

## Перевірки і відтворення

- `go test -p 1 ./... -count=1` пройшов для всіх внутрішніх пакетів. У root package впав `TestPagesProcessTreeCancellation` з `child process survived cancellation`. Окремий запуск на A відтворив той самий збій.
- `npm --prefix frontend test`, `go vet ./...`, `gofmt -l` і 16 тестів аналізатора пройшли. Аналізатор прочитав фактичний JSONL. Окрема перевірка пар ключів не знайшла дублікатів у 4624 рядках свіжих B-трас та 36 рядках збереженої вибірки.
- `build.ps1` у тимчасовій копії зібрав EXE Windows amd64, 28 237 824 байти. Wails 2.16.0, Go 1.27.1, Node 24.19.0. SHA-256 `415DB60B3ED7BEFD10CD6B66165F5422C56DB3EAA28F53104191DB0B819B16BC`.
- П’ять адресних тестів відтворюють чотири знахідки. Go overlay підключає їх без зміни пакета. [Тести рев’ю](testdata/stage675_review_test.go.txt)

~~~powershell
$reviewFixture = (Resolve-Path 'docs/reports/testdata/stage675_review_test.go.txt').Path
$reviewOverlay = Join-Path ([IO.Path]::GetTempPath()) ('stage675-review-' + [guid]::NewGuid() + '.json')
$reviewTarget = Join-Path (Get-Location) 'internal/tmdb/stage675_audit_test.go'
@{ Replace = @{ $reviewTarget = $reviewFixture } } |
    ConvertTo-Json -Depth 3 | Set-Content -LiteralPath $reviewOverlay -Encoding ASCII
go test -overlay $reviewOverlay ./internal/tmdb -run '^TestReviewStage675' -count=1
~~~

