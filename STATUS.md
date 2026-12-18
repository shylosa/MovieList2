# MovieList — Project Status

## Version / HEAD
- **Version:** `3.2.0` (`internal/version/VERSION`)
- **HEAD:** `5697325` (`main`)
- **Date:** 2026-12-18

## Last Completed
- **Пріоритет домінуючого `vote_count` над `newest()` із `NeedsReview` (`internal/tmdb/recognition_votes.go`, `recognition_rank.go`, у робочому дереві):**
  - Коли серед кількох `exact`-фіналістів різних років без року у файлі один статистично домінує за голосами (`voteDominates`: `>= 100` і `>= 10×`), `choose()` через `dominantVotesForReview` обирає саме його (наприклад, *Sherlock* 2010 `tv:19885` замість 4-голосного `tv:224755` 2023) із `NeedsReview = true` (`ambiguous_exact`) і `reason_code = "dominant_vote_count_review"`. Додано `TestDominantVotesBeatsNewestWithReview`.
- **Захист AI `select`, резерв слоту `ru-RU` і зниження пріоритету `SU` (`internal/tmdb/`, у робочому дереві):**
  - `plausibleAISelection` відхиляє слабкий вибір AI (`dominant_verified_competitor` / `dominant_unverified_competitor`), якщо в пулі є `exact`-конкурент не гіршого року з домінуючим `vote_count` (`voteDominates`).
  - Для кириличних запитів без року (`!filtered && len(r.ukSearches) > 0`) `verifyCandidates(titleExact, ...)` резервує 1 слот Details під `ru-RU` fallback, щоб сильніший сучасний кандидат із `ru-RU` отримував Details.
  - У `countryPolicy` введено `countrySU` (`countryNeutral < countrySU < countryRUPre2000 < countryRU2000s < countryBlocked`): `SU` не блокується жорстко як `RU >= 2010`, але програє нейтральним країнам у `compare` і опускається після них у `reviewOptions`. Додано тести `TestCyrillicNoYearReservesRuSlotAndRejectsWeakSUAgainstDominantModern` і оновлено `scan_gaps_test.go`.
  - У ручному пошуку «Варіантів» (`SearchManualCandidates`, `internal/tmdb/search.go`) для запитів без року з російськими маркерами (`LanguageRussian`) або неоднозначною кирилицею без популярного `exact` на `uk-UA` (`votes < 100`) каскад добирає також `ru-RU`, тож популярні локалізовані фільми (як `movie:13972`, 2008) піднімаються на перші позиції без ручної підказки. Додано тести в `candidate_search_test.go`.
- **Фікс `compatible_candidates` у AI `propose` (`internal/tmdb/recognition_ai.go`, у робочому дереві):**
  - `rankHypothesis` тепер рахує `compatible_candidates` як `len(proposed) + len(outside)` (без відсіяних `insufficient_search_title_evidence`), тож супутні `partial`-записи на кшталт `"The Making of …"` не блокують захищене прийняття з `NeedsReview` (`filename_title_unverified`). Додано тест `TestAIProposeGuardedReviewIgnoresWeakPartialMakingOfCompetitor`.
- **UX підтвердження в Редакторі (`frontend/src/editor-state.js`, `main.js`, `style.css`, у робочому дереві):**
  - В інспекторі додано конвеєр перевірки: після `✓ Підтвердити` у фільтрі «Потребують перевірки» показується 3-сек банер `✓ Підтверджено: «…»` і автоматично відкривається наступний запис (якщо залишився), плюс клавіатурна навігація `↑`/`↓`.
  - У рядках таблиці Редактора поруч з іконкою ока додано швидку кнопку підтвердження `✓` (для `tmdb_id > 0 && needs_review`, із 3-сек плашкою в заголовку) та кнопку пошуку «Варіанти» (`🔍`, для нерозпізнаних `tmdb_id == 0` — одразу відкриває інспектор і запускає пошук варіантів). Додано тести в `frontend/src/test-runner.mjs`.
  - Синхронізовано редактор `settings.json` (`settingsJsonEditor.invalidate()` у `frontend/src/settings-json-editor.js`, `folder-tables.js`, `model-tables.js`, `main.js`): зміни з вкладок «Папки сканування» і «Моделі ШІ» автоматично оновлюють вкладку «Конфігурація» при повторному відкритті (без втрати незбережених ручних правок).
- **Фікс повторного прапорця `duplicate_tmdb_id` після `ConfirmMovieReview` (`internal/storage/storage.go`, `app.go`, у робочому дереві):**
  - `ConfirmMovieReviewWithChange` позначає підтверджений автоматичний запис `recognition_source = "manual_confirmed"` (зберігаючи явні `manual_id`/`manual_title`/`imdb`), а `duplicateMovieIdentitiesForReview` пропускає `manual_confirmed`, щоб аудит дублікатів на старті не повертав підтверджені записи до списку перевірки. Додано тест `TestConfirmMovieReviewSurvivesDuplicateIdentityAudit`.
- **Захист від хибного `movie → tv` розпізнавання (`internal/tmdb/`, `recognition_coordinator.go`, у робочому дереві):**
  - `yearClass`, `recognitionReview`, `authoritativeCountryBlock` і `plausibleYear` тепер перевіряють явний `targetYear` (`year_role == "release"`) також для не-strict `tv` (у детермінованому маршруті та AI-верифікації), не зачіпаючи `StrictTV` (`targetYear == 0`).
  - Додано `ParsedFile.SingleVideoFile` з фактичної кількості відеофайлів на диску (`runTMDBScan`, `applyManualGroupedTV`): одиничний файл без серіальних маркерів не виконує автоматичний fallback `movie → tv` (включно з `recognizeDualTitle` та AI `propose`), зберігаючи виняток `weak_episode_number` у підпапках і ручний явний вибір `tv`.
  - Додано регресійні тести `TestNonStrictTVYearAndSingleVideoFileGuard` та `TestAutomaticScanAndManualFixSingleFileSkipTVFallback`.
- **Реліз `3.2.0` (`5697325`):**
  - Порядок моделей Gemini зі збереженням порядку з `settings.json`, спрощення `scan_folders` / `excluded_folders` + `settings.example.json`, `BuildMode`-залежний `log_level` + `build.ps1`, консолідація кореневих тестів і фікс синхронізації скролу/підсвітки редакторів `settings.json` / `.env`.
- **Об’єднана панель «Конфігурація» (`988ba71`):** вкладки «Конфігурація» (`settings.json`) і «Ключі API» (`.env`) зі спільним бейджем стану.
- **Сиквели, двомовні назви, парсер і ручний підбір кандидатів (`078083e`..`988ba71`):** підтримка римських цифр, франшизних слів-зв’язок, двомовних назв `RU + EN`, апострофів, парсера `go-ptn`, єдиний розумний пошук кандидатів і фікс Groq `json_schema`.

## Current Focus (WIP)
- Правки розпізнавання (`movie → tv`, `propose`, `SU`/голоси/`ru-RU` слот), `ConfirmMovieReview` та UX Редактора в робочому дереві (очікують перевірки та коміту користувачем).

## Known Issues / Backlog
- Відкладені позиції аудиту (`00-action-plan.md`): `02/C-1` (ключ серіальної папки `movies.filename`), `03/M-3` (`score > 0.95` у `matchTitle`), `02/L-2` (`ProviderModels` у `models.ts`).
- Відкладені позиції `ROADMAP.md`: F08 (байтові ліміти HTTP), F09 (ротація журналу), F10 (whitespace у bindings/звіті), F13 (невикористані policy helpers).
- Оновити історичні згадки Grok і `.env`/SQLite-налаштувань у `AGENTS.md` та `docs/` окремим doc-комітом.

## Next Step
- Перевірити `git diff` / прогнати скан користувачем і за рішенням користувача закомітити правки.
