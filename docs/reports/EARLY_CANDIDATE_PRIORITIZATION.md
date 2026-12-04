# MovieList 3.0.5 · Stage 6/7.5 — Early Candidate Prioritization & Verification

**PARTIAL офлайн.** Контрольна ревізія A — `d9e41e150a2d7fbb84570a74d8c3b08ea6b628af`. B — робоче дерево Stage 6/7.5. На контрольованих сценаріях усунуто першопричини Stage 6/7.4: ранній `vote_count` із Search, відсутність безумовного блокування через неперевіреного конкурента, невідомий runtime конкурента, неповна AI-гіпотеза та OCR-ненадійний рік. Повна оцінка цілей ≥99/104 без ручної дії потребує нового реального журналу; live TMDB та AI inference — 0, SQLite лише тимчасова.

## 1. Search vote_count у внутрішньому candidate pool

`tmdbSearchResult.VoteCount` уже декодувався, але автоматичний `recognitionCandidate` його не зберігав. Тепер кожен кандидат має `votes voteCount` + `voteSource` (`search`/`details`), які живуть лише в межах поточної операції розпізнавання:

- значення зберігається під час читання кожної Search-сторінки (`readSearch` → `mergeVote`), зокрема при повторній появі того самого typed ID;
- `missing`/`null`/`invalid` ніколи не затирають відоме значення; відоме значення коректно оновлюється; відомий нуль відрізняється від `null`;
- після typed Details їхнє значення є пріоритетним джерелом; істотні суперечності Search↔Details (подвоєння або розрив >100) логуються як `recognition_vote_count_conflict`;
- окремих HTTP-запитів заради оцінок немає, кешу немає, паралельних моделей немає — чинний тип `voteCount` перевикористано.

[recognition_votes.go](../../internal/tmdb/recognition_votes.go) · [file_recognition.go](../../internal/tmdb/file_recognition.go) · тести `TestPrioritizationVoteMergeSemantics`

## 2. Ранній порядок пріоритизації Details

Ієрархія незмінна: клас назви → сумісність року → тип → незалежні локальні докази → предметні обмеження. У межах співставної групи застосовується `vote_count` із Search (відомі перед невідомими, більші перед меншими, включно з нулем). Порядок діє в усіх movie-маршрутах без дублювання правил: `verifyCandidates` (детермінований пошук і pre-AI recovery), `rankHypothesis` (AI propose і post-AI recovery), `reviewOptions` (список кандидатів для AI, максимум три), ручні «Варіанти» (чинний `RankManualCandidates`). Подія `recognition_candidate_priority` фіксує pool із `details_slot` та `priority_reason`; `recognition_candidate_budget` показує, хто лишився поза бюджетом і з якими відомими оцінками.

Контрольований приклад (I See You): порядок Details у A був `524251, 583584, 849284` (порядок видачі), у B — `524251, 849284, 583584` (за vote_count 1761/100/17); четвертий кандидат `881118` лишився поза бюджетом.

## 3. Політика неперевірених конкурентів

Раніше будь-який сумісний неперевірений exact-конкурент блокував рішення (`unverified_competitor`). Тепер він блокує лише якщо:

- має сильніший незалежний доказ (`stronger_independent_competitor`);
- має невідомий `vote_count` (`unknown_competitor_votes`) — відсутність оцінок не прирівнюється до нуля;
- не демонструє достатнього статистичного відставання (`unresolved_equivalent_competitor`).

Якщо лідер незалежно перевірений через typed Details і домінує за відомими пошуковими оцінками (≥100 і ≥10×), його Details не витрачаються на такого конкурента — подія `unverified_competitor_dominated` / `vote_count_priority`. Конкуренти з високими відомими оцінками, навпаки, отримують пріоритет перевірки в межах чинного бюджету (видно в A/B: кандидат із 500 голосами перевіряється другим). Бюджет усе ще три typed Details на операцію.

## 4. Фінальний статистичний вибір

Пороги незмінні: `minDominantVoteCount = 100`, `minVoteCountRatio = 10.0`, ціле порівняння (працює і з фактичним нулем). Змінено умови:

- лідер має бути typed-перевіреним із підтвердженою повнометражністю (`runtime ≥ 60`, інакше `insufficient_leader_verification`);
- невідомий runtime конкурента (`0`) більше не блокує; блокує лише підтверджений short (`0 < runtime < 40`, `flpr_short_competitor`) — чинний FLPR збережено;
- для конкурентів береться відоме значення з Search або Details, Details для всіх не потрібні;
- спосіб отримання незалежного exact (original title, alias, translation) не робить кандидатів несумісними — оцінюється семантична сила класу, а не ознака `transformed`; транслітераційна гіпотеза має нижчий клас за exact;
- перевіряються всі реальні конкуренти: фіналісти та неперевірені exact із відомими оцінками.

Reason codes: `dominant_vote_count`, `insufficient_vote_count`, `insufficient_vote_ratio`, `unknown_vote_count`, `unknown_competitor_votes`, `stronger_independent_competitor`, `unresolved_equivalent_competitor`, `insufficient_leader_verification`, `flpr_short_competitor`, `insufficient_equivalent_movie_details`, `insufficient_equivalent_independent_title`, `vote_count_priority`, `unverified_competitor_dominated`.

## 5. Уникнення AI

Статистично домінуючий movie тепер завершує детермінований маршрут без AI (у A/B: I See You, Runner, Spaceman у B йдуть без AI-черги, у A йшли до AI). Якщо AI уже виконав `select`, а незалежний verifier встановив іншого домінуючого кандидата, приймається результат verifier (чинна поведінка збережена). AI context отримує опціональне `vote_count` у компактному описі кандидата (без зміни контракту recognition-v2.2); вибір до трьох кандидатів враховує оцінки, але сильніший незалежний доказ не витісняється.

## 6. Iz Tmy — першопричина та виправлення

Журнал 6/7.4: `Iz Tmy 2O16 D` → recovery-форма `Из Тьмы` → знайдено `movie:312831`, Details завантажено, але відхилено з `insufficient_title_evidence`, `title_class: none`, `year_role: uncertain`. Дві ланки розриву:

1. Для movie перевірений transformed exact (`recovery`-query + alias/translation) відкидався, коли `targetYear == 0`, — навіть якщо OCR-рік ненадійний, а кандидат у межах ±1 від нього. Тепер при `YearUncertain` береться `parsed.Year` як м’яка межа: кандидат 2015/2016 проти OCR `2O16` вважається сумісним, кандидат із далеким роком — ні (негативний тест у `TestFinalizationFilenameRecoveryWithoutRawYear`). Без року взагалі (`Konec.tura.mkv`) поведінка незмінна — B1.
2. Очищена назва файла (`CleanRecoveryTitle`, без OCR-хвоста `2O16 D`) тепер реєструється як basename-query у recovery та AI-верифікації, тому typed Details original title (`Iz tmy`) може безпосередньо збігатися з обґрунтованою формою імені файла незалежно від локалі Search, яка знайшла кандидата. Замкненого доведення немає: пошукові `search_*` назви для recovery-запитів і далі виключаються.

Результат у контрольованій трасі B: `recognition_candidate_selected tmdb_id=312831 title_evidence=reverse_transliteration:alias title_class=exact`, без review і без AI.

## 7. Dom konca vremjon — першопричина та виправлення

AI запропонував `The End of Time`; TMDB повернув правильний `movie:207686` (`The House at the End of Time`), але кандидат відхилено з `hypothesis_title_unverified` до оцінки незалежного доказу, після чого бюджет Details вичерпано. AI-назва — лише пошукова гіпотеза для discovery. Тепер у `verifyProposals` неповний збіг AI-назви (`hypothesis_title_partial_independent_evidence`) не відхиляє кандидата, якщо typed-кандидат має достатній незалежний доказ файла (exact/transliterated через Details, aliases або translations); без такого доказу — чинне `hypothesis_title_unverified`. Неточна AI-назва й далі не підтверджує identity самостійно, глобальні пороги similarity не знижено, незалежна верифікація не вимкнена, нових HTTP-запитів і повторного inference немає. У контрольованій трасі B: `movie:207686` прийнято без review.

## 8. Офлайн A/B

```powershell
python -B docs/reports/testdata/stage67_replay.py --prioritization --recorded-log logs/app.jsonl
```

A = `d9e41e1`, B = робоче дерево; однакові recorded fixtures, останній реальний журнал, історичні AI-об’єкти, контрольовані HTTP/AI. Фактичні vote_count із журналу для I See You (524251=1761, 583584=17), Runner (1377237=917, 1477049=2), Spaceman (636706=1150, 1323140=0), The Guest (241848=2263, 314305=6). Неперевірені конкуренти (881118, 1760216) — окремі синтетичні сценарії: низький відомий (5/3), фактичний нуль, відсутній, конкурентний (500); такі значення позначені синтетичними й ніде не підмінені нулем. [Результати](testdata/stage675_results.json) · [діагностика](testdata/stage675_diagnostics.jsonl)

| Метрика | A | B |
| --- | ---: | ---: |
| Synthetic 20 пар: correct без review | 13 | **14** |
| Synthetic: unresolved / AI-черга | 5 / 4 | **4 / 3** |
| Synthetic: Search / Details GET | 29 / 52 | 28 / 53 |
| Quality 24 сценарії: correct без review | 18 | **19** |
| Quality: unresolved / ручні дії | 4 / 5 | **3 / 4** |
| Quality: AI inference | 8 | **7** |
| Quality: Search / Details / TMDB GET | 128 / 26 / 154 | 122 / 26 / 148 |
| Controlled 8: I See You (низький/нульовий unverified) | хибний 583584 із review через AI | **524251 без review, без AI** |
| Controlled: I See You missing / конкурентні голоси | хибний із review | хибний із review / unresolved (консервативно) |
| Controlled: Runner | хибний 1477049 із review | **1377237 без review, без AI** |
| Controlled: Spaceman | unresolved | **636706 без review, без AI** |
| Controlled: The Guest | 241848 без review | 241848 без review (контроль) |
| Controlled: Dom konca vremjon | unresolved | **207686 без review** |
| Якість: Iz Tmy OCR | unresolved + B1 | **312831 без review** |
| Якість: Konec tura без року, Taking Chance без alias, Odnim menshe, Master i Margarita | B1/unresolved/блокування | без змін (захист регресій) |

Порядок Details змінився саме через vote_count: I See You A `524251, 583584, 849284` → B `524251, 849284, 583584`; кандидат із 500 голосами перевіряється раніше за 17. Зменшення NeedsReview не видано за успіх: кожен прийнятий випадок звірено з oracle; I See You з невідомими голосами навмисно лишається AI/review, а не приймається.

## 9. Діагностика

Нові події: `recognition_search_candidate` (typed ID, query, локаль, назви, рік, `vote_count`/`vote_count_state`/`vote_source`), `recognition_candidate_priority` (pool, `details_slot`, `priority_reason`), `recognition_candidate_budget` (хто поза бюджетом із голосами), `recognition_vote_count_conflict`, розширені `recognition_statistical_tiebreaker` (per-candidate `verified`/`vote_source`, `unverified_candidates`), `recognition_candidate_unverified` (коди `unverified_competitor_dominated`, `vote_count_priority`), `ai_hypothesis_title_mismatch`. 488 рядків контрольованих трас B не мають дубльованих JSON-ключів. Аналізатор оновлено (нові msg і поля, лічильники `search_candidate_votes`, `candidate_priority`, `candidate_unverified`, `statistical_tiebreaker_unverified`, `vote_count_conflicts`, `hypothesis_title_mismatch`); suite аналізатора 16/16, `analyze_logs.py` відпрацював на фактичному `logs/app.jsonl`.

## 10. Тести, збірка, межі

- `go test -p 1 ./... -count=1` — усі пакети пройшли (відомий flaky `TestPagesProcessTreeCancellation` цього разу пройшов; окремий прогін на A відтворював його раніше, приховувати не стали).
- Нові тести: `recognition_prioritization_test.go` (merge- семантика vote_count, порівняння/домінування, політика unverified-конкурентів 5 сценаріїв, Spaceman runtime 0, partial AI-гіпотеза, AI context із vote_count); оновлені `recognition_votes_test.go`, `r15a_numeric_title_test.go` (порядок Details за vote_count), `recognition_recovery_test.go` (OCR-ненадійний рік ±1 приймається, далекий — ні).
- `npm --prefix frontend test` пройшов; `go vet ./...`, `gofmt`, `git diff --check` чисті; Python suite аналізатора 16/16.
- Ізольована Wails-збірка v2.16.0 (Go 1.27.1, Node 24.19.0, temp-копія, `GOFLAGS=-buildvcs=false CGO_ENABLED=0`): `movielist-app.exe` windows/amd64 зібрано за 14,985 с; EXE в репозиторії не створювався. Версія 3.0.5 не змінена, git-операції не виконувалися.
- Live TMDB та live AI — 0; production SQLite не відкривалася; субагенти не запускалися.

### Залишкові обмеження

- Ціль ≥99/104 без ручної дії на контрольній медіатеці потребує нового реального журналу; офлайн A/B охоплює recorded fixtures і 32 контрольовані сценарії.
- Неперевірений конкурент із невідомими оцінками свідомо блокує статистичний вибір — це захист від прихованої хибної identity, а не промах.
- `I See You` з відсутніми vote_count у обох кандидатів лишається AI/review навіть із сильним домінуванням — потрібні фактичні відповіді Search.
- Предметне блокування `Master i Margarita` (`production_country_ru`) незмінне і рахується окремо від технічних промахів.

## Вердикт

**PARTIAL офлайн.** Офлайн-критерії Stage 6/7.5 виконані: контрольні фільми (I See You 524251, Runner 1377237, The Guest 241848, Spaceman 636706, Iz Tmy 312831, Dom konca vremjon 207686) у контрольованих сценаріях дають правильні identity без review і без AI там, де це детерміновано можливо; регресії (strict TV, Rick and Morty, Futurama S8, B1/B2/B3, STOP, захист підтверджень, «Варіанти», JSONL без дубльованих ключів) пройдені. Реальне приймання на 104 файлах залишено відкритим до перевірки нового журналу.
