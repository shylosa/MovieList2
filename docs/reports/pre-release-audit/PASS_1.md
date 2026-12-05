# PASS 1 — дані, lifecycle, файлова система, оновлення (передрелізний аудит)

- Ревізія аудиту: `6e6d59eff6236e43c8247359f6ac5dc3012a4988` (HEAD = збігається, гілка `main`)
- Baseline для diff: `cac0da9b248a52c8fca2140344072218cfbcd444` (реліз 3.0.5)
- Версія: `internal/version/VERSION` = `3.0.5`; цільовий реліз 3.1.0
- OS/toolchain: Windows amd64, `go1.27.1 windows/amd64`, Node `v24.19.0` (наявний), CGO_ENABLED=0, gcc відсутній
- Дата проходу: 2026-12-05 (UTC)
- Початковий стан: `git rev-parse --show-toplevel` = `D:/movielist2/movielist-app`, `git status --short` — порожній (clean). сторонніх змін production-коду/тестів не було. Аудит read-only; єдині нові файли — цей каталог `docs/reports/pre-release-audit/`.
- Незалежність: історичні звіти в `docs/reports/**`, `ROADMAP.md`, `CHANGELOG.md`, handoff/checklist-и з результатами не відкривалися. `AGENTS.md` та `docs/architecture/**` не читалися як контракти — використано лише AGENTS.md верхнього рівня. Приватні файли (`.env`, `movies.db`, `credentials.json`, `logs/`, `posters/`) не відкривалися.

## 1. Виконані перевірки (фактичні команди та результати)

Усі запуски — з очищеними змінними оточення (`env -u TMDB_API_KEY -u GEMINI_API_KEY -u GROQ_API_KEY -u GROK_API_KEY -u MOVIELIST_LIVE_TMDB -u MOVIELIST_CLEANUP_MODELS_DB -u MOVIELIST_TEST_PAGES_PROCESS -u MOVIELIST_TEST_PAGES_ADDR`, значення не читалися) та `GOPROXY=off GOFLAGS=-mod=readonly` (мережа для модулів вимкнена; go.mod/go.sum не змінювалися).

| Команда | Результат |
|---|---|
| `go build ./...` | OK (rc=0) |
| `go vet ./...` | OK (rc=0, зауважень немає) |
| `go test -count=1 ./internal/...` | OK: ai, config, scanner, sheets, storage, tmdb, utils, version, web — усі `ok` |
| `go test -count=1 .` (root package) | OK, `ok movielist-app 87.003s` (live-тести загейтовані `MOVIELIST_LIVE_TMDB=1` і були пропущені) |
| `go test -race ./internal/storage/ ./internal/config/ ./internal/scanner/` | **Не виконано**: `-race requires cgo`, CGO_ENABLED=0 і gcc відсутній — це відсутність інструмента, не падіння тесту |
| `go test -overlay=docs/reports/pre-release-audit/testdata/pass1/overlay.json -run TestPass1 -v ./internal/storage/` | OK: `TestPass1UpgradeFrom305PreservesData`, `TestPass1DowngradeTo305ReadWrite`, `TestPass1UpgradeFromLegacy20` — усі PASS (див. §6) |

Тестові gates перевірено до запуску: live TMDB/AI/Sheets/Pages — лише за env-gate (`MOVIELIST_LIVE_TMDB=1`, `MOVIELIST_CLEANUP_MODELS_DB`, `MOVIELIST_TEST_PAGES_PROCESS/ADDR`); без TestMain; root-тести використовують `t.TempDir()` SQLite, mock RoundTripper/httptest, а portable-тест копіює test-EXE у sandbox-каталог і не чіпає реальні `.env`/`movies.db` репозиторію. Live-виклики під час аудиту: 0. Production EXE не запускався.

## 2. Руйнівні операції (повний перелік у межах PASS 1)

| Операція | Де | Досяжність | Захист | Поведінка при помилці/скасуванні |
|---|---|---|---|---|
| `DELETE FROM movies WHERE filename=?` у транзакції — `DeleteMissingMovieKeys` | `internal/storage/storage.go:653-682` (DELETE на :664) | лише зі scan-cleanup: `app.go:816` передає `cleanup.missing` | план `planScanCleanup` (`app_scan_cleanup.go:28-72`): запис видаляється лише якщо його source має стан `complete_nonempty`; порожнє/недоступне/неповне джерело → `protected`+`blocked`; `diskTotal==0` і непорожній каталог → `cleanup_blocked` до будь-яких видалень (`app.go:769-777`); disk error / catalog read error / TMDB authorization → достроковий `return` до cleanup (`app.go:760-767`); транзакція, `ctx.Err()` на кожній ітерації | помилка транзакції → rollback, scan → `storage_error`; STOP → rollback через ctx |
| `DELETE FROM movies` — `DeleteMovieByFilename` | `internal/storage/storage.go:729-733`, UI-дія `App.DeleteMovie` (`app.go:268-285`) | явна дія користувача (кнопка видалення) | читання запису, видалення лише свого постера через `ResolvePosterPath` (шлях поза BaseDir/PostersDir не резолвиться — `internal/config/internal_paths.go:41-84`) | помилка DELETE повертається у UI; запис залишається |
| `CleanMissingMovies` (старий шлях) | `internal/storage/storage.go:626-650` | **недосяжний у production** — викликається лише з тестів; RunScan перейшов на `planScanCleanup`+`DeleteMissingMovieKeys` | — | — |
| `os.Remove` постерів-«сиріт» — `CleanOrphanPosters` | `internal/storage/storage.go:684-727` (Remove на :721) | лише після повністю успішного скану (`app.go:836`, `scanCtx.Err()==nil`) | видаляються лише файли в `PostersDir`, відсутні серед `local_poster_path` усіх записів і legacy `<stem>.jpg`; ReadDir-помилка → тихий skip (0,0,nil); `ctx.Err()` на кожній ітерації | remove-помилка ігнорується (файл лишається); ctx-cancel → повернення з помилкою, частковий результат можливий (окремі файли вже видалені) — прийнятно для артефактів |
| `os.Remove` постера при `DeleteMovie` | `app.go:272` | явна дія користувача | `ResolvePosterPath` не резолвить шляхи поза інсталяцією | помилка remove ігнорується (`_ =`), запис у БД видаляється все одно |
| Атомарний перезапис `.env` — `SaveEnvConfig` | `app_env.go:40-87` (CreateTemp :60, Rename :83) | явна дія у редакторі налаштувань | mutex `configFileMutex`, CAS за sha256 revision (зовнішня зміна → відмова), валідація UTF-8/розмір/синтаксис godotenv, temp у тій самій теці + `f.Sync()` + `os.Rename`, temp прибирається defer | rename-помилка → temp видаляється, старий `.env` цілий |
| Перезапис HTML-вітрини — `web.Generate` | `internal/web/generator.go:28-66` (`os.Create(cfg.HTMLPath)` :50) | кожен успішний scan (`finalizeScanWithStateContext`, `app.go:1764+`) та `OpenShowcase` | шлях обмежений `internalPath` (всередині BaseDir); **запис неатомарний** — див. знахідку PASS1-F02 | create/execute-помилка → повертається, файл може бути обрізаний (див. F02) |
| `os.RemoveAll` тимчасового клону Pages | `app_github.go:117` | лише `os.MkdirTemp`-каталог (`app_github.go:108`) | git-оточення очищене від `GIT_DIR`/`GIT_CONFIG*`/askpass (`app_github.go:44-63`), `GIT_TERMINAL_PROMPT=0`, валідація URL/branch, захист від запису поверх symlink/submodule (`:168-175`) | cleanup-помилка лише логиться/додається до err |
| Запис постера: temp + rename | `internal/tmdb/client.go:796-872` (CreateTemp :838, Rename :861) | scan/confirm/repair | ім'я файла санітизується `reInvalidFilenameChars=[^\w\-]` + `filepath.Base` (без traversal), temp `.poster-*.tmp` у `PostersDir`, перевірка `written==0`, rename з fallback на вже наявний файл | temp видаляється defer; rename-конфлікт резолвиться через `os.Stat` |

**Чи можна втратити каталогізований твір або фізичний файл без явної дії?** Ні за кодом: видалення БД-рядків досяжне лише зі scan-cleanup із багаторівневим захистом (F1 порожній скан, стани джерел, disk/storage/auth abort) або явним `DeleteMovie`. Фізичні медіафайли жодною операцією не видаляються. Постери можуть бути втрачені лише як «сироти» після успішного скану (див. F01 щодо вузького вікна гонки).

## 3. Lifecycle та konkurentність

- Старт: `main.go` → `config.BaseDir()` (каталог EXE; dev-tag — CWD) → `config.Load` (лише `.env` біля EXE) → `wails.Run` → `startup` (`app.go:127-164`): `storage.New` + `InitSchema` (помилка → `os.Exit(1)` до відкриття UI), restore налаштувань із `app_state`, `auditDuplicateMovieIdentities` (прапорить дублікати tmdb_id у needs_review, пропускаючи manual_* джерела).
- Shutdown (`app.go:167-186`): repair/github cancel → `scanClosing` → `cancelScan()` → `a.wg.Wait()` → закриття tmdb/db. Cancel реєструється до старту scan-горутини (`beginScanOperation`, `app_ai_fix.go:21-40`: `scanCancel` ставиться під `scanMutex` до `wg.Add(1)` і `go func()`).
- Операції серіалізуються через `isScanning`+`scanMutex`: RunScan, FixSelected, FixIndividual, RepairMetadata, SetScanFolders/SetExcludedFolders/setMediaFolder. **Не серіалізуються зі сканом:** `ConfirmTMDBCandidate`, `UpdateMovie`, `ConfirmMovieReview`, `DeleteMovie`, `GetMovies` — їхні записи йдуть через merge-upsert із захистом confirmed identity, тому каталог не пошкоджується; але фонова горутина `ConfirmTMDBCandidate` (постер+переклад, `app.go:1299-1340`) не захищена від scan-cleanup — див. PASS1-F01.
- Lock order: repair→scan (лише в `RepairMetadata`); shutdown бере mutex-и послідовно без вкладень — інверсії немає. `runTMDBScan` (`recognition_coordinator.go:139-275`): семафор 10, `wg`, канал закрывається окремою горутиною після `wg.Wait()`, recover у кожному воркері, `ScanAPIDone` для дострокового stop. витоків/дедлоків за статичним аналізом не знайдено; `-race` не запускався (немає cgo/gcc).
- `last_scan_at` пишеться лише за `success && !finalization.failed()` (`app.go:1764-1799`); STOP/disk error/storage error не оновлюють — відповідає контракту.

## 4. Storage

- Merge-upsert замість `INSERT OR REPLACE` (`storage.go:57-103`): підтверджена identity (`tmdb_id>0`) не затирається порожнім/частковим записом; зміна identity дозволяє перезапис полів; `review_candidate` очищується при появі identity. Уcompanied batch — одна транзакція (`saveMoviesBatch`, `storage.go:489-575`), guard для unconfirmed (`SaveUnconfirmedRecognition` перевіряє `tmdb_id>0` у БД перед записом), `ctx.Err()` у циклі.
- CAS: `SaveRepairedMovie` (`storage.go:407-440`) — читання в транзакції, повна перевірка `*current != before`, цільовий UPDATE лише метаданих (identity/review не чіпає); `ConfirmMovieReviewWithChange` (`storage.go:443-487`) — guarded UPDATE за `filename+tmdb_id+media_type`; `SaveLocalizationBatch` (`internal/storage/localization.go:26-59`) — UPDATE лише `title_ua/plot/fingerprint` із перевіркою identity і точного вхідного тексту (stale snapshot → `matched != 1`, без перезапису).
- SQL injection: усі запити параметризовані; `GetMoviesByFilenames` будує лише placeholders `?` порціями по 500. Ін'єкцій не знайдено.
- PRAGMA: WAL, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`, `SetMaxOpenConns(1)` (`storage.go:127-141, 185-201`). WAL-режим перевіряється з warn-fallback.
- `ai_resolutions` лишається в схемі, production не читає/не пише (коментар `storage.go:47-49`); підтверджено fixture-тестом (рядок 3.0.5 зберігається, не модифікується).
- Batch atomicity перевірено fixture-тестом: частковий запис із `tmdb_id=0` не шкодить confirmed identity; новий identity на unresolved чистить B1-hint; stale confirm/repair відхиляються; `DeleteMissingMovieKeys` видаляє лише передані ключі.

## 5. Файлова система та переносність

- `internalPath` (`internal/config/internal_paths.go:10-21`): `DB_PATH`/`HTML_PATH`/`POSTERS_DIR` — лише всередині BaseDir (абсолютний шлях поза BaseDir конвертується в относний, якщо це можливо; інакше — помилка). BaseDir = каталог EXE (prod), CWD лише для dev-tag (`config.go:67-83`).
- Постери зберігаються як portable relative reference (`PosterReference`), резолвляться `ResolvePosterPath` з legacy-fallback для старих інсталяцій; unrelated absolute path не резолвиться (перевірено наявним тестом `app_portable_paths_test.go`).
- Ключі файлів: legacy anchor = відносний шлях від `MediaFolderPath`, додаткові джерела — namespace `source:<sha256(lower(clean root))>/...` (`media_paths.go:47-64`); round-trip `MediaIdentifier`/`ResolveMediaPath`; **руйнівний cleanup резолвить лише через `ScannedMediaPath`** (`media_paths.go:72-87`), який відхиляє невідомий namespace і не-`IsLocal` шляхи — path traversal у бік видалення закритий. Case-insensitive порівняння у `scanPathKey` на Windows (`app_scan_cleanup.go:77-83`).
- Вкладені/дубльовані roots: `SetScanFolders` відхиляє вкладені папки і дублі (case-insensitive), перевіряє доступність нових (`app_folders.go:33-110`).
- `.env`-редактор — лише `Config.EnvPath`, CAS за revision, атомарний запис (§2). Логи: `logs/app.jsonl` біля EXE, секрети маскуються (`utils.SetLogSecrets` + `safeLogText`, `internal/utils/logger.go:81-98, 155-174`); `error` атрибути не пишуться сирими (`:118-127`).

## 6. Upgrade 3.0.5 → HEAD (і downgrade), доказова перевірка

Метод: точний DDL релізу 3.0.5 взято з `git show cac0da9...:internal/storage/storage.go` (збережено як фікстуру `testdata/pass1/storage_3.0.5_reference.go.txt`; DDL 2.0 — `storage_2.0_reference.go.txt`). Тимчасова БД створена цим DDL + повним списком ALTER 3.0.5 і заповнена типовими записами 3.0.5 (movie з manual_id і needs_review/review_reason, tv-серіал із legacy absolute poster path, unresolved із B1 `review_candidate`, `localization_fingerprint`, `ai_resolutions`, `app_state` із `last_scan_at`/`scan_folders`/`selected_gemini_models`), далі відкрита **поточним кодом HEAD** через Go overlay (production-файли не змінювалися; `testdata/pass1/zz_pass1_audit_test.go` + `overlay.json`).

Результати (всі PASS):
- `TestPass1UpgradeFrom305PreservesData`: подвійний `InitSchema` ідемпотентний; усі поля всіх записів збережені (включно з `review_candidate` JSON і `localization_fingerprint`); усі колонки на місці; наступні записи HEAD (merge-upsert, identity-assign, guarded confirm, CAS-repair, targeted delete) працюють і не руйнують 3.0.5-дані.
- `TestPass1DowngradeTo305ReadWrite`: на БД після HEAD-міграції та HEAD-записів виконано **точні SQL 3.0.5** (SELECT `GetAllMovies` і merge-upsert релізу): читання/запис працюють, confirmed identity не шкодиться, `review_candidate` коректно NULL. Тобто downgrade на 3.0.5 безпечний на рівні схеми (DDL 3.0.5 і HEAD ідентичні — `git diff` по `InitSchema` порожній).
- `TestPass1UpgradeFromLegacy20`: БД зі схемою 2.0 (10 колонок) мігрує lazy-ALTER-ами, дані зберігаються, дефолти коректні.

Межа доказу: старий бінарник не запускався (заборонено); доказ — виконання точних SQL/DDL релізного коміту проти файлів, створених/мігруваних HEAD. Нативний перший запуск і заміна EXE у реальній інсталяції — за власником.

- Версії: `internal/version/VERSION` = 3.0.5, `frontend/package.json` = 3.0.5, `scripts/sync-version.mjs` синхронізує копії з VERSION; `wails.json` без поля версії; згенерований `local_index.html` містить 3.0.5 (артефакт генерації). На ціль 3.1.0 версію ще не піднято — очікувано на етапі підготовки релізу. Секретів/приватних даних у пакеті не шукалося поза кодом; у коді ключі читаються лише з env.

## 7. Diff baseline cac0da9 → 6e6d59e (зона PASS 1)

- `internal/storage/storage.go`: `SaveRepairedMovie` — з guard-versal upsert на прямий транзакційний UPDATE метаданих; `CleanMissingMovies` розділено на `DeleteMissingMovieKeys(keys)` (використовується scan); перейменування `SaveRecognitionRetries`→`SaveUnconfirmedRecognition`. Схема/InitSchema — без змін.
- `internal/storage/localization.go`: fingerprint v2 (reopen старих снапшотів) + новий `SaveLocalizationBatch` (CAS на identity+вхідний текст).
- `internal/scanner/scanner.go`: per-source `SourceResult` зі станами (not_started/complete_nonempty/complete_empty/unavailable/incomplete/cancelled), evidence папок, aux-відео; помилка обходу → `SourceIncomplete` і abort усього скану.
- `internal/config/media_paths.go`: +`ScannedMediaPath` (безпечний резолв для cleanup).
- `app.go` + новий `app_scan_cleanup.go`: cleanup переплановано — `planScanCleanup` з per-source захистом і F1; `DeleteMissingMovieKeys(cleanup.missing)`; poster cleanup лише після успіху; `last_scan_at` лише за успіх.
- `internal/utils/logger.go`: +`DiagnosticText`; маскування секретів на місці.

## 8. Знахідки

### PASS1-F01 — P2 — гонка між scan poster-cleanup і фоновим постером ручного confirm: завантажений постер може бути видалений до запису шляху в БД
- Статус доказу: CONFIRMED BY CODE (статична досяжність; ре reproducción не проводився — потребує одночасного scan+confirm). Confidence: Medium.
- Файли: `internal/storage/storage.go:684-727` (`CleanOrphanPosters`, `os.Remove` :721), `app.go:836` (`cleanOrphanPostersAfterSuccess` після успішного скану), `app.go:1299-1320` (фонова горутина `ConfirmTMDBCandidate`: `DownloadPoster` :1306 → `SaveMoviesBatch` з `LocalPosterPath` :1310), `internal/tmdb/client.go:838-865` (temp→rename).
- Передумови: користувач запускає скан і під час нього підтверджує варіант у «Варіантах» (backend не блокує `ConfirmTMDBCandidate` під час scan — `isScanning` перевіряють лише RunScan/Fix*/Repair/SetFolders).
- Шлях: scan доходить до `cleanOrphanPostersAfterSuccess` → `CleanOrphanPosters` читає БД (`local_poster_path` ще порожній/старий) → `os.ReadDir(PostersDir)` бачить щойно записаний `os.Rename`-файл постера → файла немає в `allValid` (захист `stem+".jpg"` :699 не покриває ім'я `<id>_<sanitized>.jpg`) → `os.Remove` → далі фонова горутина зберігає `local_poster_path` на вже видалений файл.
- Наслідок: dangling poster reference, «битий» постер у UI до наступного repair/confirm; втрата лише артефакта (перезавантажується), не каталогу/identity. Медіафайл і БД-запис цілі.
- Мінімальне відтворення: під час успішного скану одночасно `ConfirmTMDBCandidate` з poster URL; таймінг — між rename і commit; або unit-рівень: `CleanOrphanPosters` з файлом на диску, якого ще немає в БД.
- Мінімальний напрям виправлення: або серіалізувати фонову фазу confirm з scan (той самий `isScanning`), або зробити `CleanOrphanPosters` ідемпотентним захистом: пропускати файли молодші за N хвилин / персистентний маркер, або записувати `local_poster_path` до скачування (з protected-ім'ям). Або cleanup брати снапшот після всіх фонових записів.
- Regression test: паралельний `DownloadPoster`+save і `CleanOrphanPosters` з моком часу; або інтеграційний: confirm під час scan, перевірити що файл постера існує після завершення scan.
- Спосіб спростування: показати, що UI/bridge блокує `ConfirmTMDBCandidate` під час scan на рівні, недоступному з backend, або що cleanup ніколи не йде паралельно з цією горутиною (немає такого захисту в коді).

### PASS1-F02 — P3 — `web.Generate` перезаписує HTML-вітрину неатомарно; паралельні генерації можуть пошкодити файл
- Статус: CONFIRMED BY CODE. Confidence: High (механіка), Low (наслідки — файл регенерується).
- Файли: `internal/web/generator.go:50` (`os.Create(cfg.HTMLPath)` — truncate без temp+rename), виклики `app.go:1773` (finalize scan) і `App.OpenShowcase` (`app.go:~330`) — без спільного mutex.
- Передумови/шлях: `OpenShowcase` під час завершення скану (або креш mid-write) → два `os.Create` на одному шляху / обрізаний запис → пошкоджений `local_index.html` до наступної генерації.
- Наслідок: тимчасово пошкоджена локальна вітрина (не каталог, не БД); Pages-публікація пише у тимчасовий клон і цим не страждає.
- Виправлення: запис у temp + `os.Rename` (як у `SaveEnvConfig`).
- Regression test: паралельні `Generate` у temp-директорію + crash-injection; перевірка валідності HTML.
- Спосіб спростування: показати серіалізацію всіх викликів `Generate` (mutex), якої немає в коді.

Позитивні перевірені гарантії (з доказами): F1-захист порожнього скану (`app.go:769-777`, тест `app_f1_empty_scan_test.go` у складі root suite — пройшов); блокування cleanup при disk/storage/auth помилках; merge-upsert із захистом confirmed identity (fixture-тест); CAS repair/confirm/localization; транзакційність batch; параметризовані SQL; WAL/NORMAL/busy_timeout/foreign_keys/MaxOpenConns(1); portable paths і traversal-захист для cleanup; атомарний `.env` із CAS; маскування секретів у логах; ідемпотентні міграції 3.0.5→HEAD і зворотна сумісність за точними SQL 3.0.5; версії консистентні (3.0.5).

## 9. Матриця покриття

| Файл/пакет | Ступінь |
|---|---|
| `internal/storage/storage.go`, `localization.go`, `review_candidate.go` | повністю (читання + fixture-тести) |
| `internal/config/*` | повністю |
| `internal/scanner/scanner.go` | повністю |
| `internal/tmdb/client.go` (posteri, rate limit, auth — частково), `scan_authorization.go` | побіжно (зона PASS 1) |
| `internal/utils/logger.go`, `observability.go` (частково) | повністю/побіжно |
| `internal/web/generator.go` | повністю (генерація) |
| `app.go`, `app_ai_fix.go`, `app_scan_cleanup.go`, `app_env.go`, `app_folders.go`, `app_repair.go`, `app_confirm.go`, `app_manual_observability.go`, `app_recognition_log.go`, `app_scan_observability.go`, `app_localization.go`, `app_models.go`, `app_github.go`, `app_git_log.go`, `recognition_coordinator.go`, `main.go` | повністю (читання) у зоні lifecycle/даних |
| `internal/ai/*`, `internal/tmdb/*` (recognition/search), `internal/sheets/*`, `frontend/**`, `build/`, `pack.ps1` тощо | не відкривалися (поза PASS 1) / побіжно |
| `docs/architecture/**`, `docs/reports/**` історичні, `ROADMAP.md`, `CHANGELOG.md` | не відкривалися (незалежність проходу) |

## 10. Невиконані перевірки та причини

- `-race` — немає cgo/gcc у середовищі (CGO_ENABLED=0); не встановлювалося без дозволу.
- Live TMDB/AI/Sheets/Pages — 0 за mandate; лише загейтовані тести існують і були пропущені.
- Production EXE, нативний перший запуск, заміна EXE у реальній інсталяції — заборонено/за власником.
- Повний suite у PASS 3; тут — увесь root пакет та `./internal/...` офлайн.
- Downgrade перевірено виконанням точних SQL/DDL 3.0.5, а не запуском старого бінарника (заборонено); межа доказу зафіксована.
- Ручні сценарії (DESIGN_CHECKLIST тощо) не виконувалися.

Фінальний стан робочого дерева: `git status --short` — лише `?? docs/reports/pre-release-audit/` (нові звіти/фікстури цього проходу); production-файли, тести, конфігурація не змінювалися; git-операції запису не виконувалися.
