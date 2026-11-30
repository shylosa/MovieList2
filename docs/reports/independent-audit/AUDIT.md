# НЕЗАЛЕЖНИЙ ТЕХНІЧНИЙ АУДИТ MovieList2 — AUDIT.md

## 1. Метадані

- **Git HEAD (audited clone):** `c2f7e9f5759383ca2bcc39ccb9d97258d30d46f3` («Variants update», 2026-11-30 19:01:10 +0200), гілка `main`, репозиторій https://github.com/shylosa/MovieList2
- **Робоче дерево клону:** чисте, крім тимчасового файлу `audit_empty_scan_repro_test.go` (регресійний repro, лише в клоні; див. F1)
- **ОС:** Windows 10 (MINGW64_NT-10.0-19045), збірка під windows/amd64
- **Інструменти:** go1.27.1 windows/amd64, node v24.19.0, npm (vite build)
- **Версія застосунку:** 3.0.2 (`internal/version/VERSION`, `wails.json` productVersion)
- **Ізоляція:** робота велась у тимчасовому клоні `/tmp/audit-movielist2/clone` (push-url відключено: `git remote set-url --push origin DISABLED`). Робочий каталог користувача `/d/movielist2` не змінювався (він не є git-репозиторієм, тому HEAD зафіксовано з GitHub). Реальні `.env`, `credentials.json`, `movies.db` користувача не читались і не змінювались. Жодних запитів до робочих API (TMDB/Gemini/Groq/Sheets/GitHub) не виконувалось; live-тести opt-in і були пропущені. Публікація GitHub Pages не запускалась.
- **Обмеження середовища:** `CGO_ENABLED=0` і відсутній gcc → `go test -race` **не запускався** (потребує cgo). Windows-специфічна поведінка (довгі шляхи, блокування файлів, WebView2) оцінена статично за кодом, не фактичним запуском. Для компіляції пакета `main` фронтенд зібрано справжнім `npm install && npm run build` (vite) у клоні — реальний артефакт `frontend/dist`.

## 2. Загальна оцінка

Зрілий, дбайливо захищений невеликий настільний застосунок. Ядро даних (SQLite upsert із захистом підтвердженої identity, транзакційні batch-записи, WAL, guarded UPDATE для ручного підтвердження) реалізовано свідомо і правильно. Розпізнавання має багаторівневу верифікацію (TMDB-скоринг + пороги + AI-гіпотези завжди верифікуються через TMDB із JW≥0.85). Секрети не течуть у логи/HTML/git-історію. Тести щільні (287 Go-тестів, усі зелені) і не звертаються до мережі за замовчуванням.

Водночас знайдено один реальний дефект із ризиком масової втрати записів каталогу (F1) та низку P2/P3 ризиків. Немає підстав вважати програму небезпечною для щоденного використання, але F1 варто виправити до наступного релізу.

## 3. Підтверджені дефекти (P0/P1)

### F1 — P1 — ПІДТВЕРДЖЕНИЙ ДЕФЕКТ (тестом): порожній результат скану диска очищує весь каталог
- **Файл/рядки:** `app.go:736-756` (RunScan: `getDiskFiles` → без перевірки `len(diskPaths)` → `CleanMissingMovies(scanCtx, diskIDs)`); `internal/storage/storage.go:558-596` (`CleanMissingMovies` видаляє всі записи, яких немає в `actualFiles`); `internal/scanner/scanner.go:63-78` (помилка root → abort, але **успішний порожній** список — ні).
- **Механізм:** якщо всі scan-roots доступні для читання, але повертають 0 відеофайлів (тимчасово порожній/переміщений вміст, хмарна папка у перехідному стані, помилково вибраний порожній корінь), `diskIDs` порожній і транзакційний `CleanMissingMovies` видаляє **100% рядків** `movies`, включно з ручними підтвердженнями, needs_review і локалізацією.
- **Доказ:** тимчасовий регресійний тест у клоні `audit_empty_scan_repro_test.go` (`TestAuditEmptyDiskScanWipesCatalog`) — **PASS**: 2 seed-записи, `CleanMissingMovies(ctx, [])` → видалено 2, каталог порожній. Запуск: `go test -run TestAuditEmptyDiskScanWipesCatalog -count=1 -v .` → `ПІДТВЕРДЖЕНО: порожній diskIDs → видалено 2 записів`.
- **Наявні захисні механізми:** є — але лише часткові: помилка `Stat`/`ReadDir` кореня перериває скан **до** очищення (`scanner.go:65-78`, `app.go:736-741`). Захисту від «прочитано, але порожньо» **немає**. `AGENTS.md` прямо обіцяє: «Порожній список чи недоступне джерело зупиняє скан до очищення каталогу» — **контракт розходиться з кодом** (для порожнього списку це не так).
- **Умови виникнення:** усі корені існують і читаються, але відеофайлів 0 (тимчасовий стан зовнішнього диска/хмари, антивірусна карантина, ручне переміщення файлів тощо).
- **Наслідки:** повне зникнення записів бібліотеки за одне сканування; відновлення можливе повторним сканом із TMDB, але **ручні виправлення, підтвердження та локалізація втрачаються безповоротно**; постери стають сиротами (чистяться `CleanOrphanPosters`).
- **Мінімальне виправлення:** у `RunScan` після `getDiskFiles` — якщо `len(diskPaths) == 0` і в БД є записи, завершити скан із попередженням до `CleanMissingMovies` (як обіцяє AGENTS.md).
- **Рівень упевненості:** високий (код + виконаний тест).

(Інших P0 не виявлено.)

## 4. Архітектурні ризики та дефекти P2

- **F2 — P2 — ОБҐРУНТОВАНИЙ РИЗИК: WaitGroup Add/Wait race під час shutdown.** `app.go:163` `a.wg.Wait()` у `shutdown` виконується паралельно з можливими `a.wg.Add(1)` у `RunScan` (`app.go:642`), warmup (`715`), `SyncToGitHub` (`436`), фоновому confirm (`1131`), `FixSelected` (`1192`), `RepairMetadata` (`app_repair.go:41`) — жоден не під захистом «closing»-прапорця. При `Add` під час `Wait` з лічильником 0 можливий panic `sync: WaitGroup misuse` або goroutine після `db.Close()` (`app.go:168`). Вікно вузьке (IPC під час закриття вікна), наслідок — крах або «sql: database is closed». Виправлення: closing-flag під одним mutex + `wg.Add` до перевірок.
- **F3 — P2 — ПІДТВЕРДЖЕНИЙ ДЕФЕКТ: правильний фільм відкидається через хибний рік у назві файла.** `internal/tmdb/search.go:678-679` — якщо `verifySearchYear` не пройшов (`|found−parsed| > 2` для movie, `internal/tmdb/client.go:523-546`), весь каскад повертає `searchYearRejection`, файл стає `tmdbFailed` → unresolved placeholder (`recognition_coordinator.go:307-311`) і **не потрапляє навіть до AI-черги**. Релізний/хибний рік в імені файла (звичний кейс) → точний збіг у TMDB ігнорується.
- **F4 — P2 — ОБҐРУНТОВАНИЙ РИЗИК: автоматичний вибір «не того» фільму.** Авток Kandidат із score ≥ динамічного порогу зберігається без участі користувача (`search.go:859-884`, `recognition_coordinator.go:312-319` → batch commit); при точному році поріг 150 допускає, зокрема, contains-збіг (70) + рік (150) + тип (30). Запис із `TmdbID>0` далі пропускається повторними сканами (`app.go:1549-1572`). Прапорці `NeedsReview` (`media_type_conflict`, `year_conflict`, `low_verification_score`, `ambiguous_exact`) **не блокують** запис. Ризик знижується, але не зникає.
- **F5 — P2 — ОБҐРУНТОВАНИЙ РИЗИК: перенесення додаткового scan-root знищує його записи.** Ключі додаткових джерел — `source:<sha256(lower(root))>/...` (`internal/config/media_paths.go:33-39,45-55`): при зміні абсолютного шляху джерела всі його старі ключі стають «відсутніми» і видаляються `CleanMissingMovies`, нові створюються з нуля — ручні підтвердження цього джерела втрачаються. (Основний `MediaFolderPath` використовує відносні ключі і перенесення переживає.)
- **F6 — P2 — ПІДТВЕРДЖЕНИЙ РИЗИК: Google Sheets Clear→Update без staging.** `internal/sheets/sheets.go:62-90`: спочатку `Values.Clear` усього аркуша, потім `Values.Update` (RAW, ін'єкції формул немає). Якщо Update впаде після Clear (мережа, quota), таблиця лишається порожньою до наступної успішної синхронізації. Retry 3× із фіксованою паузою 5 с на кожну операцію окремо.
- **F7 — P2 — РИЗИК КОНФІГУРАЦІЇ: дефолт `GITHUB_PAGES_BRANCH=main`.** `internal/config/config.go:152`. За дефолтом згенерована вітрина публікується у ту саму гілку, що й код. Механізм безпечний щодо чужих змін (тимчасовий shallow-клон, push лише `index.html` поверх свіжого клону, non-fast-forward → до 3 спроб, без `--force` — `app_github.go:84-101,152-197`), але дефолт змішує артефакт із кодом і може впиратися в branch protection. README радить `gh-pages`; попередній звіт `docs/reports/GITHUB_PAGES_BRANCH_MIGRATION.md` підтверджує, що реальна інсталяція вже перейшла на `gh-pages` через `.env`.
- **F8 — P2 — УМОВНИЙ ВИТІК У ПУБЛІЧНИЙ HTML:** у mobile-режимі генератора `posterSrc = m.LocalPosterPath` як є, якщо `PosterURL` порожній (`internal/web/generator.go:34-37`, sink `src="{{.LocalPosterPath}}"` :460). Для нових записів це відносний шлях (нешкідливо, але битий лінк на Pages); для **legacy-абсолютних** `local_poster_path` у старих БД у публічний `index.html` потрапляє абсолютний локальний шлях (ім'я користувача/структура диска). `html/template` екранує, але не фільтрує шлях.
- **F9 — P2(lsx): race read-modify-write навколо needs_review.** Upsert для `excluded.tmdb_id>0` пише `needs_review = excluded.needs_review` (`storage.go:95`). `backfillMissingRatings` (`app.go:795-831`) і локалізаційні пачки читають рядок і пишуть його цілком; якщо паралельний `ConfirmMovieReview` (пряме UPDATE без scanMutex, `app_confirm.go:17-38`) щойно зняв прапорець, batch може повернути `needs_review=1`. Вікно вузьке; наслідок — запис знову «підозрілий».

## 5. Необов'язкові покращення (P3)

- **F10 — P3:** Вікно перегону очищення постерів: `CleanOrphanPosters` (`storage.go:598-641`) vs фонове завантаження постера в `ConfirmTMDBCandidate` (`app.go:1143-1163`) — між записом файлу і `SaveMoviesBatch` постер може бути видалений як «сирота».
- **F11 — P3:** `DeleteMovie` не транзакційний: постер видаляється до DELETE з БД, помилку `os.Remove` проігноровано (`app.go:259-279`).
- **F12 — P3:** TMDB 429 не враховує `Retry-After`; будь-який non-200 (крім 404) ретраїться 3× з backoff 1/2/4 с (`client.go:189-232, 882-885`); превентивно — limiter 20 req/s burst 5 (`client.go:116`), загальний таймаут 15 с (`client.go:105`).
- **F13 — P3:** Немає Unicode-нормалізації (NFC/NFD) ніде (`grep unicode/norm` = 0); `normalizeForCompare` (`search.go:1286-1293`) відкидає все, крім `[a-z0-9]` і кирилиці — назви з комбінуючими діакритиками у decomposed-формі можуть не збігатися.
- **F14 — P3 (середовище-залежно):** `build/windows/wails.exe.manifest` без `longPathAware` — шляхи >260 символів можуть падати на Windows без увімкненого LongPathsEnabled.
- **F15 — P3:** `frontend/src/main.js:1334` — `img.src = details.poster_url` без whitelist `safePosterURL` (усі інші 4 використання постерів фільтровані: https + image.tmdb.org, `main.js:569-574`); `App.OpenURL` (`app.go:281-283`) не валідує scheme (фронт подає лише whitelisted TMDB URL).
- **F16 — P3:** Лог `logs/app.jsonl` без ротації/кепа розміру, права 0666 (`internal/utils/logger.go`).
- **F17 — P3:** Фронт: `loadMovies` не серіалізується (подвійний старт `main.js:1435-1449` + перезапит на `movie-updated`) — можливий stale-оверайт списку; помилки `RunScan`/`loadMovies` лише в console (`main.js:275-279, 839`).
- **F18 — P3:** Перейменування файла = новий ключ БД → старий запис видаляється, файл перепізнається з нуля (немає fingerprint/inode; за AGENTS.md це свідомо поза межами).
- **F19 — P3:** `SyncToCloud` виконується синхронно поза `wg` і поза `StopScan` (`app.go:384-421`) — при закритті переривається лише через `a.ctx`.
- **F20 — P3:** AI: немає backoff на 429/503 (лише rate limiters 15 RPM Gemini / 30 RPM shared Groq+Grok і миттєвий перехід на наступну модель; `internal/ai/gemini.go:155-159, 488-553`); genai-клієнт без окремого HTTP-timeout (лише ctx). quotaLocked діє до кінця скану, скидається в `RunScan`.

## 6. Що реалізовано правильно (перевірено кодом)

- **Захист підтвердженої identity від перезапису:** upsert `ON CONFLICT(filename)` з `WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.*` для всіх полів (`storage.go:61-105`); `appendUnresolvedFromMap` пропускає TmdbID>0 (`recognition_coordinator.go:355-364`); guard у `SaveRecognitionRetries` (`storage.go:497-507`); `filterUnprocessed` не обробляє TmdbID>0 повторно (`app.go:1549-1572`); `identityReplacementConflicts`/`sameMovieIdentity` (`app.go:1532-1542`); guarded UPDATE у `ConfirmMovieReview` (`storage.go:431-464`). **Підтверджений результат не втрачається при повторному скані — гіпотеза спростована.**
- **Помилка API ≠ відсутність збігів:** `tmdbFailed` → placeholder; чистий промах → AI-черга; контракт FOUND/UNVERIFIED/TMDB_ERROR/CANCELED у `verifyAIHypothesis` (`recognition_coordinator.go:608-823`).
- **AI-гіпотеза завжди верифікується через TMDB:** confidence ≥ 0.55 + `SearchExactTitle`/`FetchByCleanTitle` + post-verify JW ≥ 0.85 + рік ±1 + тип (`recognition_coordinator.go:608-790`); semantic retry додатково звіряє з іменем файла. **Вигаданий фільм не пройде.** (Але «реальний, але не той» на першому проході можливий — див. F4.)
- **Транзакційність і цілісність БД:** єдиний batch-writer із `BeginTx`/`Rollback` (`storage.go:465-527`), optimistic guard у `SaveRepairedMovie`; WAL + `busy_timeout=5000` + `SetMaxOpenConns(1)` (`storage.go:118-148, 207-219`); ідемпотентні міграції (ALTER із навмисним ігнором «duplicate column»); kill процесу не втрачає закомічені транзакції (WAL).
- **Портативність:** prod base dir = каталог EXE (`config.go:52-79`), `internalPath` не дає DB/HTML/posters вийти за межі baseDir (`internal_paths.go:7-17`); постери з відносними референціями + legacy-resolve (`internal_paths.go:31-84`); ключі файлів slash-нормалізовані, `source:`-хеш case-insensitive (`media_paths.go`); після переміщення каталогу з EXE дані на місці.
- **Секрети:** TMDB `api_key` маскується в логах/помилках (`client.go:51-72, 214, 877`); ключі Gemini/Groq/Grok — лише в headers; `safeGitDiagnostic` чистить git-вивід від токенів/URL з credentials (`app_git_log.go`); git-історія (всі коміти) — **0 реальних секретів**, `.env`/`credentials.json` у `.gitignore` і ніколи не трекались (перевірено `git log --all -p` лічильниками без виводу значень); Sheets пише з `ValueInputOption("RAW")` — формульної ін'єкції немає; публічний HTML — `html/template` з автоекрануванням, постери з CDN TMDB, без абсолютних шляхів (`web/generator.go`).
- **GitHub Pages:** тимчасовий клон у `os.MkdirTemp` із гарантованим видаленням, валідація URL/branch (`app_github.go:24-36`), захист від symlink/submodule для index.html, коміт лише `index.html`, non-FF → 3 retries зі свіжого клону, чужі зміни не затираються, git-процеси з `WaitDelay=2s` і санітаризацією env.
- **Скасування/завершення:** ctx у всіх HTTP/БД/git операціях, rollback транзакцій при cancel, `shutdown` скасовує scan/repair/github і чекає `wg` перед `db.Close()` (`app.go:148-169`); re-entry guards для scan/fix/repair/github/cloud.
- **Frontend безпека:** рендер лише через `textContent`/DOM (`innerHTML` лише статичний шаблон і очищення), немає `eval`/`window.open`, URL лише whitelisted, замки від подвійних кліків для всіх операцій, ≤5 кандидатів і в Go (`app.go:910`), і в JS; контракт wailsjs ↔ Go ↔ JS зведений 1:1.

## 7. Якість тестування

- **Запущено і пройдено:** `go vet ./...` — чисто (exit 0). `go test ./... -count=1` — **всі пакети `ok`** (root 330 s, усього 287 тестів; exit 0). `npm test` (frontend) — 8 наборів пройдено, exit 0. Регресійний repro F1 — PASS (в ізольованому клоні).
- **Не запускалось:** `go test -race` — неможливо в середовищі (CGO_ENABLED=0, немає gcc); live-тести (`MOVIELIST_LIVE_*`) свідомо пропущені (opt-in, без реальних API). Windows-специфічні сценарії — лише статичний аналіз.
- **Чого бракує:** тестів на app-рівневий guard порожнього скану (F1 — тепер є repro у клоні); race-тестів конкурентних операцій (F2/F9/F10) — потрібен запуск із `-race` на машині з cgo; інтеграційних тестів Sheets/Pages проти mock-сервера (зараз тільки unit); UI-логіка `main.js` (1449 рядків) без покриття.

## 8. Покриття аудиту

| Підсистема | Ступінь |
|---|---|
| Розпізнавання (parser/search/attempts/ranking/coordinator) | детально (код + тести) |
| AI-каскад (Gemini/Groq/Grok, quota, retry, валідація) | детально |
| SQLite/життєвий цикл записів | детально (+ repro-тест) |
| Портативність шляхів, dev/prod | детально |
| Конкурентність/lifecycle Wails | детально статично; `-race` не запускався |
| TMDB HTTP-клієнт (retry/rate/secrets) | детально |
| GitHub Pages публікація | детально |
| Google Sheets | детально |
| Web-генератор (публічний HTML) | детально |
| Frontend/Wails контракт, XSS, гонки UI | детально |
| Git-історія на секрети | адресно, лічильники без значень |

Аудит не є «повним» у частині фактичного запуску на Windows (довгі шляхи, WebView2, блокування файлів) — це зазначено як обмеження.

## 9. Порівняння з попередніми аудитами (docs/reports прочитано після власного)

- **Підтверджено незалежно:** захист identity при повторному скані, контракт помилка-vs-no-match, каскад gh-pages у реальній інсталяції (`GITHUB_PAGES_BRANCH_MIGRATION.md`), семантика `NeedsReview`, відсутність кешу розпізнавання.
- **Не підтвердилось / застаріло:** `AGENTS.md` стверджує «порожній список … зупиняє скан до очищення каталогу» — у коді такого guard **немає** (F1); попередні звіти описували лише захист від *помилки* обходу. Це розбіжність документації з кодом, яку раніше могли пропустити.
- **Раніше могли пропустити:** F2 (WaitGroup race при shutdown), F5 (зміна source:-ключа при перенесенні додаткового кореня), F6 (вікно Clear→Update у Sheets), F8 (legacy-абсолютний шлях постера у публічний HTML).

## 10. Вердикт

**ACCEPT WITH ISSUES** — загалом придатна, ретельно захищена реалізація; є один P1-дефект із ризиком масової втрати записів каталогу (F1) та низка P2, що потребують уваги. P0 не виявлено.

## 11. Три головні рекомендації

1. **Додати guard порожнього скану перед `CleanMissingMovies` (F1).** Що: у `RunScan` після `getDiskFiles` — якщо `len(diskPaths)==0` і в БД є записи, зупинити скан із чітким попередженням (як уже обіцяє AGENTS.md). Чому: це єдиний знайдений шлях до масового видалення записів за одну операцію; втрата ручних підтверджень незворотна. Складність: кілька рядків + тест (repro уже написаний у клоні). Ризик регресії: мінімальний (виняток — свідомо порожня бібліотека, там guard не спрацює, бо в БД немає записів). Користь >> вартість.
2. **Закрити WaitGroup lifecycle race (F2).** Що: один closing-flag під mutex у `shutdown` + `wg.Add` до будь-яких перевірок/розблокувань у всіх точках старту операцій (`app.go:436,642,715,1131,1192`, `app_repair.go:41`). Чому: усуває можливий panic `WaitGroup misuse` і роботу зі закритою БД під час закриття вікна. Складність: низька. Ризик регресії: низький (порядок lock'ів треба зберегти — жодних lock'ів у руках під час `Wait`).
3. **Відвести вітрину від кодової гілки за дефолтом і не класти LocalPosterPath у публічний HTML (F7+F8).** Що: змінити дефолт `GITHUB_PAGES_BRANCH` на `gh-pages` (або валідувати/пропонувати його) і в mobile-генерації використовувати PosterURL або SVG-заглушку, ніколи `LocalPosterPath`. Чому: захист від змішування артефакту з кодом у `main`, від конфліктів із branch protection і від умовного витоку абсолютних локальних шляхів у публічну сторінку. Складність: низька. Ризик регресії: мінімальний (наявні інсталяції вже на gh-pages через `.env`).

Окремо варто (не в топ-3): направляти `searchYearRejection` у AI-чергу замість placeholder (F3) — пом'якшить втрату правильних збігів при хибному році у назві файла.
