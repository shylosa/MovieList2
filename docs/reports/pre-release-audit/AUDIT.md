# AUDIT.md — консолідований передрелізний аудит MovieList (Stage 10)

## Executive summary

- **Ревізія аудиту:** `6e6d59eff6236e43c8247359f6ac5dc3012a4988` (main, `git rev-parse HEAD` збігся; початковий `git status --short` — лише `?? docs/reports/pre-release-audit/`). **База порівняння:** `cac0da9b248a52c8fca2140344072218cfbcd444` (реліз 3.0.5). **Версія:** `internal/version/VERSION` = 3.0.5, цільовий реліз 3.1.0.
- **Середовище:** Windows 10 (MINGW64_NT-10.0-19045), go1.27.1 windows/amd64, node v24.19.0, npm 11.17.0, python 3.13.12. CGO недоступний (немає C-компілятора) — `go test -race` не запускався (відсутність інструмента, не падіння тесту).
- **Проходи:** PASS_1 (дані/lifecycle/ФС/upgrade), PASS_2 (recognition/TMDB/AI/локалізація), PASS_3 (frontend/Wails/інтеграції/безпека) — усі три JSON мають `revision = 6e6d59e…`, прогалин немає. Ця консолідація не перезапускала проходи, а перевірила всі P0/P1 і ключові P2 безпосередньо за кодом.
- **Знахідки консолідації:** 13 (F01–F13), з них **P0: 0, P1: 1** (F01 — приватність), P2: 4, P3: 8. жодна не є release blocker за визначенням (немає втрати даних, витоку секретів, хибної identity без review, crash/deadlock).
- **Власні перевірки цього проходу (всі пройшли):** `go build ./...`, `go vet ./...`, `go test ./internal/...` (9 пакетів ok), `go test -count=1 -timeout 240s .` (ok 86.575s), `go test -run TestPagesProcessTreeCancellation -v .` (PASS 0.18s), `npm --prefix frontend test`, `python -m unittest discover tools` (18 OK). Деталі — у VERIFY.md.
- **Історичні ризики:** F1 (порожній scan) та частково порожні джерела — виправлені й перевірені; F5 (перенос зовнішнього root) — деструктивне видалення усунуто, залишковий ризик лише як stale-захищені записи; F10 (poster cleanup race) — **все ще присутній** (= F02); auth storm — усунуто (ScanAuthorization); кандидати поза Details budget і OCR evidence (Stage 6/7.5 REJECT) — виправлені у 6/7.5.1, регресійні тести проходять; порядок Search — незалежність від порядку закріплена permutation-тестом; локалізація — waterfall і захист української назви перевірені. Детальна таблиця нижче.
- **Вердикт: CONDITIONAL GO.** Умови: (1) власник має прийняти рішення щодо F01 (публічні назви файлів у вітрині/репозиторії — свідома функція чи ні; рекомендовано прибрати бейдж у public-варіанті); (2) підтверджені P2 (F02–F05) варто запланувати до 3.1.0 або свідомо відкласти; (3) не виконано `-race`, live TMDB/AI/Sheets/Pages і production EXE — це обмеження доказової бази, а не знайдений дефект.

## Архітектура (фактична, за кодом 6e6d59e)

Go/Wails v2 desktop (package `main` у корені + `internal/{ai,config,scanner,sheets,storage,tmdb,utils,version,web}`). SQLite через `database/sql` (WAL, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`, `SetMaxOpenConns(1)` — storage.go:127-201). Ключ запису — `movies.filename` (відносний шлях від основного root або `source:<sha256(root)>/…` для додаткових джерел, media_paths.go). Розпізнавання — детермінований каскад TMDB (search → verify typed Details → скоринг) з AI (Gemini/Groq/Grok) лише за чистого промаху; identity = (media_type, tmdb_id>0); `NeedsReview` окремо. Локалізація — waterfall uk-UA → ru-RU → en-US із CAS-записом. Публікація вітрини — через системний git у тимчасовий shallow clone. Життєвий цикл: `beginScanOperation` реєструє cancel до старту горутини під `scanMutex` із `wg.Add` під тим самим mutex; shutdown скасовує операції, чекає `App.wg`, потім закриває клієнти/БД (app.go:168-192).

## Знахідки консолідації (F01–F13)

Наскрізні ID; source_ids — первинні знахідки проходів. Повна структура (execution_path, reproduction, how_to_refute) — у FINDINGS.json.

| ID | source | sev | conf | status | Суть |
|----|--------|-----|------|--------|------|
| F01 | PASS3-F01 | **P1** | High | CONFIRMED BY CODE | Публічні вітрина/треканий index.html розкривають реальні назви файлів (трекер-теги) — index.html@6e6d59e (102 бейджи), generator.go:46,478-479, app_github.go:175, defaul branch=main; репозиторій shylosa/MovieList2 публічний |
| F02 | PASS1-F01 | P2 | Medium | CONFIRMED BY CODE | Гонка CleanOrphanPosters (storage.go:684-727, os.Remove:721) vs фоновий постер confirm (app.go:1299-1310) — постер `<id>_<name>.jpg` може бути видалений до коміту шляху; = історичний F10 |
| F03 | PASS2-F01 | P2 | High | REPRODUCED (PASS_2 overlay; код перевірено тут) | 404 typed Details у детермінованому каскаді = fatальний для всього файла (recognition_rank.go:231-233) і блокує AI-відновлення, на відміну від AI-шляху (recognition_ai.go:311-316 candidate_not_found) |
| F04 | PASS3-F03 | P2 | High | CONFIRMED BY CODE | Sheets clear-then-write: partial failure лишає аркуш порожнім; retry sleep 5s не ctx-aware (sheets.go:63,88-90,127-136); = історичний F6 |
| F05 | PASS3-F02 | P2 | High | CONFIRMED BY CODE | OpenURL без allowlist (app.go:290-292); усі поточні call sites — безпечні TMDB URL; = частина історичного F15 |
| F06 | PASS1-F02 | P3 | High | CONFIRMED BY CODE | web.Generate пише HTML неатомарно (os.Create, generator.go:50) |
| F07 | PASS2-F02 | P3 | Medium | CONFIRMED BY CODE | Нередагований помилка NewRequestWithContext може містити api_key у логах (client.go:673-676) |
| F08 | PASS2-F03 + PASS3-F06 | P3 | High | CONFIRMED BY CODE | Небмежені читання тіла: client.go:756, client.go:851 (постер), grok.go:105,124 (groq.go:96 вже з LimitReader) |
| F09 | PASS3-F04 | P3 | High | CONFIRMED BY CODE | logs/app.jsonl без ротації (logger.go:50); = історичний F16, у ROADMAP свідомо відкладено |
| F10 | PASS3-F05 | P3 | High | CONFIRMED BY CODE | trailing whitespace у згенерованому models.ts — `git diff --check` на релізному діапазоні падає |
| F11 | PASS3-F07 | P3 | High | CONFIRMED BY CODE | Подвійний старт фронтенду (main.js:1579-1593) |
| F12 | PASS3-F08 | P3 | Low | SUSPECTED | Немає recover у scan-goroutine; nil-deref `unit` у recognition_coordinator.go:93,385,470,503 — недосяжний у поточному коді |
| F13 | PASS2-F04 | P3 | High | CONFIRMED BY CODE | Мертві хелпери AutomaticPolicyReason/AutomaticMovieReview (recognition_metadata.go:168-197) |

**Рішення щодо severity при консолідації:** P0 не виявлено в жодному проході й не підтверджено тут. F01 лишається P1 (не P0): витік — персональні назви файлів, не секрети/credentials, без втрати даних; дія штатна (Publish), але артефакт публічний — тому умова для GO, а не автоматичний NO-GO. F04 (Sheets) лишається P2 ("обмежений ризик"): віддалений аркуш — похідний артефакт, локальна БД ціла, відновлення — повторний sync. SUSPECTED F12 не є доведеним дефектом.

## Міжпрохідні взаємодії (перевірено за кодом у цій консолідації)

1. **STOP × транзакції × публікація — безпечно.** `beginScanOperation` робить `wg.Add(1)` під `scanMutex` (app_ai_fix.go:21-37); `SyncToGitHub` — `wg.Add(1)` під `githubSyncMutex` із прапорцем `githubSyncClosing` (app.go:432-446); shutdown встановлює closing-прапорці під тими самими mutex і лише потім `cancelScan()` + `wg.Wait()` + закриття tmdb/db (app.go:168-192) — тому `Add` не може змагатися з `Wait` (історичний F2 для цих шляхів закрито). Транзакції скану (`SaveMoviesBatch`, `DeleteMissingMovieKeys`) беруть ctx — при StopScan транзакція відкочується, partial commit неможливий (власне SQLite tx атомарна). Публікація читає снімок БД до клону й перевіряє `ctx.Err()` між спробами (app_github.go:66-100); rescue-логіка non-fast-forward ≤3 спроб із `--no-follow-tags`. Залишок: вузьке вікно `wg.Add(1)` у фоновому confirm (app.go:1299) поза closing-flag під час shutdown; наслідок обмежений (помилка запису в закриту БД логується; theoretical WaitGroup-misuse лише якщо Add точно влучає у Wait при лічильнику 0) — фіксується як залишковий ризик, без нового доказу не переоцінюю.
2. **Portability × storage keys — узгоджено.** `MediaIdentifier`/`ResolveMediaPath` round-trip (media_paths.go:45-70); namespace `source:<sha256(lower(root))>` стабільний для незмінного root; `ScannedMediaPath` допускає лише відомі namespace + `filepath.IsLocal` для деструктивного cleanup (media_paths.go:73-88). У `planScanCleanup` (app_scan_cleanup.go:28-72) записи з невідомих/порожніх джерел → `protected`/`blocked` (очищення пропущено, app.go:832), а зміна case/namespace для того самого фізичного шляху не трактується як зникнення (`scanPathKey`, case-insensitive на Windows). Наслідок: перенос основного root переживається (відносні ключі), перенос **додаткового** root не видаляє старі записи (вони protected), але створює нові ключі поряд — дублікат-стійкість, не втрата (історичний F5 — деструктивна частина усунена).
3. **Localization × CAS — узгоджено.** `SaveLocalizationBatch`/`MarkLocalizationCompleted` (internal/storage/localization.go:26-70): одна транзакція, guarded UPDATE лише по `title_ua`/`plot`/`localization_fingerprint` за умовою filename + tmdb_id>0 + media_type + точний вхідний текст (title_ua/title_en/plot); fingerprint v2 перевідкриває старі snapshot; незмінні completed-snapshot пропускаються. Конфлікт із паралельним confirm/repair не дає перезапису чужих полів.

## Історичні ризики (таблиця стану на 6e6d59e)

| Ризик | Поточний статус | Доказ | Release impact |
|-------|-----------------|-------|----------------|
| F1: порожній scan очищав каталог | **ВИПРАВЛЕНО** | guard app.go:769-777 (`empty_scan_cleanup_blocked` при diskTotal==0 і непорожній БД), регресійний `app_f1_empty_scan_test.go` у root-сuite (пройшов у моєму прогоні) | немає |
| Частково порожні/невизначені джерела (Stage 9.2) | **ВИПРАВЛЕНО** | `planScanCleanup` + `SourceNonempty`/`protected`/`blocked` (app_scan_cleanup.go, app.go:832); DeleteMissingMovieKeys лише для complete_nonempty джерел (storage.go:653-682) | немає |
| F5: перенос зовнішнього root знищував записи | **Деструктивна частина усунена**; залишок — stale protected-записи при зміні шляху додаткового root | невідомий namespace → protected/blocked (app_scan_cleanup.go:44-70); `ScannedMediaPath` IsLocal-захист | низький (дублікати, не втрата) |
| F10: poster cleanup race | ** все ще присутній = F02 (P2)** | storage.go:721 vs app.go:1299-1310 — перевірено тут | обмежений (артефакт постера) |
| Auth storm (401/403 лавина запитів) | **УСУНУТО** | ScanAuthorization admit/reject/fail під одним mutex, перший 401/403 скасовує scan ctx і блокує нові admission (scan_authorization.go:110-159); тести scan_authorization_test пройшли | немає |
| Кандидати поза Details budget / хибні identity без review (Stage 6/7.5 REJECT) | **ВИПРАВЛЕНО у 6/7.5.1** | choose() порівнює unverified overflow із verified лідером за порогами ≥100 і ≥10× (recognition_votes.go:82-135); permutation-тест порядку Details (recognition_stage675_regression_test.go:48) пройшов; PASS_2 перевірив незалежність AI-назви як доказу | немає (офлайн); реальне приймання на медіатеці — відкрите у ROADMAP |
| OCR evidence як доказ | **Обмежено**: OCR-рік лише чистить хвіст basename для search-форм (recognition_recovery.go:16-56), джерело фіксується в логах; identity ним не доводиться | PASS_2: independentAIProof лише за details/alias/translation titles (recognition_ai.go:614-616) | немає |
| Порядок Search → різні рішення | **Закріплено незалежність від порядку** | permutation-тест усіх порядків [42,41,43,44] проходить | немає |
| Локалізація (українська назва, waterfall) | **ВИПРАВЛЕНО/перевірено** | waterfall uk→ru→en із early exit, захист валідної uk-назви (details.go, localization.go:81-117), CAS-запис (storage/localization.go); app_localization_test (10) пройшли | немає; live-acceptance відкрите у ROADMAP |
| TestPagesProcessTreeCancellation (Windows) | **Перевірено адресно, безпечно**: loopback TCP 127.0.0.1 + re-exec тестового бінаря; на Windows — taskkill /T /F лише на PID власного дочірнього тест-процесу (app_pages_process_windows.go:29-41); реальних git/remote/даних немає. Запущено мною: **PASS 0.18s** | `go test -run TestPagesProcessTreeCancellation -v .` | немає |
| F2: WaitGroup Add/Wait race у shutdown | **Переважно закрито** (scan/github/repair — Add під mutex із closing-flags); залишок — app.go:1299 (фон confirm) | app_ai_fix.go:21-37, app.go:432-446, app.go:168-192 | теоретичний, вікно shutdown |
| F8: legacy абсолютний poster path у публічний HTML | **Частково**: нові записи зберігають відносний шлях (posterRefDir = PosterReference, client.go:109); legacy-рядки з порожнім PosterURL усе ще рендеряться як є у mobile-варіанті (generator.go:34-36) | internal_paths.go:33-41, generator.go:34-36 | разом із F01 — частина публічного артефакту |

Історичні звіти прочитано лише після завершення перевірок проходів: `docs/reports/independent-audit/AUDIT.md`, `VERIFY.md`, `TMDB_AI_FALLBACK_AUDIT.md`, `F1_EMPTY_SCAN_FIX.md`, `EARLY_CANDIDATE_PRIORITIZATION.md`, `..._REVIEW.md`, `..._REGRESSION_FIX.md`, `UKRAINIAN_LOCALIZATION_FIX.md`, `RELIABILITY_HARDENING.md`, `ROADMAP.md` — усі наявні. Старі знахідки без нових доказів не перевідкривалися.

## Перевірені коректні гарантії (консолідовано з проходів, ключові перевірено тут)

- Merge-upsert захищає confirmed identity (tmdb_id>0); scan batch guard пропускає confirmed рядки в транзакції; INSERT OR REPLACE не використовується (storage.go:56-105,524-532).
- Cleanup: F1-guard, блокування на disk/catalog error, DeleteMissingMovieKeys лише для verified complete_nonempty джерел, транзакційно з ctx; poster cleanup — лише файли в PostersDir (CleanOrphanPosters) і лише відомі namespace для media-шляхів.
- CAS: SaveRepairedMovie, ConfirmMovieReviewWithChange (guarded UPDATE за filename+tmdb_id+media_type), SaveLocalizationBatch — перевірено кодом тут (localization.go:26-70).
- Migrations ідемпотентні; upgrade з точного DDL 3.0.5 і downgrade на нього — overlay-тести PASS_1; legacy 2.0 → актуальна схема.
- Внутрішні шляхи обмежені BaseDir (internal_paths.go:10-21); DeleteMovie видаляє постер лише всередині PostersDir через IsLocal.
- `.env`-редактор: один EnvPath, sha256 revision CAS, атомарний temp+rename, валідація синтаксису (app_env.go).
- Секрети маскуються в логах (SetLogSecrets — усі 4 ключі, safeLogAttr/safeLogText, redactAPIKeyError на шляху client.Do; git-діагностика з маскуванням і кепом 8KB); у git-історії key-shaped секретів немає (перевірка PASS_3, counts only).
- Pages publish: валідація URL/branch, temp shallow clone, захист від symlink/submodule поверх index.html, env scrub GIT_*, hooks/askpass вимкнені, kill process-tree при cancel (перевірено тестом), push `--no-follow-tags`, retry non-fast-forward ≤3.
- XSS-поверхня фронтенду мінімальна (textContent; safePosterURL https+image.tmdb.org); showcase HTML екранується (overlay-тест PASS_3, XSS-фікстура).
- AI: whitelist select, AI-назва не доказує identity, budgets (10 файлів/пачка, таймаути), prompt-injection захист, немає кешування результатів розпізнавання, дедуп пошуків у каскаді; ручні IMDb/exact-title не запускають AI; «Варіанти» ≤5 детермінованих кандидатів без деталей.
- `last_scan_at` лише за повного успіху; STOP/disk error не оновлюють його.
- Версія синхронізована: VERSION = package.json = 3.0.5 (sync-version.mjs).

## Тестове покриття та фактичні перевірки

Детальні команди й виводи — у VERIFY.md. Коротко (власний прогін консолідації, офлайн, ключі/ live-gates зняті через `env -u`, `GOPROXY=off`):

- `go build ./...` OK; `go vet ./...` OK (RC=0).
- `go test -count=1 ./internal/...` — 9 пакетів ok (ai, config, scanner, sheets, storage, tmdb, utils, version, web).
- `go test -count=1 -timeout 240s .` — ok 86.575s (live-gated тести самі пропускаються без MOVIELIST_LIVE_*).
- `go test -run TestPagesProcessTreeCancellation -v .` — PASS 0.18s.
- `npm --prefix frontend test` — усі групи пройдені; `python -m unittest discover -s tools` — 18 OK.
- Проходи PASS_1/2/3 додатково: overlay-репро F03 (3/3 PASS), overlay upgrade/downgrade/migration (3/3 PASS), overlay XSS showcase PASS, `git log --all` secret-pattern scan (0 унікальних збігів).

### Матриця покриття (консолідовано)

| Зона | Покриття |
|------|----------|
| internal/storage (tx, CAS, cleanup, migrations, review_candidate, localization) | повністю (PASS_1 + перевірено тут) |
| internal/config (paths, internal_paths, media_paths, env) | повністю (PASS_1/PASS_3 + тут) |
| internal/scanner | повністю (PASS_1) |
| internal/tmdb (client, search, recognition*, scan_authorization, details, localization) | повністю (PASS_2 + вибірково тут) |
| internal/ai (contracts, budgets, groq/grok/gemini) | повністю (PASS_2; тут — лише читання тіла) |
| internal/sheets, internal/web, internal/utils, internal/version | повністю (PASS_1/PASS_3 + тут) |
| root package: app*.go, recognition_coordinator.go, main.go, app_github*.go, app_pages_process_* | повністю (усі проходи + тут: lifecycle, cleanup, publish, shutdown) |
| frontend/src/*, wailsjs, index.html (треканий) | повністю (PASS_3 + тут: badge/branch) |
| tools/analyze_logs.py | тести пройдені (18 OK) |
| scripts/, build/, wails.json, go.mod/go.sum | побіжно (diff/конфігурація; залежності не змінювалися) |
| docs/reports/** історичні, ROADMAP.md, CHANGELOG, checklist-и | прочитано лише на етапі консолідації (перелічені файли); до того — не відкривалися (незалежність) |
| .env, credentials.json, movies.db, logs/, posters/, local_index.html, приватні файли | **не відкривалися ніколи** |

## Невиконані критичні перевірки та причини

1. `go test -race` — немає C-компілятора/cgo у середовищі (CGO_ENABLED=0). Наслідок: race-freedom конкурентних шляхів (F02, F12, залишок F2) оцінено лише код-аналізом, не детектором.
2. Live TMDB / AI inference / Sheets / Pages — заборонено mandate (0 викликів); read-only fetch публічної сторінки Pages і пошуковий індекс — єдиний зовнішній доказ для F01.
3. Production EXE, перший запуск, заміна EXE, Wails build — заборонено (не перезаписували робочі артефакти).
4. GitHub API (visibility репозиторію) — блокує автоматизований доступ; публичність підтверджена пошуковим індексом + треканням index.html у main.
5. Downgrade виконано SQL-рівнем (точний DDL 3.0.5), а не старим бінарем (запуск старого EXE заборонений).
6. Мутаційне тестування — не проводилося (заборонено).
7. Реальне приймання на живій медіатеці 100-200 файлів (ROADMAP Stage 6/7.x PARTIAL/REJECT історично) — поза межами офлайн-аудиту, лишається за власником.

## Залишкові ризики

- F01 (P1): публічна вітрина/репозиторій із реальними назвами файлів — рішення власника потрібне до релізу.
- F02–F05 (P2): вікно poster-cleanup, 404-блокада AI-відновлення, Sheets clear-then-write, OpenURL без allowlist — усі з чітким мінімальним фіксом, жоден не блокує реліз за визначенням, рекомендовано до 3.1.0.
- Теоретичне WaitGroup-вікно фонового confirm під час shutdown (app.go:1299) — без нового доказу не кваліфікується вище P3.
- Без `-race` і live-прогону ступінь доказовості конкурентних і мережевих шляхів обмежена код-аналізом + юнітами.

## Release verdict

**CONDITIONAL GO** для 3.1.0 на ревізії 6e6d59e: немає підтверджених release blockers (P0=0), критичні області (дані, identity, транзакції, lifecycle, публікація, секрети) перевірені кодом і офлайн-тестами; умови — рішення власника щодо F01 і планування P2 F02–F05; обмеження доказової бази (без -race/live/EXE) задокументовані. NO-GO не підстав; безумовний GO не дає через F01 + невиконані перевірки.

*Звіт сформовано як консолідацію PASS_1/PASS_2/PASS_3 без зміни первинних звітів; production-код, тести, конфігурація, ROADMAP і версія не змінювалися. Далі — передача власнику для незалежної верифікації Codex.*
