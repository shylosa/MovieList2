# PASS 3 — незалежний передрелізний аудит: frontend, інтеграції, безпека, тести

- **Ревізія аудиту (HEAD):** `6e6d59eff6236e43c8247359f6ac5dc3012a4988` ("Reliability Hardening"), гілка `main`
- **Baseline для diff:** `cac0da9b248a52c8fca2140344072218cfbcd444` (релізна ревізія 3.0.5)
- **Версія:** `internal/version/VERSION` = `3.0.5` (цільовий реліз 3.1.0)
- **ОС / toolchain:** Windows 10 (MINGW64_NT-10.0-19045), `go1.27.1 windows/amd64`, Node `v24.19.0`, npm `11.17.0`, Python `3.13.12`; C-компілятор відсутній (немає `gcc` у PATH → `-race` недоступний, див. розділ перевірок)
- **Дата проходу:** 2026-12-05T11:32:38Z
- **Автор:** незалежний аудитор (PASS 3, окрема сесія)

## 1. Початковий стан репозиторію (зафіксовано до початку робіт)

```
$ git rev-parse --show-toplevel   → D:/movielist2/movielist-app
$ git rev-parse HEAD              → 6e6d59eff6236e43c8247359f6ac5dc3012a4988
$ git status --short              → ?? docs/reports/pre-release-audit/
```

HEAD збігається з заявленою ревізією аудиту. Єдиний незатреканий каталог — `docs/reports/pre-release-audit/` (звіти попередніх проходів; не відкривалися). Сторонніх змін production-коду/тестів немає. Аудит проведено як контрольну ревізію. Дозволені лише нові файли цього проходу: `PASS_3.md`, `PASS_3.json`, `testdata/pass3/`.

## 2. Незалежність та обмеження

- `docs/reports/**`, `ROADMAP.md`, `CHANGELOG.md`, handoff/checklist не відкривалися до завершення проходу. `AGENTS.md` та `docs/architecture/**` використано лише як опис заявлених контрактів.
- Обмеження незалежності: під час `git grep` за шаблонами секретів по всіх трекованих файлах збіги вивелися з testdata-фикстур історичних звітів (`docs/reports/testdata/minimal-metadata-retrieval/test_probe.py` — синтетичний фейковий `SECRET = "0123456789abcdef"*2`); вміст історичних звітів не читався і не використовувався.
- Diff-фокус — точний baseline 3.0.5 → HEAD по production-файлах без історичних звітів.
- Приватні файли робочого дерева (`.env`, `credentials.json`, `movies.db`, `logs/`, `posters/`, `local_index.html`) не відкривалися; вони не трековані git і не потрапили в історію (перевірено `git log --all -- .env credentials.json movies.db` → порожньо).

## 3. Знахідки

Усі шляхи — відносно кореня репо, `@6e6d59e` скорочено як `@SHA`.

### PASS3-F01 — Публічна вітрина та треканий `index.html` розкривають реальні назви файлів медіатеки (приватність) — P1

- **Файли:** `index.html` (треканий, корінь репо) @SHA; `internal/web/generator.go:478-479` @SHA; `internal/utils/path_display.go:11-24` @SHA; `app_github.go:111` (`web.Generate(&cfg, movies, true)`) @SHA.
- **Цитата:**
  ```html
  <!-- internal/web/generator.go:478-479 -->
  <div class="file-path-badge" title="{{.FileLabel}}">
      📁 {{.FileLabel}}
  </div>
  ```
  `DisplayFileLabel` для плоского файлу повертає повне ім'я файлу (`filepath.Base`), тобто для релізів — ім'я з тегом реліз-групи/трекера.
- **Передумови:** користувач натиснув «Опублікувати» (SyncToGitHub) — заявлена функція; GITHUB_URL у `.env.example` = `https://github.com/shylosa/MovieList2`, сторінка = `https://shylosa.github.io/MovieList2`.
- **Факти:** `git show HEAD:index.html` містить 102 картки з реальними назвами (`9 songs.2004.BDRip-AVC_[rutracker.org]_Deerhoof.mkv`, `Best Seller (1987) [2xUkr,Eng] BDRip-AVC [Hurtom].mkv`, `John.Wick.Chapter.4.2023.AMZN.AVC.NNMClub.mkv` тощо). Історія містить регулярні коміти `Update mobile showcase` (5fad578, b46e750, 5873ab6, 8da4860) саме для `index.html` у main. Зовнішньою перевіркою (read-only fetch) сторінка `https://shylosa.github.io/MovieList2/` віддає живий каталог (101 запис, «Оновлено: 29.11.2026») з бейджами `📁` і реальними іменами файлів; пошукова індексація репо (Brave/opengraph для `github.com/shylosa/MovieList2`) вказує на публічний репозиторій. Тобто реальні назви файлів (із зазначенням джерел завантажень) опубліковані на público Pages і присутні в git-історії main.
- **Наслідки:** розкриття особистої медіатеки користувача (що і звідки завантажено). Абсолютних шляхів у вітрині немає (перевірено — лише FileLabel), це обмежує шкоду.
- **Статус доказу:** CONFIRMED BY CODE (дані в треканому файлі) + зовнішнє підтвердження публічності сторінки; видимість самого GitHub-репо через API напряму не перевірена (GitHub блокує автоматизований доступ), але індексація пошуковими системами + живий Pages — достатній доказ публічності вітрини. **Confidence:** High (щодо даних і Pages), Medium (щодо видимості репо).
- **Мінімальне відтворення:** `git show HEAD:index.html | grep -o '📁 [^<]*' | head` — реальні імена файлів; `curl https://shylosa.github.io/MovieList2/` — та ж вітрина публічно.
- **Мінімальний напрям виправлення:** у мобільній (публічній) варіації `web.Generate(..., isMobile=true)` не виводити бейдж `📁 FileLabel` (або виводити лише узагальнену мітку); прибрати `index.html` з трекінгу main (залишити лише у гілці gh-pages, куди його пушить SyncToGitHub). Історію не чіпати без окремого рішення.
- **Regression test:** unit-тест `internal/web`, що для `isMobile=true` згенерований HTML не містить `file-path-badge`/значень `FileLabel`; e2e — перевірка, що пуш у Pages не містить імен файлів.
- **Спростування:** якщо репо `shylosa/MovieList2` приватний і Pages вимкнено для сторонніх — тоді це лише локальна історія; надайте доказ приватності, і знахідку буде знижено до P3.

### PASS3-F02 — Wails-брідж `OpenURL` не має allowlist схеми/хоста — P2

- **Файл:** `app.go:290-292` @SHA
  ```go
  func (a *App) OpenURL(url string) {
      wailsRuntime.BrowserOpenURL(a.ctx, url)
  }
  ```
- **Передумови/досяжність:** біндинг доступний будь-якому JS у webview. Поточні call sites у `frontend/src/main.js:663,1134,1351` передають лише URL, сконструйовані `candidateTMDBURL` (`frontend/src/editor-state.js:17-20` — лише `https://www.themoviedb.org/{movie|tv}/{id>0}`), тому сьогодні недосяжний із довільним рядком. Потрібен był би XSS у webview, якого не знайдено (див. гарантію G1).
- **Наслідки:** гіпотетично `file://`/`javascript:`-подібні рядки відкривалися б системним браузером, якщо код фронтенду колись передасть непровалідоване значення (наприклад, URL із зовнішніх даних).
- **Статус:** CONFIRMED BY CODE (відсутність валідації), наслідок SUSPECTED через обмежену досяжність. **Confidence:** High.
- **Виправлення:** allowlist у бріджі — дозволяти лише `https://www.themoviedb.org/` (або щонайменше схему `https`).
- **Regression test:** unit-тест на валідатор URL (приймає TMDB-URL, відхиляє `file:///`, `javascript:`, `http://` тощо).
- **Спростування:** показати, що webview не може виконати довільний JS (наприклад, відсутні remote-ресурси + CSP), тоді знахідка лишається лише defense-in-depth P3.

### PASS3-F03 — Sheets: destructive Clear перед записом; partial failure лишає таблицю порожньою; retry-очікування не враховує ctx — P2

- **Файл:** `internal/sheets/sheets.go:57-110, 127-136` @SHA
  ```go
  // 63: Clear(...)  →  88-90: Values.Update(...).ValueInputOption("RAW")  →  132: time.Sleep(5 * time.Second)
  ```
- **Передумови:** користувач запустив «Синхронізувати» з валідним `GOOGLE_SHEET_URL`; `SyncToCloud` (`app.go:393-430`) читає снапшот `GetAllMovies` один раз наперед (консистентно), потім Clear, потім Update.
- **Фактична поведінка:** якщо Clear пройшов, а Update впав 3 рази (`retry`, `sheets.go:127-136`), віддалений аркуш лишається очищеним/частковим до наступної успішної синхронізації. Локальна БД неушкоджена (снапшот зчитано до Clear), тому дані відновлювані повторною синхронізацією. Крім того, `time.Sleep(5s)` у retry не слухає `ctx` — скасування синхронізації може чекати до ~10 с саме у цих паузах (самі HTTP-виклики `.Context(ctx)` перериваються).
- **Наслідки:** тимчасова втрата видимості каталогу в Google Sheets при збої мережі/квоти посередині запису. Формульна ін'єкція неможлива: `ValueInputOption("RAW")` (`sheets.go:89`) — значення зберігаються як текст, не парсяться як формули (CONFIRMED BY CODE).
- **Статус:** CONFIRMED BY CODE. **Confidence:** High. **Release blocker:** ні (локальні дані цілі, відновлення — повторний sync).
- **Мінімальний напрям виправлення:** зробити паузи retry context-aware (`select { case <-ctx.Done(): ... case <-time.After(5s): }`); розглянути запис спочатку у тимчасовий діапазон/новий аркуш із подальшою заміною, або `batchUpdate` одним запитом замість Clear+Update — мінімально достатньо зафіксувати ризик і порядок відновлення в документації.
- **Regression test:** mock-transport Sheets API, що падає на Update після успішного Clear — перевірити, що або повертається помилка зі статусом «аркуш очищено», або наступний sync відновлює; тест, що retry не спить після ctx.Done().
- **Спростування:** якщо API Sheets гарантує atomicity Clear+Update (не гарантує — це два окремі запити), або якщо продукт свідомо приймає таке вікно з documented recovery.

### PASS3-F04 — Лог `logs/app.jsonl` росте без обмеження (немає ротації/кепу розміру) — P3

- **Файл:** `internal/utils/logger.go:50,63` @SHA — `os.OpenFile(..., O_CREATE|O_WRONLY|O_APPEND, 0666)` + `go periodicSync(logFile, 3*time.Second, ...)`; жодної ротації чи перевірки розміру ніде в `internal/utils`.
- **Наслідки:** за місяці сканів (події на файл: search/candidate/AI/локалізація, debug-рівень за `LOG_LEVEL=debug`) файл необмежено росте; лімітів немає. Для 100–200 записів — повільне, але невідворотне зростання.
- **Статус:** CONFIRMED BY CODE. **Confidence:** High. **Виправлення:** ротація за розміром (наприклад, 10 MB × N файлів) або кеп при старті. **Спростування:** якщо в проєкті вже є зовнішня ротація (немає в коді).

### PASS3-F05 — Згенеровані Wails-біндинги `frontend/wailsjs/go/models.ts` мають trailing whitespace у доданих рядках — P3

- **Факт:** `git diff --check cac0da9..HEAD` фіксує `models.ts:52,56,62,117,121,128: trailing whitespace` (порожні рядки з табуляцією у згенерованому бойлерплейті). Також історичний `docs/reports/EARLY_CANDIDATE_PRIORITIZATION_REVIEW.md:63` (blank line at EOF) — не production, pre-existing.
- **Наслідки:** cosmetic; `git diff --check` на діапазон релізу падає через згенерований файл. **Статус:** CONFIRMED BY CODE. **Виправлення:** пост-обробка при генерації Wails-біндингів (або `.gitattributes`/`-whitespace` для цієї директорії) — не редагувати згенерований файл руками. **Спростування:** n/a.

### PASS3-F06 — `DownloadPoster` не обмежує розмір тіла відповіді й не перевіряє content-type — P3

- **Файл:** `internal/tmdb/client.go:796-860` @SHA, зокрема `client.go:851`: `written, err := io.Copy(f, resp.Body)` — без `io.LimitReader`; відповідь записується як `.jpg` незалежно від content-type.
- **Наслідки:** скомпрометований/нестандартний endpoint міг би записати необмежений обсяг у `posters/`. На практиці джерело — фіксований `https://image.tmdb.org` (`client.go:29`), тому ризик низький. Ім'я файлу санітизується (`client.go:800-803`), запис — через temp+rename у `postersDir` — path traversal неможливий.
- **Статус:** CONFIRMED BY CODE. **Confidence:** Medium (наслідок гіпотетичний). **Виправлення:** `io.LimitReader(resp.Body, 20<<20)` + відхилення порожньої/надмірної відповіді. **Спростування:** якщо TMDB гарантує розмір (не гарантує формально).

### PASS3-F07 — Подвійна ініціалізація фронтенду при старті (wails:ready + setTimeout 500 мс) — P3

- **Файл:** `frontend/src/main.js:1579-1593` @SHA — і `EventsOn('wails:ready', ...)`, і `setTimeout(() => { loadAppVersion(); loadStats(); loadMovies(); }, 500)` запускають одні й ті ж завантаження; можливі дубльовані `GetMovies`/`GetStats` на старті. Наслідок — подвійні запити до БД, без втрати даних.
- **Статус:** CONFIRMED BY CODE. **Confidence:** High. **Виправлення:** прибрати один із шляхів (залишити `wails:ready`). **Спростування:** якщо Wails у цій конфігурації не гарантує `wails:ready` (тоді дубль — навмисний fallback; варто guard-flag).

### PASS3-F08 — Уゴда scan-оркестратора немає panic-recovery; два deref `unit` без nil-перевірки — P3 (SUSPECTED)

- **Файли:** `recognition_coordinator.go:92-95` і `469-472` @SHA:
  ```go
  unit := recognitionUnitFor(ctx, a.getFileIdentifier(path))
  unit.outcome, unit.reason = "cancelled", "tmdb_authorization_stopped" // без nil-check
  ```
  `main.go:23-33` має `recover()` лише в `main()`; горутина `RunScan` (`app.go:641+`) власного recover не має — паніка в ній крашить увесь процес. Дочірні worker-горутини мають recover (`recognition_coordinator.go:181-187`).
- **Досяжність сьогодні:** `geminiQueue` наповнюється лише з `scanResult` робітників, кожен з яких створив unit (`recognition_coordinator.go:198`), тому nil малоймовірний — звідси SUSPECTED, не blocker.
- **Статус:** SUSPECTED. **Confidence:** Low (щодо досяжності), High (щодо відсутності recover у горутині scan). **Виправлення:** nil-guard + додати recover у горутину scan з `scan-finished` емісом. **Спростування:** довести інваріант «для кожного path у geminiQueue існує unit» (наприклад, тестом), тоді залишиться лише рекомендація про recover.

## 4. Перевірені коректні гарантії (з доказами)

- **G1 — XSS-поверхня фронтенду мінімальна.** Єдині `innerHTML` у `frontend/src/main.js:17` (статичний шаблон, куди інтерполюються лише імпортовані asset-URL) і `:441` (очищення консолі). Усі динамічні значення — через `textContent`/`innerText` (`logToConsole`, статуси, помилки). URL постерів валідуються `safePosterURL` (`main.js:573-578`: лише `https:` + хост `image.tmdb.org`) у всіх `img.src` за винятком `renderCandidatePopover` (`main.js:1424`), де `details.poster_url`/backend завжди `https://image.tmdb.org/t/p/w500` + path (`internal/tmdb/details.go:227` з `imageBaseURL` у `client.go:29`) — тому й там безпечно. Усі `OpenURL(...)` — лише зі сконструйованих TMDB-URL. **CONFIRMED BY CODE.**
- **G2 — HTML-екранування вітрини підтверджено виконанням.** Overlay-тест `testdata/pass3/zz_pass3_audit_test.go` (запущений через `go test -overlay`, production-файли не змінювалися): `web.Generate` із XSS-фікстурами (теги/атрибути/`javascript:` URL у назвах, сюжеті, жанрах, акторах, імені файлу, poster URL) для mobile та local варіантів — жоден raw-маркер (`<script>alert`, `<img src=x`, `src="javascript:` тощо) не присутній; є екрановані форми (`&lt;script&gt;`, `&#34;`), `javascript:` у src/href нейтралізовано html/template urlFilter. **REPRODUCED** (`--- PASS: TestPass3ShowcaseEscapesUntrustedFields`). Шаблон — `html/template` (`internal/web/generator.go:70-73`), `template.HTML` застосовано лише до статичних SVG-іконок.
- **G3 — Формульна ін'єкція в Sheets неможлива:** `ValueInputOption("RAW")` (`internal/sheets/sheets.go:89`). **CONFIRMED BY CODE.**
- **G4 — Секрети:** (а) в git-історії немає рядків за шаблонами `AIza…`, `gh[pousr]_…`, `github_pat_…`, `gsk_…`, `xai-…`, `sk-…` (0 унікальних збігів; 32-hex збіги — це SHA-і/фікстури, не прив'язані до `API_KEY=`); `.env`/`credentials.json`/`movies.db` ніколи не трекалися, трекується лише `.env.example` з порожніми значеннями. (б) Логи: `utils.SetLogSecrets(4 API keys)` (`main.go:48`); `safeLogAttr` (`internal/utils/logger.go:88-128`) відкидає атрибути `url/stack/panic/entry/body/response/prompt`, замінює `error` на `"omitted"` (окрім cancelled/deadline), хешує path-like ключі через `FileKey` (sha256); `safeLogText` (`logger.go:138-153`) маскує рядки з `://`, `:\\`, ведучим `/`, `api_key=`, `authorization:`, `bearer ` та будь-який зареєстрований секрет. JSON-логер екранує контрольні символи → ін'єкція рядків у JSONL неможлива. (в) TMDB-ключ у query (`client.go:277` тощо) маскується в помилках `maskAPIKey` (`client.go:50,60-71`, застосовано в `doRequest` `:734`); `AuthorizationError` містить лише path, не query. (г) Git-діагностика маскується `safeGitDiagnostic` (`app_git_log.go:14-27`): URL, токени `github_pat_`/`gh*_`, `Authorization:`/паролі, Windows-шляхи, ліміт 8192 байт. (д) `analyze_logs.py` — read-only, потокове читання, у markdown-вивід потрапляють лише allowlisted поля `TIMELINE_FIELDS`, рядки екрануються від backtick-ін'єкції (`.replace("`", "\\u0060")`), дублікати JSON-ключів і биті рядки рахуються як anomalies. **CONFIRMED BY CODE + тести (18 python-тестів OK).**
- **G5 — Публікація Pages захищена:** `validPagesRepository` (https, без userinfo, без `?#%\\`, шлях `owner/repo`) `app_github.go:24-36`; валідація гілки (`check-ref-format`, відкидання `-`-префікса/`HEAD`/`@`/NUL, `app_github.go:84-89`); клон у `os.MkdirTemp` із `defer os.RemoveAll` і surfacing помилки cleanup (`app_github.go:111-130`); `clone --depth 1 --single-branch --no-tags --template= --branch … -- <url> .` + `show-ref --verify refs/heads/<branch>`; захист від symlink/submodule поверх `index.html` (`ls-files --stage` + `Lstat`, `app_github.go:148-156`); env git-процесу очищено від `GIT_DIR/GIT_INDEX_*/GIT_CONFIG*/GIT_ASKPASS/…`, `core.hooksPath=DevNull`, `core.askPass=` порожній, `GIT_TERMINAL_PROMPT=0`, `WaitDelay=2s` (`app_github.go:41-62`); cancellation вбиває увесь process tree (`taskkill /T /F` на Windows, `Setpgid`+SIGKILL на unix — `app_pages_process_windows.go:27-42`, `app_pages_process_unix.go:15-18`); non-fast-forward → `errPagesRemoteChanged` → до 3 спроб зі свіжого клону (`app_github.go:77-108, 230-244`); push — `origin HEAD:refs/heads/<branch>` із `--no-follow-tags`, без зовнішнього pull/merge. Git-експерименти в тестах — лише локальні bare-репозиторії у `t.TempDir()` із `url.<file://>.insteadOf` у тимчасовому `GIT_CONFIG_GLOBAL`, `GIT_ALLOW_PROTOCOL=file`, `GIT_CONFIG_NOSYSTEM=1` (`app_github_test.go:46-76`) — робочий репозиторій не зачіпається (перевірено: `TestPagesPublishesFromAnyDirectory` тощо passed у складі suite). **CONFIRMED BY CODE + тести.**
- **G6 — Редактор `.env`:** optimistic concurrency за sha256-revision (`app_env.go:59-62` — відмова при зовнішній зміні), валідація розміру ≤1 МБ/UTF-8/без NUL, синтаксис через `godotenv.Unmarshal`, атомарний запис temp+chmod+fsync+`os.Rename`, mutex, лише `cfg.EnvPath`. **CONFIRMED BY CODE.**
- **G7 — Cancellation/lifecycle:** `beginScanOperation` mutex-guard busy (`app_ai_fix.go:21-37`); `StopScan` → `cancelScan` (`app.go:210-222,902-909`); `shutdown` скасовує repair/github/scan, чекає `a.wg`, потім закриває TMDB-клієнт і БД (`app.go:167-192`); `last_scan_at` пишеться лише при повному успіху (`app.go:1773-1789`); STOP/disk error не оновлюють його. **CONFIRMED BY CODE.**
- **G8 — Видалення запису безпечне щодо шляхів:** `DeleteMovie` видаляє постер лише через `ResolvePosterPath`, який для relative шляхів вимагає `filepath.IsLocal` (без `..`) і з'єднує з `BaseDir` (`internal/config/internal_paths.go:41-52`) — traversal неможливий. **CONFIRMED BY CODE.**
- **G9 — TMDB HTTP-клієнт:** context-aware запити, rate-limit із ctx, лічильники logical/physical розділені (`scan_authorization.go`), без кешування результатів, ключ не потрапляє в логи/помилки (G4). **CONFIRMED BY CODE.**
- **G10 — Stale-response захист у фронтенді:** `searchEditorVariants` оновлює UI лише якщо `editorVariants === operation && editorActiveFilename === filename` (`main.js:1333-1347`); `detailsButton` перевіряє `!item.isConnected` і зміну selection (`main.js:1362-1371`); `runIndividualFix` не перезаписує запис, що змінився під час операції (`unchanged` check, `main.js:1450-1460`); busy-стани (`fixingFilename`/`repairingFilename`) блокують дублюючі кнопки. **CONFIRMED BY CODE + frontend-тести (individual-fix/editor-variants).**

## 5. Матриця покриття (моя область, PASS 3)

| Файл/пакет | Покриття |
|---|---|
| `frontend/src/main.js` (1593 рядки) | повністю (читання + diff baseline→HEAD) |
| `frontend/src/editor-state.js`, `metadata.js`, `metadata-popover.js`, `model-tables.js`, `folder-tables.js`, `config-editor.js`, `settings-menu.js`, `about-dialog.js`, `test-runner.mjs` + `*.test.mjs` | повністю |
| `frontend/wailsjs/go/main/App.js`, `App.d.ts`, `models.ts`, `frontend/index.html`, `frontend/wailsjs/runtime/` | повністю (наявність runtime.js перевірена; diff bindings) |
| `app.go` (2000 рядків, бріджі RunScan/StopScan/Sync*/Open*/Get*/Set* та оркестрація) | повністю по бріджах і lifecycle; глибока логіка розпізнавання — побіжно (не моя область) |
| `app_github.go`, `app_git_log.go`, `app_pages_process_{windows,unix}.go` | повністю |
| `app_env.go`, `app_confirm.go`, `app_ai_fix.go`, `app_repair.go`, `app_manual_observability.go`, `app_scan_observability.go`, `app_recognition_log.go` | повністю |
| `internal/sheets/sheets.go` | повністю |
| `internal/web/generator.go` | повністю + виконуваний overlay-тест екранування |
| `internal/utils/logger.go`, `observability.go`, `path_display.go`, `system.go` | повністю (основне) |
| `internal/ai/observability.go`, `gemini.go`, `groq.go`, `grok.go` (частини щодо логів/keys/err) | побіжно (повний аудит AI — інший прохід) |
| `internal/tmdb/client.go` (doRequest, maskAPIKey, DownloadPoster, rate limit) | побіжно; `search.go`/`file_recognition*.go` — не відкривалися глибоко (інший прохід) |
| `internal/storage/*` | не відкривалися (інший прохід), окрім згадки про `ai_resolutions` у коментарі |
| `internal/scanner/scanner.go` | не відкривався (інший прохід) |
| `internal/config/*` | `config.go`, `internal_paths.go`, `media_paths.go`, buildmode — повністю; решта побіжно |
| `tools/analyze_logs.py`, `tools/test_analyze_logs.py` | повністю + запуск 18 тестів |
| `scripts/sync-version.mjs`, `scripts/sync-version.test.mjs` | побіжно + запуск тесту |
| `main.go`, `wails.json`, `go.mod/go.sum` (лише diff) | повністю |
| `index.html` (корінь), `local_index.html` | index.html — як артефакт (G1/F01); local_index.html — не відкривався (приватні дані) |
| `docs/reports/**`, `ROADMAP.md`, `CHANGELOG.md`, checklist/handoff | **не відкривалися** (незалежність проходу) |

## 6. Фактичні команди та результати перевірок

Усі команди — з кореня репо. Перед запуском Go-тестів дочірній процес отримав `env -u TMDB_API_KEY -u GEMINI_API_KEY -u GROQ_API_KEY -u GROK_API_KEY -u MOVIELIST_LIVE_* …` (значення не читалися), щоб live-gates були вимкнені й реальні ключі не потрапили в тестові процеси; тести використовують лише фікстурні ключі (`gsk_fake`, `fixture-key`) і `t.TempDir()` (42 файли з `t.TempDir()`); live-тести загорнуті в `os.Getenv("MOVIELIST_LIVE_*") != "1" → t.Skip` (перевірено: `--- SKIP: TestChecklistLiveTMDB`, `TestLiveGroq*` тощо). Налаштування середовища агента не змінювалося.

| Команда | Результат |
|---|---|
| `git rev-parse --show-toplevel / HEAD / status --short` | `D:/movielist2/movielist-app`; `6e6d59e…`; лише `?? docs/reports/pre-release-audit/` |
| `go vet ./...` | RC=0, зауважень немає |
| `go test -count=1 -timeout 240s ./...` | **RC=0, усі пакети `ok`**: `movielist-app` 89.7s, `internal/ai`, `internal/config`, `internal/scanner`, `internal/sheets`, `internal/storage`, `internal/tmdb`, `internal/utils`, `internal/version`, `internal/web` — всі `ok` |
| `go test -race …` | **Не виконано:** `-race` потребує cgo; у середовищі немає C-компілятора (`cgo: C compiler "gcc" not found`). Це відсутність інструмента, не падіння тестів — не-race suite пройшов |
| `npm --prefix frontend test` | RC=0: усі 10 наборів frontend-тестів passed (incl. `individual fix`, `editor variants`, `version synchronization`) |
| `python -B -m unittest discover -s tools -p 'test_analyze_logs.py'` | RC=0: `Ran 18 tests … OK` |
| `git diff --check` (робоче дерево) | чисто (єдине незатрекане — новий каталог звітів `docs/reports/pre-release-audit/`) |
| `git diff --check cac0da9..HEAD` | 6 trailing-whitespace рядків у `frontend/wailsjs/go/models.ts` + 1 blank-line у старому `docs/reports/EARLY_CANDIDATE_PRIORITIZATION_REVIEW.md` (див. F05) |
| `go test -overlay docs/reports/pre-release-audit/testdata/pass3/overlay.json -run TestPass3 -v ./internal/web/` | **PASS** — екранування вітрини працює (фікстура `testdata/pass3/zz_pass3_audit_test.go`, production-файли не змінювалися) |
| Секрет-скан git-історії: `git log --all -p` + шаблони `AIza…/gh[pousr]_…/github_pat_…/gsk_…/xai-…/sk-…` (вивід тільки кількість унікальних збігів, без значень) | 0 унікальних збігів для всіх key-подібних шаблонів; `API_KEY="<32hex>"` у історії — 0 |
| Зовнішня перевірка вітрини (read-only): fetch `https://shylosa.github.io/MovieList2/` | віддає каталог 101 запис із бейджами `📁 <ім'я файлу>` (див. F01) |

**Не виконувалося (з причин):** live TMDB/AI/Sheets/Pages — 0 за вимогою; запуск production EXE — заборонено; Wails-збірка — не запускалася, бо перезаписує `frontend/dist` і `wailsjs` (робочі артефакти); мутаційне тестування — не проводилося; `-race` — немає C-компілятора; GitHub API для перевірки приватності репо — блокує автоматизований доступ (використано пошукову індексацію + живий Pages як непрямий доказ); глибокий аудит `internal/tmdb` recognition-логіки, `internal/storage`, `internal/scanner` — поза областю PASS 3.

## 7. Ресурси/складність у масштабі 100–200 записів

- `GetMovies` — O(n) з `ResolveMediaPath`/`DisplayFileLabel` на запис; `renderLibrary` перемальовує до 200 карток на кожен keystroke пошуку — O(n) DOM-операцій на подію, прийнятно для 200, але є резерв (віртуалізація) — не дефект.
- Double-fetch на старті (F07) — разовий дубль запитів.
- `SearchTMDBVariants` — до 5 кандидатів, один додатковий page (`SearchManualNextPage` один раз) — відповідає контракту «Варіантів».
- Лог-обсяг: кожен scan при debug пише десятки подій на файл — пов'язано з F04 (ріст без ротації).
- Diff baseline→HEAD у моїй області не додав зайвих HTTP/SQL-обходів: зміни — `main.js` (+214), `editor-state.js`, нові тести, `wailsjs` (+2 методи), `tools/analyze_logs.py` (+354), `internal/utils/logger.go` (+redaction), `internal/ai/observability.go`; `internal/sheets`, `internal/web`, `app_github.go` **не змінювалися** від 3.0.5.

## 8. Якість тестів (спостереження)

- Go: 42 тестові файли з `t.TempDir()`; live-gates через env; mock HTTP через `net.Listen` на 127.0.0.1; Pages-git-тести — лише локальні bare-репозиторії з `insteadOf` у тимчасовому global-конфізі; `TestPagesProcessTreeCancellation` перевіряє вбивство process tree через дочірній процес і локальний TCP; негативні сценарії присутні (auth failure, non-fast-forward, symlink поверх index.html, cleanup failure, duplicate identity audit). Реальні SQLite — так (`storage.New(filepath.Join(t.TempDir(), "movies.db"))` тощо).
- Frontend: тести через `vm.runInContext` із mock-бріджами; негативні сценарії — busy/duplicate-click, late response, зміна selection, помилкові outcome (`candidate/unresolved/busy/timeout/cancelled/error`), scroll-restore; `sync-version.test.mjs` пише лише у `mkdtemp` і прибирає за собою.
- Python: 18 тестів на синтетичних JSONL-fixtures (схеми 1/2, retries, anomalies, duplicate keys, compare).
- Зауваження: flaky-timing — присутні таймінг-залежні тести (`time.After(5s/8s/15s)` у Pages shutdown/process-tree), але з запасом і локальними каналами; у межах прогону — стабільно.

## 9. Руйнівні операції області (перелік для контролю)

1. `SyncToCloud` → `Spreadsheets.Values.Clear(spreadsheetID, sheetName)` (`internal/sheets/sheets.go:63`) — очищення віддаленого аркуша перед записом (F03).
2. `SyncToGitHub` → `git push origin HEAD:refs/heads/<GITHUB_PAGES_BRANCH>` у клоні тимчасового каталогу (`app_github.go:200`) — перезапис гілки Pages у віддаленому репо (з retry при non-fast-forward); `os.RemoveAll` тимчасового клону (захищено).
3. `DeleteMovie` → `os.Remove(poster)` у межах BaseDir/PostersDir (`app.go:268-276`, `internal/config/internal_paths.go:41-52`).
4. `SaveEnvConfig` → атомарний перезапис `.env` (`app_env.go:64-86`).
5. `finalizeScan` → перезапис `local_index.html` (`internal/web/generator.go:56-60`) і `last_scan_at` лише при успіху.
6. Очищення каталогу за результатами scan (`app_scan_cleanup.go`) — блокується при порожньому/частковому обході (F1-захист, поза цим проходом детально не перевірявся).

## 10. Висновок проходу (без загального release verdict)

- P0: **0**. P1: **1** (PASS3-F01 — приватність публічної вітрини/треканого `index.html`; не блокер коду, але варто вирішити до релізу або підтвердити намір). P2: **2** (F02 OpenURL allowlist, F03 Sheets clear-then-write window). P3: **5** (F04–F08).
- Усі заявлені контракти безпеки (redaction, masking, Pages hardening, .env editor, cancellation) підтверджені кодом і тестами; повний офлайн-сьют пройшов чисто.
- Обмеження доказів: `-race` не запускався (немає cgo-компілятора); Wails-збірка не перевірялася; приватність GitHub-репо підтверджена непрямо (індексація + живий Pages), GitHub API недоступний для автоматизації.
