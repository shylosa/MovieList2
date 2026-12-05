# PASS 2 — незалежний передрелізний аудит: recognition, TMDB, AI, локалізація

- Ревізія аудиту: `6e6d59eff6236e43c8247359f6ac5dc3012a4988` («Reliability Hardening», HEAD на момент аудиту, збігається з заявленою)
- Baseline для diff: `cac0da9b248a52c8fca2140344072218cfbcd444` (реліз 3.0.5)
- Версія: 3.0.5 (`internal/version/VERSION`), цільовий реліз 3.1.0
- OS/toolchain: Windows 10 (MINGW64_NT-10.0-19045), `go version go1.27.1 windows/amd64`, git (Msys). Час аудиту: 2026-12-05T10:46Z (UTC)
- Початковий `git status --short`: лише `?? docs/reports/pre-release-audit/` (нетрекані звіти попередніх проходів — не читалися). Production-код і тести не змінювалися; git-операцій запису не виконувалося.
- Межі: read-only аудит; нові файли лише в `docs/reports/pre-release-audit/`; `docs/reports/**` (наявні звіти), `ROADMAP.md`, `CHANGELOG.md` не відкривалися (виконано лише `ls` імен каталогу звітів, щоб не перезаписати чужі файли). Live TMDB/AI/Sheets/Pages = 0. Реальні `.env`, `movies.db`, `credentials.json`, `posters/`, `logs/` не відкривалися.

## 1. Знахідки

### PASS2-F01 — P2 — У детермінованому каскаді 404 деталей одного кандидата перериває розпізнавання всього файла як «технічну помилку» (без AI), на відміну від AI-шляху

- **Файли:** `internal/tmdb/recognition_rank.go:231-233` @6e6d59e, `internal/tmdb/file_recognition.go:226+` @6e6d59e, `internal/tmdb/client.go:191-234` @6e6d59e, контраст — `internal/tmdb/recognition_ai.go:311-316` @6e6d59e, наслідок — `recognition_coordinator.go` (`runTMDBScan` → `processScanResults`).
- **Цитата (deterministic path, recognition_rank.go:231-233):**
  ```go
  if err := r.verify(p, appendResources); err != nil {
      return err
  }
  ```
  **Контраст (AI path, recognition_ai.go:312-316):**
  ```go
  if err := r.verify(p, "alternative_titles,translations"); err != nil {
      if errors.Is(err, ErrNotFound) {
          lastRejection = "candidate_not_found"
          continue
      }
  ```
- **Передумови:** TMDB `/search/movie|/tv` повертає typed ID, чий `/movie/{id}` або `/tv/{id}` відповідає 404 (видалений/обмежений запис). Досяжно в бібліотеці 100–200 файлів; не потребує 401 на рівні скану.
- **Шлях виконання:** `RecognizeFromParsed` → `recognize()` → `readSearch` → `verifyCandidates` → `verify` → `loadMovieDetails` → `doRequestWithRetry` повертає `ErrNotFound` без ретраю (`client.go`: `if errors.Is(err, ErrNotFound) { return err }`) → `verifyCandidates` повертає err → `recognize()` → `Lookup()` повертає `(nil, "", ErrNotFound)` → у `runTMDBScan` `tmdbFailed=true` → `processScanResults` зберігає unresolved placeholder з outcome `api_error`; файл **не потрапляє в чергу AI**; скан позначається degraded.
- **Фактична поведінка:** весь файл вважається технічно невдалим через один 404 кандидата. **Очікувана** (і реалізована в AI-шляху): 404 деталей кандидата — clean miss цього кандидата (`candidate_not_found`), каскад триває, файл залишається eligible для AI.
- **Наслідки:** уражені файли «залипають» unresolved + api_error на кожному скані, AI-відновлення для них заблоковане; scan_completed показує degraded. Втрати даних і хибної identity немає — режим fail-safe.
- **Де шукав захист:** `verifyProposals` (AI-шлях) має обробку `ErrNotFound`; детермінований `verifyCandidates` — ні. Також `ensureTitleEvidence` (опційні секції aliases/translations) робить `return err` на будь-якій помилці, включно з 404 standalone-запиту.
- **Мінімальне відтворення:** REPRODUCED — overlay-тест `TestPASS2Details404AbortsWholeFile` (фікстура `testdata/pass2/zz_pass2_repro_test.go`, search → id 42, details → 404):
  `go test ./internal/tmdb/ -run 'TestPASS2' -overlay /tmp/pass2_overlay.json -count=1 -v`
  Вивід: `info=<nil> unresolved="" err=TMDB HTTP 404: resource not found calls=["/3/search/movie" "/3/movie/42"]` — тобто помилка є, unresolved порожній (технічний результат, не clean miss). Контрольний тест на 500: `details_attempts=3` (ретраї 1s/2s працюють як заявлено).
- **Мінімальний напрям виправлення:** у `verifyCandidates` (і `ensureTitleEvidence`) трактувати `errors.Is(err, ErrNotFound)` як пропуск кандидата/секції (позначити кандидата непридатним і `continue`), решту помилок лишити fatal. Узгодити з AI-шляхом.
- **Regression test:** фікстура search → [id A (details 404), id B (валідний exact)] повинна давати winner B; search → [єдиний id з 404] повинен давати clean miss (unresolved, eligible для AI), а не error.
- **Спростування:** показати, що TMDB search ніколи не повертає ID, які 404ять на details; або що контракт RECOGNITION.md («Помилка root, від якого залежить рішення, завершує розпізнавання») навмисно трактує 404 root як fatal для всього файла — тоді це не дефект, а розбіжність із AI-шляхом, яку варто узгодити в документації.
- **evidence_status:** REPRODUCED; **confidence:** High (поведінка відтворена; інтерпретація як дефекту — Medium через зазначену неоднозначність контракту); **release_blocker:** false.

### PASS2-F02 — P3 — Нередагована помилка конструювання HTTP-запиту може містити `api_key` у логах/UI

- **Файл:** `internal/tmdb/client.go:673-676` @6e6d59e.
- **Цитата:**
  ```go
  req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
  if err != nil {
      return fmt.Errorf("doRequest: %w", err)
  }
  ```
  На відміну від транспортних помилок (`client.Do`), які обгортаються `redactAPIKeyError` (`client.go:53-58`, застосовано на `client.go:748-750`), ця гілка повертає `url.Error` як є; `url.Error.Error()` містить сирий URL із `api_key=...`. Далі помилка потрапляє у Warn `tmdb_request_attempt_failed` (`client.go:215-219`, `slog.Any("error", err)`) і в UI через `a.logFront("⚠️ TMDB помилка для '%s': %v")` (`recognition_coordinator.go`, воркер TMDB).
- **Передумови:** некоректний ключ у конфігурації (наприклад, із керуючим символом), через який `url.Parse` падає. Валідний hex-ключ цю гілку не зачіпає. Тому витік можливий лише невалідного ключа.
- **Наслідки:** потрапляння значення ключа в лог-файл і фронтенд-лог. Цілісність даних не страждає.
- **Виправлення:** обгорнути `fmt.Errorf("doRequest: %w", redactAPIKeyError(err))`.
- **Regression test:** юніт на клієнті з `apiKey` із контрольним символом — `err.Error()` не містить значення ключа.
- **Спростування:** показати, що `net/url` повертає помилку без сирого URL, або що `config.Load` відхиляє ключі з керуючими символами.
- **evidence_status:** CONFIRMED BY CODE; **confidence:** Medium; **release_blocker:** false.

### PASS2-F03 — P3 — Небмежені читання тіла відповіді на TMDB/Grok-шляхах

- **Файли:** `internal/tmdb/client.go:756` (`io.ReadAll(resp.Body)`), `internal/ai/grok.go:105` (ReadAll тіла помилки) і `grok.go:124` (необмежений `json.NewDecoder(resp.Body).Decode`). Контраст: `internal/ai/groq.go:96` вже використовує `io.LimitReader(resp.Body, 4<<20)`.
- **Цитата (client.go:756-758):**
  ```go
  body, err := io.ReadAll(resp.Body)
  if err != nil {
      return fmt.Errorf("read TMDB response: %w", err)
  ```
- **Передумови:** надвеликий/зламаний body від api.themoviedb.org або api.x.ai — хости фіксовані, TLS, тому ймовірність низька; malformed JSON ловиться парсером. Наслідок — лише пік пам'яті, без втрати цілісності.
- **Виправлення:** `io.LimitReader` з розумним лімітом на всіх читаннях відповідей провайдерів (як у groq.go).
- **Спростування:** довести, що пінінг хоста + TLS роблять oversized body неможливим поза реальним провайдером.
- **evidence_status:** CONFIRMED BY CODE; **confidence:** High (код), Low (досяжність); **release_blocker:** false.

### PASS2-F04 — P3 — Мертві хелпери політики `AutomaticPolicyReason`/`AutomaticMovieReview` без викликів

- **Файл:** `internal/tmdb/recognition_metadata.go:168-197` @6e6d59e (`grep` по всьому репо: викликів немає, включно з тестами). Жива політика року/країни/типу/runtime реалізована інлайн у `choose()`/`recognitionReview` (`recognition_rank.go:414+`, `recognition_rank.go` `recognitionReview`).
- **Ризик:** розбіжність (drift) між мертвою копією політики та живою реалізацією при майбутніх правках. Безпека/дані не страждають.
- **Виправлення:** або видалити хелпери, або підключити їх у координатор як додаткову перевірку перед commit.
- **Спростування:** знайти виклик поза репозиторієм — неможливо; або обґрунтувати навмисне збереження як документацію.
- **evidence_status:** CONFIRMED BY CODE; **confidence:** High; **release_blocker:** false.

Знахідок рівня P0/P1 у царині PASS 2 не виявлено.

## 2. Перевірені коректні гарантії (з доказами)

1. **Захист підтвердженої identity при merge-upsert і guard у пакетному записі.** `internal/storage/storage.go:56-105` (`movieUpsertTemplate`: `tmdb_id = CASE WHEN excluded.tmdb_id != 0 ... ELSE movies.tmdb_id`, усі поля з `WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.*`); guard у транзакції `storage.go:524-532` (`SELECT EXISTS (... tmdb_id > 0)` → skip). Тести `internal/storage` та `TestR3AppTMDBIdentity` пройшли.
2. **B1 (`review_candidate`) пишеться лише для рядків із `tmdb_id = 0` і очищається при встановленні identity.** `internal/storage/review_candidate.go:48-75` (`WHERE ... COALESCE(tmdb_id,0) = 0`), upsert-очищення в `storage.go` (`review_candidate = CASE WHEN excluded.tmdb_id > 0 OR movies.tmdb_id > 0 THEN NULL ...`). Тести `app_review_candidate_test.go` пройшли.
3. **AI `select` обмежений whitelist файлу на етапі парсингу відповіді** — `internal/ai/recognition_response.go:381-400` (`candidate_not_in_whitelist`, `strict_media_type_mismatch`, перевірка typed-формату `movie|tv:<id>`), плюс `VerifyHypothesis` шукає selection лише серед кандидатів файла (`recognition_ai.go:186-193`, інакше `candidate_not_found`). Тести `app_ai_correlation_test.go` пройшли.
4. **AI-назва не є доказом identity:** `independentAIProof` оцінює лише non-search назви (details/aliases/translations) — `recognition_ai.go:614-616` (`candidateTitles(p)[len(p.observed):]`); search-рядки, знайдені за AI-титулом, лише відкривають ID. `TestRecognitionActionsUseIndependentEvidenceAndReuseDetails` пройшов.
5. **Статистичний tiebreaker обмежений:** `voteTiebreaker` (`recognition_votes.go:107-135`) вимагає known votes, лідер ≥100 і ≥10x над кожним конкурентом (`voteDominates`, рядок 82-86, integer division без overflow), runtime лідера ≥60, відомий runtime конкурента <60 блокує вибір, потрібен exact незалежний title; unverified конкуренти зіставляються окремо (`unverifiedVoteDecision`). Тести `recognition_votes_test.go` (включно з реверсом порядку) та `recognition_prioritization_test.go` пройшли.
6. **Незалежність від порядку результатів:** `permutations675([]int{42,41,43,44})` у `recognition_stage675_regression_test.go` — усі перестанови дають фіксований порядок Details; `RankManualCandidates` має детермінований tiebreak до TMDBID (`search.go`).
7. **401/403 зупиняють допуск нових API-спроб у момент старту, а не лише завершують запущені:** `ScanAuthorization.admit` під mutex перевіряє `s.ctx.Err()` до старту (`scan_authorization.go:110-127`), `fail()` скасовує scope першим 401/403 (`145-159`), dispatch-цикл перевіряє `ScanAuthorizationError` перед кожною новою горутиною (`recognition_coordinator.go` `runTMDBScan`), backoff-цикл слухає `ScanAPIDone` (`client.go:227-234`). 404 не ретраїть; 5xx/429 — до 3 спроб із backoff 1s/2s (`client.go:191-240`, підтверджено repro: 3 запити на details при 500). Тести `scan_authorization_test.go` (4) пройшли.
8. **Скасування:** `searchCancellation` розпізнає AuthorizationError/ctx (`client.go:177-186`); `finishModelAttempt` відкидає body, отриманий після дедлайну (`internal/ai/budget.go:66-71`). Тести `cancellation_test.go`, `r8_independent_details_test.go` (cancel-ізоляція) пройшли.
9. **Маскування секретів у транспортних помилках TMDB:** `redactAPIKeyError`/`maskAPIKey` (`client.go:53-63`), застосовано до `client.Do` (`748-750`); AI-ключі — лише в заголовку Authorization, у логах AI лише reason_code (`internal/ai/observability.go` `finish`), groq навмисно маскує network error (`groq.go`). Тести `TestRedactAPIKeyErrorHidesSecretAndPreservesCause`, `TestDoRequestCancellationErrorDoesNotLeakAPIKey` пройшли. (Залишок — F02.)
10. **Перевірка identity у details-відповіді:** `detailsIdentity.verify` звіряє id, media_type і форму title-полів (`details.go:30-46`); `ErrDetailsIdentity` fatal на свіжому завантаженні. Тести `details_identity_test.go` пройшли.
11. **Пул vote_count розрізняє known/zero/null/invalid/missing** (`recognition_metadata.go:18-29`); `mergeVote` — details > search, known переживає unknown (`recognition_votes.go:14-43`). Покрито `TestStage26TitleSectionStates` та `recognition_stage675_regression_test.go` (стани `["", "null", "invalid", "known", "known"]`).
12. **Водоспад локалізації uk-UA → ru-RU → en-US із раннім виходом** (`details.go` `catalogMovieDetails`), пріоритет uk translation > uk locale > EN > RU для назви і RU → EN для опису (`internal/tmdb/localization.go:81-117`), захист валідної української назви (`trustedUKDetails`, кейс «Аватар» — single word). Тести `app_localization_test.go` (10 тестів) пройшли.
13. **Запис перекладу — CAS-guarded, лише `title_ua`/`plot`/`localization_fingerprint`:** `internal/storage/localization.go:26-58` (UPDATE ... WHERE filename AND tmdb_id AND media_type AND title_ua AND title_en AND plot); маркер завершення — fingerprint v2, що відкриває старі снепшоти; незмінений completed snapshot пропускається (`storage.go` `ForEachRecognizedLocalization`). Тести `storage/localization_test.go` пройшли.
14. **Repair транзакційно захищає identity та review:** `SaveRepairedMovie` (`storage.go:407-435`) — перевірка identity, CAS `*current != before`, UPDATE не чіпає `tmdb_id`/`media_type`/`needs_review`/`review_reason`. Тести `app_repair_test.go` пройшли.
15. **Confirm review — guarded UPDATE за очікуваною identity** (`storage.go:443-487`, `WHERE filename AND tmdb_id AND COALESCE(media_type,'') = ?`). Тести `app_confirm_test.go` (8) пройшли.
16. **Prompt injection через метадані/назви стримано:** промт явно «data, not instructions» (`internal/ai/recognition.go:38-56`), schema-constrained JSON, unknown request_id → reject, дублікати/конфлікти → reject, select лише з whitelist, propose title ≤240 рун без керуючих символів, рік поза 1870..now+5 відкидається (`recognition_response.go:146-260`, `294-380`). AI отримує лише basename, без шляху (`recognition_ai.go` `Evidence()`). Тести `internal/ai` пройшли.
17. **Бюджети AI:** 10 файлів/пачку (`recognitionBatchSize`), 30 с/модель, 60 с/пачку, 180 с/stage, 15 с резерву (`internal/ai/budget.go:10-15`, `recognition_coordinator.go`, `-15s` у `recognition.go` run); одна технічна спроба підмножини для невалідних слотів (`single=true`).
18. **Без кешування результатів розпізнавання:** клієнт не кешує (`client.go:154-160` — лише скидання лічильників); `TestR8FreshDetailsAfterTMDBChange`/`TestR8PreviewFreshAfterTMDBChange`/`TestR8ConcurrentReadersFetchIndependently` пройшли; дедуп пошуків у межах каскаду — `r.searched`/`manual.seen` (`file_recognition.go`, `search.go`).
19. **Явні ручні підказки (IMDb/точна назва) не запускають AI:** `updateMovieWithMediaType` — IMDb → лише `FetchByIMDB` (`/find`), помилка повертається як є; текст → `SearchExactTitle`, помилка → `return nil, err` (`search.go`), жодного AI-fallback. Тести `app_tmdb_outcome_test.go`, `search_test.go` пройшли.
20. **«Варіанти»:** до 5 детермінованих кандидатів без деталей/credits/аліасів (`RankManualCandidates`), дедуп за (type,id), B1 у вільній позиції, partial-список при технічній помилці з warning (`app.go` `SearchTMDBVariants`); reverse-fallback = до 2 форм × 3 локалі × 2 типи = 12 додаткових search (відповідає контракту; підтверджено repro: primary cyrillic = 6 запитів на одну форму). Тести `app_candidates_test.go` пройшли.

## 3. Матриця покриття

| Файл/пакет | Ступінь |
| --- | --- |
| internal/tmdb: client.go, search.go, parser.go, models.go, details.go, file_recognition.go, recognition_rank.go, recognition_ai.go, recognition_recovery.go, recognition_votes.go, recognition_metadata.go, dual_title.go, title_similarity.go, localization.go, scan_authorization.go | повністю прочитані (production) |
| internal/tmdb: *_test.go (~30 файлів) | переглянуто назви/ключові фікстури (cancellation_test, search_independence_test частково); internal/tmdb/testdata не відкривався |
| internal/ai: budget.go, gemini.go, groq.go, grok.go, thinking.go, model_selection.go, observability.go, recognition.go, recognition_response.go | повністю |
| internal/ai: *_test.go | переглянуто назви (correlation, semantic_retry, budget, observability) |
| internal/storage: storage.go, localization.go, review_candidate.go | повністю |
| internal/utils: lang.go, observability.go | повністю; logger.go частково (DiagnosticText/safeLogText); system.go, path_display.go не відкривалися |
| internal/scanner/scanner.go | повністю |
| internal/config: media_paths.go (diff), config.go частково (Load/BaseDir) | побіжно |
| Корінь: app.go (RunScan/StopScan/Варіанти/Confirm/UpdateMovie/localize*/finalize), recognition_coordinator.go, app_recognition_log.go, app_localization.go, app_localization_log.go, app_repair.go, app_ai_fix.go, app_confirm.go, app_manual_observability.go, app_scan_cleanup.go, app_scan_observability.go (частково), app_models.go (modelContext) | повністю/частково за переліком |
| Не відкривалися: app_env.go, app_github.go, app_git_log.go, app_groq_models.go, app_folders.go, frontend/**, main.go, internal/web, internal/sheets (лише тести), docs/reports/** (наявні), ROADMAP.md, CHANGELOG.md, checklists | не відкривалися ( поза PASS 2 / правило незалежності ) |

## 4. Фактичні команди та результати перевірок

Усі запуски — з кореня репо, `GOPROXY=off` (лише модульний кеш, без мережі); live-gates `MOVIELIST_LIVE_TMDB`/`MOVIELIST_LIVE_GROQ`/`MOVIELIST_LIVE_GROQ_INFERENCE` не встановлені, тому live-тести self-skip. `TestMain` у репо немає; тести використовують `t.TempDir()`, `httptest`, mock RoundTripper; реальні `.env`/БД/постери/логи не відкривалися; змінні середовища агента не змінювалися; мережева ізоляція не заявляється — офлайн-режим забезпечено фікстурними транспортами та env-gates.

| Команда | Результат |
| --- | --- |
| `git rev-parse --show-toplevel && git rev-parse HEAD && git status --short` | `D:/movielist2/movielist-app`; `6e6d59eff6236e43c8247359f6ac5dc3012a4988`; лише `?? docs/reports/pre-release-audit/` |
| `GOPROXY=off go build ./...` | ok (BUILD_RC=0) |
| `GOPROXY=off go vet ./internal/tmdb/ ./internal/ai/ ./internal/storage/ ./internal/utils/ .` | clean (RC=0) |
| `GOPROXY=off go test -count=1 ./internal/tmdb/ ./internal/ai/ ./internal/storage/ ./internal/utils/ ./internal/scanner/ ./internal/config/` | ok: tmdb 6.892s, ai 0.794s, storage 1.825s, utils 0.082s, scanner 0.069s, config 0.035s |
| `GOPROXY=off go test -count=1 -timeout 240s .` (кореневий пакет, увесь suite) | ok 86.927s (live-gated тести пропущено env-gates) |
| `GOPROXY=off go test -count=1 ./internal/web/ ./internal/sheets/ ./internal/version/` | ok 0.272s / 0.115s / 0.022s |
| `GOPROXY=off go test ./internal/tmdb/ -run 'TestPASS2' -overlay /tmp/pass2_overlay.json -count=1 -v` (repro-фікстура `docs/reports/pre-release-audit/testdata/pass2/zz_pass2_repro_test.go`, production-файли не змінювалися) | 3/3 PASS; F01 відтворено: `err=TMDB HTTP 404: resource not found calls=["/3/search/movie" "/3/movie/42"]`; 500 → `details_attempts=3`; manual primary cyrillic = 6 search-запитів на форму |

Цільові root-тести PASS 2 (recognition/AI/локалізація/кандидати/confirm/repair) — окремо прогнані двома `-run` вибірками, обидві `ok` (44.445s та 1.443s).

## 5. Невиконані перевірки та причини

- Live TMDB, live AI inference, Sheets, Pages, production EXE — заборонено правилами аудиту (0); не запускалися.
- Окремий запуск нових перестанов search-результатів понад наявні `permutations675` — не додавався, бо наявні регресійні тести вже покривають порядок; мутаційне тестування production-коду заборонено.
- Огляд frontend/контрактів Wails та cleanup/експорт — поза цариною PASS 2 (інший прохід).
- Незалежність: історичні звіти в `docs/reports/**`, ROADMAP, CHANGELOG не читалися; якщо в коді є відлуння раніше знайдених проблем — це обмеження незалежності, зафіксовано тут.
- Перевірка мережевої ізоляції як такої не проводилася (немає sandbox-мережі); офлайн-статус тестів спирається на mock-транспорти, `httptest`, env-gates і `GOPROXY=off`.

## 6. Обмеження

- Аудит проводився за кодом @6e6d59e та офлайн-тестами; поведінка проти реального TMDB/AI не перевірялася (за правилами).
- Мовна евристика коротких назв (зокрема single-word «Аватар»-кейс у `trustedUKDetails`) свідомо допускає неоднозначну кирилицю з uk-UA джерела — це задокументоване компромісне рішення, не дефект.
- F01 має неоднозначне читання контракту (див. how_to_refute) — винесено як P2, не як blocker.
