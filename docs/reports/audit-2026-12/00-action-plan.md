# Зведений план дій за результатами аудиту (MovieList App)

- **Дата синтезу:** 2026-12-11
- **Репозиторій / HEAD на момент аудиту:** `main` @ `280122f` (MovieList `3.1.1`)
- **Статус виконання (2026-12-12):** **АРХІВОВАНО (виконано)** — усі 16 кроків (фази 1–5) реалізовано в комітах `bc26a63..36d279f` (фінальний `HEAD`: `36d279f`); чиста production-збірка й ручне приймання в реальному середовищі очікують підтвердження користувача.
- **Джерела аудиту:**
  - Частина 1 — [Harness, збірка, життєвий цикл і конкурентність](01-harness-lifecycle.md) (`14` знахідок)
  - Частина 2 — [Сканер, SQLite-сховище, ідемпотентність, вітрина й Google Sheets](02-scanner-storage-sync.md) (`11` знахідок)
  - Частина 3 — [Парсинг імен файлів, скоринг TMDB і AI-каскад](03-recognition-pipeline.md) (`11` знахідок)
- **Режим виконання:** строго read-only щодо коду застосунку; кожен згаданий файл, символ і діапазон рядків повторно звірено з поточним `HEAD` (`280122f`).

---

## 1. Дедуплікація знахідок і фільтрація хибних спрацювань

Із **36 первинних знахідок** у трьох звітах усі посилання на файли й символи підтверджено в коді. Після об’єднання перетинів і відокремлення історично закритих або контрактних аспектів сформовано **16 атомарних кроків реалізації** та **4 позиції, винесені за межі негайного виправлення**.

### 1.1. Дедупліковані перетини між звітами

| Тема перетину | Пов’язані знахідки | Як об’єднано в плані |
| --- | --- | --- |
| Незахищений від `shutdown()` / `App.wg` виклик `SyncToCloud` і відсутність таймауту | `01/H-3` + `02/M-2` (п. 2) | **Крок 2** — єдиний механізм `lifecycleCtx` + `App.wg` + `closing` і таймаут 2 хв для `SyncToCloud`; парсер `extractID` і діагностика `catalogExtent` залишені в **Кроці 10**. |
| Квотне блокування `quotaLocked`: скидання лише в `RunScan`, класифікація HTTP 429 і пропуск зупинки каскаду локалізації | `01/M-2` + `03/M-2` | **Крок 14** — єдина типізована перевірка `genai.APIError{Code: 429}`, ранній вихід у `translateBulkPrompt` за наявності резерву та скидання `ResetQuotaLock()` у ручних маршрутах. |
| Hardening legacy `internal/ai/grok.go` (`io.LimitReader`, сирі помилки xAI, `User-Agent`, порядок `grokLimiter.Wait`) і `ai.Client.Close()` | `01/L-2` + `03/L-2` (п. 2) | **Крок 16** — повне вирівнювання `grok.go` за зразком `groq.go` і закриття idle HTTP-з’єднань у `shutdown()`; `tryFindByIMDB` винесено в **Крок 15**. |
| Гонка на полях `a.cfg` та утримання `a.scanMutex` у `GetMovies()` | `01/H-4` + `01/L-3` (п. 1) | **Крок 5** — синхронізація читачів `a.cfg` і копіювання конфігу поза циклом `GetMovies()`. |
| Паніка `go-ptn` на `"US"`/`"UK"` та видалення `"panic"`/`"stack"` у `safeLogAttr` | `03/C-2` ↔ `01/M-1` | Незалежні виправлення у **Кроці 3** (захист парсера) та **Кроці 5** (діагностика панік і безпечне закриття логера). |
| PRAGMA у SQLite DSN, SQL-захист upsert, NULL-безпека й атомарність `PatchMovie` | `01/M-3` + `02/H-1` + `02/H-2` + `02/L-1` | **Крок 6** — консолідований пакет надійності `internal/storage/storage.go`. |

### 1.2. Уточнення статусу на `HEAD` (`280122f`) — нуль хибних спрацювань

1. **Історично виправлені першопричини, де в `HEAD` лишився лише залишковий ризик:**
   - `01/C-1`: `go.mod:9` уже оновлено до `github.com/wailsapp/wails/v2 v2.16.0` (Go `1.27.1`). Актуальне завдання — додати в `build.ps1` перевірку відповідності версії встановленого `wails.exe` та його Go-компілятора до `go.mod` (**Крок 1**).
   - `01/H-1`: `slog.Info("app_closed")` уже перенесено до `App.shutdown()` (`app.go:183`). Актуальні дефекти — виконання `main.go` у `-tags bindings` (робота з `%TEMP%`), відсутність `SingleInstanceLock` і глушіння помилок WebView2 у `standardLogBridge` (**Крок 1**).
   - `01/H-2`: горутина warmup уже переведена з `scanCtx` на `a.ctx` (`app.go:752`). Актуальні дефекти — нескасовний `a.ctx` блокує `shutdown()` на 10–15 с, `fetchAIModels(ctx)` ігнорує `ctx` при виклику `GetAIModelCatalog()`, і розбіжність таймаутів 10 с vs 15 с (**Крок 2**).
2. **Поведінка за контрактом (НЕ виправляти як баг):**
   - `02/C-1` (п. 4 — повторна обробка записів із `TmdbID == 0`): згідно з `docs/architecture/RECOGNITION.md` (*«відбирає нові та unresolved файли»*) та `AGENTS.md` (*«Не кешуйте результати розпізнавання»*, *«`ai_resolutions` без робочого читання/запису»*), повторна спроба розпізнати unresolved-запис на наступному скані є штатною. Зменшувати зайві запити потрібно усуненням реальних причин промахів (**Кроки 3, 4, 13**), а не кешуванням чи пропуском `TmdbID == 0`.
3. **Потребує окремого погодження або офлайн A/B (поза негайною чергою):**
   - `02/C-1` (п. 2 — зміна ключа серіальної папки `movies.filename` з представницького епізоду на ключ каталогу): зачіпає стабільний зовнішній ключ `movies.filename` і контракт `MediaIdentifier`/`ResolveMediaPath` (`AGENTS.md`); потребує окремого дизайн-рішення та міграції БД. У **Кроці 7** виконуються лише безпечні виправлення (`!isAuxiliaryVideo`, `maxSize = -1`).
   - `03/M-3` (п. 2 — пріоритет `score > 0.95` над `containsTitleTokens` у `matchTitle`): алгоритмічна зміна скорингу; потребує контрольованого офлайн A/B-порівняння за `docs/operations/DEVELOPMENT.md#контрольоване-ab-порівняння`.
   - `02/L-2` (п. 1 — відсутність `ProviderModels` у `frontend/wailsjs/go/models.ts`): відоме обмеження генератора Wails v2 (`docs/architecture/WAILS_UI_CONTRACTS.md:14`); `frontend/wailsjs` не редагується вручну.
   - `02/H-1` (`PatchMovie`): підтверджений дефект в експортованому методі сховища (0 production-викликів на `HEAD`, використовується у `internal/storage/storage_test.go`), включений у **Крок 6** для цілісності API сховища.

---

## 2. Зведена матриця по підсистемах

| Підсистема | Статус | Ключові ризики (перевірено на `HEAD`) | Уражені файли | Кроки плану |
| --- | --- | --- | --- | --- |
| **Збірка, Harness і гігієна** | **Потребує захисту** | Відсутня перевірка версії `wails.exe`/Go у `build.ps1` (регресія `embed` на Wails v2.12); `main.go` виконується під `-tags bindings` у `%TEMP%`; 4 CRLF-файли та 2 `gofmt`-зауваження в архівних фікстурах | `build.ps1`, `main.go`, `go.mod`, `internal/version/version.go`, `pack.ps1`, `pack_txt.ps1`, `.vscode/settings.json` | 1, 16 |
| **Життєвий цикл, WebView2 і конкурентність** | **Критично** | Асинхронний `OnStartup` гониться з RPC і `OnShutdown`; `a.ctx` у Wails v2 ніколи не скасовується; warmup і низка RPC не закриваються/не чекаються в `shutdown()`; data race на `a.cfg`; `os.Exit(1)` обходить `CloseLogger()`, `safeLogAttr` ріже паніки; немає `SingleInstanceLock`, глушаться помилки WebView2 | `main.go`, `app.go`, `app_ai_fix.go`, `app_env.go`, `app_folders.go`, `app_confirm.go`, `app_repair.go`, `app_github.go`, `app_models.go`, `app_groq_models.go`, `internal/utils/logger.go`, `frontend/src/main.js` | 1, 2, 5, 16 |
| **Конфігурація `.env` і GitHub Pages** | **Помірний ризик** | `gsk_`-ключ лишається в `Config.GrokAPIKey` і може йти на `api.x.ai`; `godotenv.Load` поступається OS env; одиночні `\r` у `SaveEnvConfig`; `SyncToGitHub` без `--no-gpg-sign`, неповний фільтр `GIT_*`, немасковані UNC-шляхи | `internal/config/config.go`, `app_env.go`, `app_github.go`, `app_git_log.go` | 11 |
| **Сканер, ідемпотентність і cleanup** | **Критично** | Нескінченний `backfillCatalogRatings` для `vote_count == 0`; асиметрія регістру/namespace між `planScanCleanup` і `filterUnrecognizedPaths` на Windows (дублікати); `isAuxiliaryVideo` не виключено з `maxSize` і 0-байтові файли ігноруються; `setMediaFolder` втрачає старий корінь; TOCTOU `DeleteMissingMovieKeys` vs `ConfirmTMDBCandidate` | `app.go`, `app_scan_cleanup.go`, `internal/scanner/scanner.go` | 7 |
| **SQLite-сховище й постери** | **Високий ризик** | Неповний guard `excluded.tmdb_id = 0` у `movieUpsertTemplate`; 3-значна логіка `tmdb_id IS NULL` (`GetStatsCounts`, `identityChangeSQL`); nullable текстові колонки без `COALESCE` і тихе викидання рядків у `GetMoviesByFilenames`; неатомарний `PatchMovie`; регістрозалежне видалення постерів на Windows і маскування помилок `os.ReadDir`/`os.Remove`; DSN без `_synchronous=NORMAL&_foreign_keys=1` | `internal/storage/storage.go`, `internal/storage/candidate_confirmation.go`, `internal/storage/review_candidate.go`, `app.go` | 6, 8 |
| **Wails Bridge, UI, HTML-вітрини й Google Sheets** | **Високий ризик** | Перетин `RepairMetadata` + `RunScan` назавжди блокує UI у `isScanning = true`; `ConfirmMovieReview`/`RepairMetadata` не заповнюють `FilePath`/`FileLabel`; `DisplayFileLabel("")` повертає `"."`; необгорнутий `localStorage.getItem('viewMode')` ламає скрипт вітрини; `card.innerText` ламає пошук у мобільній сітці; `extractID` у Sheets ламається на query/fragment/`/u/0/d/` | `frontend/src/main.js`, `app.go`, `app_confirm.go`, `app_repair.go`, `recognition_coordinator.go`, `internal/utils/path_display.go`, `internal/web/generator.go`, `internal/sheets/sheets.go` | 2, 9, 10 |
| **Парсинг, транслітерація й скоринг TMDB** | **Критично** | Пошкоджений `phoneticForms` (`"??"`/`"?"`) ламає `commonScriptTitle` для всіх назв із `?` і діакритиками; runtime-паніка `go-ptn` (`[:-1]`) на `"US"`/`"UK"` + залишковий витік контейнерів і `filepath.Ext`; одиночні серії без `SxxExx` і ручні потоки втрачають TV-детекцію; витік `AMZN` у запити/трансліт; пропуск `ensureTitleEvidence` для нових `propose` (`reused == false`); 16 мертвих констант | `internal/tmdb/recognition_rank.go`, `internal/tmdb/parser.go`, `internal/tmdb/search.go`, `internal/tmdb/file_recognition.go`, `internal/tmdb/recognition_recovery.go`, `internal/tmdb/recognition_ai.go`, `internal/tmdb/client.go`, `internal/tmdb/models.go`, `recognition_coordinator.go`, `app_ai_fix.go`, `app.go` | 3, 4, 13, 15, 16 |
| **Локалізація TMDB і AI-каскад** | **Високий ризик** | Early-exit на `uk-UA` перевіряє порожній `titles["ru-RU"]` і пропускає російський fallback як `tmdb_uk-UA`; `useRootFallback == false` може затерти `TitleUA`; суперечність `ReasoningEffort` виключає `grok-3-mini`; 15-с `WithTimeout` обрізає бюджет резерву (Groq/Grok); баги `cleanJSON`, порожній `[]` без fallback; асиметрія `quotaLocked` і 429 | `internal/tmdb/details.go`, `internal/tmdb/localization.go`, `app_models.go`, `internal/ai/gemini.go`, `internal/ai/recognition.go`, `internal/ai/groq.go`, `internal/ai/grok.go`, `app.go`, `app_ai_fix.go`, `app_repair.go` | 12, 14, 16 |

---

## 3. Покрокова черга виправлень (за впливом і безпекою)

> **Правило виконання:** кожен крок реалізується ізольовано з mock-транспортами й тимчасовою SQLite (без live API, реальної медіатеки, реальної `movies.db` і без автоматичної публікації GitHub Pages). Усі змінені файли зберігати в UTF-8 без BOM і з LF.

---

### Фаза 1 — Блокери збірки, життєвого циклу, панік і конкурентності (P0)

#### Крок 1. Захист `build.ps1`, ізоляція `-tags bindings`, `SingleInstanceLock` і видимість помилок WebView2
- **Знахідки:** `01/C-1`, `01/H-1`.
- **Цільові файли й символи:**
  - `build.ps1` (перевірка перед рядком `54`)
  - `main.go` (`main`, `options.App`), новий `main_bindings.go` (`//go:build bindings`)
  - `internal/utils/logger.go` (`standardLogBridge.Write`)
- **Що виправити:**
  1. У `build.ps1` перед `& wails` звіряти `go version -m (Get-Command wails).Source` із версією `github.com/wailsapp/wails/v2` у `go.mod` та активною версією Go, при розбіжності завершувати з точним текстом `go install github.com/wailsapp/wails/v2/cmd/wails@<version>`.
  2. Розділити `main.go` (`//go:build !bindings`) і мінімальний `main_bindings.go` (`//go:build bindings`), який викликає `wails.Run` із `Bind: []interface{}{NewApp()}` без `InitLogger`, `periodicSync` і `config.Load`.
  3. Додати `SingleInstanceLock` у `options.App` у `main.go` із підняттям активного вікна у `OnSecondInstanceLaunch`.
  4. У `standardLogBridge.Write` (`internal/utils/logger.go:188-200`) класифікувати `[WebView2] Environment creation failed` як `slog.Error("webview2_environment_failed")` (без сирих шляхів/тексту) і `[WebView2] Environment created successfully` як `slog.Debug("webview2_environment_ready")`.
- **Інваріанти для збереження:**
  - Залишити `go 1.27.1` і `wails/v2 v2.16.0` у `go.mod`; `internal/version/VERSION` лишається єдиним джерелом версії.
  - Не редагувати вручну `frontend/wailsjs/*`; зберегти повний список 39 експортованих методів `*App`.
  - Не писати секрети, абсолютні шляхи чи сирі рядки `log.Printf` у `app.jsonl`.
- **Верифікація:**
  - `go test -count=1 ./internal/utils ./internal/version`
  - `go build -tags bindings -o nul .` (переконатися, що bindings-збірка компілюється ізольовано)
  - `go vet ./...`
  - Новий unit-тест `standardLogBridge` для подій WebView2 у `internal/utils/http_idle_test.go`.

#### Крок 2. Бар’єр готовності `OnStartup`, скасовний `lifecycleCtx`, захист усіх RPC у `shutdown()` і виправлення warmup
- **Знахідки:** `01/C-2`, `01/H-2`, `01/H-3`, `02/M-2` (п. 2).
- **Цільові файли й символи:**
  - `app.go` (`App`, `NewApp`, `startup`, `shutdown`, `GetMovies`, `GetStats`, `DeleteMovie`, `OpenShowcase`, `SyncToCloud`, `GetAIModelCatalog`, `fetchAIModels`, `RunScan`, `SearchTMDBVariants`, `GetTMDBCandidateDetails`, `UpdateMovie`)
  - `app_ai_fix.go` (`beginScanOperation`), `app_env.go` (`GetEnvConfig`, `SaveEnvConfig`), `app_folders.go` (`SetScanFolders`, `SetExcludedFolders`), `app_confirm.go` (`ConfirmMovieReview`), `app_repair.go` (`RepairMetadata`), `app_models.go` (`GetGrokModelCatalog`), `app_groq_models.go` (`GetGroqModelCatalog`)
- **Що виправити:**
  1. Додати в `App` власний `lifecycleCtx, lifecycleCancel := context.WithCancel(ctx)` (похідний від Wails `ctx`, щоб зберегти runtime-значення Wails), який скасовується у `shutdown()` **до** `a.wg.Wait()`.
  2. Синхронізувати завершення `startup()` через `startupDone chan struct{}` (і облік у `a.wg` або ініціалізацію критичних полів до готовності RPC), усунувши nil-deref `a.ctx`/`a.db` при ранньому IPC або ранньому `shutdown()`; оновлювати `a.cfg` у `restore*` під `a.scanMutex`.
  3. Завести спільний метод реєстрації операцій у `a.wg` під прапорцем `closing` для `SyncToCloud` (додати `context.WithTimeout(..., 2*time.Minute)`), `UpdateMovie`, `SearchTMDBVariants`, `GetTMDBCandidateDetails`, `ConfirmMovieReview`, `DeleteMovie`, `OpenShowcase` та каталогів моделей (`GetAIModelCatalog`, `GetGrokModelCatalog`, `GetGroqModelCatalog`).
  4. Передати `ctx` із `fetchAIModels(ctx)` у внутрішній `getAIModelCatalog(ctx)` (на базі `lifecycleCtx`, не `scanCtx`), узгодити `a.aiModelsHTTPClient.Timeout` (`15s`) із `context.WithTimeout(..., 15*time.Second)` і виправити коментар на `app.go:745`.
- **Інваріанти для збереження:**
  - `StopScan` скасовує **лише** `scanCancel`; warmup і `finalizeScan` використовують `lifecycleCtx` (переживають `STOP`, але скасовуються в `shutdown()`).
  - `shutdown()` спочатку скасовує всі активні операції, чекає `a.wg.Wait()` і лише потім закриває `tmdbClient` та `db`.
  - `App.modelsGroup` лишається тільки для каталогів моделей; деталі й preview TMDB працюють без кешу та `singleflight`.
  - Усі сигнатури Bridge API незмінні.
- **Верифікація:**
  - `go test -count=1 -run "Test.*Lifecycle|Test.*Shutdown|Test.*Warmup|Test.*GetAIModels|Test.*Groq|Test.*Confirm|Test.*Repair" .`
  - `go test -count=1 ./...`
  - Нові тести: RPC до завершення `startup`, негайне скасування warmup та `SyncToCloud` при `shutdown()`.

#### Крок 3. Захист `ParseFilename` від паніки `go-ptn` на `"US"`/`"UK"` та усунення залишкового витоку розширень
- **Знахідки:** `03/C-2`.
- **Цільові файли й символи:**
  - `internal/tmdb/parser.go` (`ParseFilename`, новий `safePTNParse`)
  - `internal/tmdb/search.go` (`cleanExactContextTitle`, `reExt`)
  - `app.go` (`normalizeCandidatePlaceholder`)
- **Що виправити:**
  1. Обгорнути `ptn.Parse(nameForPTN)` у `safePTNParse(nameForPTN)` із захистом від `countryre` (`\b(US|UK)$`) на 2-символьних токенах та `defer recover()` із поверненням помилки для штатного `cleanFallback`.
  2. Виконувати `strings.TrimSpace` перед зняттям розширення у `ParseFilename`; для входу `go-ptn` ввести розширений патерн відеоконтейнерів (`reParserExt`: `.mkv|.mp4|.avi|.mov|.m4v|.webm|.wmv|.ts|.m2ts|.mpg|.mpeg|.flv`, ітеративно для подвійного суфікса), не змінюючи `scanner.videoExts`.
  3. У `cleanExactContextTitle` (`search.go:748`) і `normalizeCandidatePlaceholder` (`app.go:1253`) замінити сирий `filepath.Ext` на `reExt` / `reParserExt`, щоб зберегти `"Mr. & Mrs. Smith"`, `"WALL.E"` і папки з `.2026`.
- **Інваріанти для збереження:**
  - Контракт R13-A (`docs/architecture/RECOGNITION.md#розширення-у-parsefilename-r13-a`): `"WALL.E"` → `"WALL E"`, текстові суфікси `.2026`/`.E` не обрізаються, `scanner.videoExts` лишається 4 форматами.
- **Верифікація:**
  - `go test -count=1 ./internal/tmdb`
  - `go test -count=1 -run "TestR13A|TestCandidates|TestManualFix" .`
  - Нові регресійні тести в `internal/tmdb/parser_test.go`: `"US.2019.1080p.BluRay.mkv"`, `"UK.2020.WEB-DL.mkv"`, `"The Death of Robin Hood.m4v"`, `"Mr. & Mrs. Smith.mkv"`, хвостові пробіли.

#### Крок 4. Відновлення таблиці `phoneticForms` (усунення mojibake `"??"` / `"?"`)
- **Знахідки:** `03/C-1`.
- **Цільові файли й символи:**
  - `internal/tmdb/recognition_rank.go:71-75` (`phoneticForms`, `phoneticTitle`, `commonScriptTitle`)
- **Що виправити:**
  1. Замінити пошкоджені ASCII-плейсхолдери `"??"` і `"?"` на явні Unicode-послідовності: `"\u0161\u010d", "sch"`, `"\u010d", "ch"`, `"\u0161", "sh"`, `"\u017e", "zh"`.
- **Інваріанти для збереження:**
  - `commonScriptTitle` лишається локальним крос-скриптовим порівнянням без додаткових HTTP-запитів (вердикт Stage 2.6).
  - Незмінний порядок правил і поріг `significantRunes >= 5`.
- **Верифікація:**
  - `go test -count=1 ./internal/tmdb`
  - Нові регресійні тести в `internal/tmdb/translit_test.go` / `internal/tmdb/file_recognition_test.go`: `"Kto.ya.2014.mkv"` ↔ `"Кто я?"`, `"Gde.ty.Adam.mkv"` ↔ `"Где ты, Адам?"`, латинські форми з `č`, `š`, `ž`, `šč`.

#### Крок 5. Безпечне закриття логера, діагностика панік і усунення data race на `a.cfg`
- **Знахідки:** `01/M-1`, `01/H-4`, `01/L-3` (п. 1).
- **Цільові файли й символи:**
  - `main.go` (`main` -> `run() int`), `app.go:147,152` (`startup`), `app.go:247-258` (`GetMovies`), `app.go:992` (`SearchTMDBVariants`), `app.go:1639` (`updateMovieHint`)
  - `app_github.go:77` (`syncToGitHub`)
  - `internal/utils/logger.go` (`safeLogAttr`, `periodicSync`, `CloseLogger`)
- **Що виправити:**
  1. Винести тіло `main()` у `run() int`, щоб `defer utils.CloseLogger()` завжди виконувався перед `os.Exit(code)`; у `app.startup` закривати логер перед фатальним виходом.
  2. У `internal/utils/logger.go` додати `syncDone chan struct{}` і `sync.Mutex`, щоб `CloseLogger()` чекав `<-syncDone` перед `logFile.Sync()`/`Close()` та обнуляв `logFile`.
  3. У `safeLogAttr` замість повного видалення `"panic"`/`"stack"` передавати санітизований тип/помилку й список функцій стеку без абсолютних шляхів і секретів (через `safeLogText`).
  4. Захистити копіювання `*a.cfg` у `syncToGitHub` та виклики `a.cfg.ResolveMediaPath` у `SearchTMDBVariants` і `updateMovieHint` за допомогою `a.scanMutex` (або окремого `cfgMu sync.RWMutex`); у `GetMovies()` робити копію джерел під м’ютексом і резолвити шляхи поза блокуванням.
- **Інваріанти для збереження:**
  - Жодного витоку секретів (`SetLogSecrets`) чи абсолютних шляхів користувача в `app.jsonl`.
  - Збереження `safeWriter` для production-білдів `-H windowsgui`.
- **Верифікація:**
  - `go test -count=1 ./internal/utils`
  - `go test -count=1 -run "Test.*GitHub|Test.*Folders|Test.*Candidates|Test.*UpdateMovie" .`
  - Новий тест конкурентного `CloseLogger()` + `periodicSync` та санітизованого логування паніки у `internal/utils/logger_level_test.go`.

---

### Фаза 2 — Цілісність SQLite-сховища, ідемпотентність сканера й очищення постерів (P1)

#### Крок 6. Укріплення SQLite: DSN PRAGMA, повний guard `movieUpsertTemplate`, NULL-безпека та атомарний `PatchMovie`
- **Знахідки:** `01/M-3`, `02/H-1`, `02/H-2`, `02/L-1`.
- **Цільові файли й символи:**
  - `internal/storage/storage.go` (`movieUpsertTemplate`, `identityChangeSQL`, `New`, `InitSchema`, `GetAllMovies`, `PatchMovie`, `mergeMoviePatch`, `saveMoviesBatch`, `getMovieAndReviewCandidate`, `CleanMissingMovies`, `DeleteMissingMovieKeys`, `GetStatsCounts`, `GetMoviesByFilenames`)
- **Що виправити:**
  1. У `New()` (`storage.go:128-148`) додати `_synchronous=NORMAL&_foreign_keys=1` у DSN (як для plain path, так і для `file:` URI).
  2. У `movieUpsertTemplate` додати гілку `WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.<col>` для `genres`, `"cast"`, `plot`, `poster_url`, `local_poster_path`, `vote_average`, `vote_count`; замінити `movies.tmdb_id` → `COALESCE(movies.tmdb_id, 0)` та `movies.media_type` → `COALESCE(movies.media_type, '')` у `movieUpsertTemplate`, `identityChangeSQL` і `GetStatsCounts` (`WHERE COALESCE(tmdb_id, 0) = 0`).
  3. Додати `COALESCE(..., '')` для всіх 8 текстових колонок у `GetAllMovies`, `getMovieAndReviewCandidate` і `GetMoviesByFilenames`; у `GetMoviesByFilenames` повертати помилку `rows.Scan` замість `continue`, дедуплікувати `filenames` перед чанкуванням і перевіряти `ctx.Err()` на межі чанків.
  4. У `PatchMovie` виконувати читання й запис в одній транзакції під `db.posterMu`; при зміні typed identity не переносити старі метадані `base`; заборонити unresolved-перезапис поверх `TmdbID > 0`.
  5. В `InitSchema:241` перевіряти існування `localization_fingerprint` (`SELECT localization_fingerprint FROM movies LIMIT 0`), як для `review_candidate`; у `saveMoviesBatch` відхиляти порожній `m.Filename`; у `DeleteMissingMovieKeys` використати `tx.PrepareContext` + `ctx.Err()`; у `CleanMissingMovies` нормалізувати `fname` і не ковтати помилку `rows.Scan`.
- **Інваріанти для збереження:**
  - `SetMaxOpenConns(1)`, WAL, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`.
  - Транзакційність `SaveMoviesBatch`, захист confirmed identity, збереження `ai_resolutions` без робочих читань/записів/очищення, `filenameChunkSize = 500`.
- **Верифікація:**
  - `go test -count=1 ./internal/storage`
  - `go test -count=1 -run "TestR6|TestScanCleanup|TestReviewCandidate|TestLocalization" .`
  - Нові тести в `internal/storage/storage_test.go`: legacy-рядок із `NULL` у `tmdb_id` і текстових колонках, upsert `TmdbID=0` із заповненим `plot`/`genres` поверх `TmdbID>0`, `PatchMovie` при зміні `movie -> tv`.

#### Крок 7. Ідемпотентність сканів: `backfillCatalogRatings`, симетрія `filterUnrecognizedPaths`, вибір відео й захист коренів
- **Знахідки:** `02/C-1` (п. 1, п. 2 част., п. 3), `02/M-4`.
- **Цільові файли й символи:**
  - `app.go` (`backfillCatalogRatings`, `filterUnrecognizedPaths`, `setMediaFolder`, `RunScan`)
  - `internal/scanner/scanner.go` (`getLargestVideoInDir`, `isAuxiliaryVideo`)
  - `app_scan_cleanup.go` (`planScanCleanup`, `scanPathKey`)
- **Що виправити:**
  1. У `backfillCatalogRatings` (`app.go:870-906`): не додавати запис у `patches`, якщо `details.VoteCount == movie.VoteCount && details.VoteAverage == movie.VoteAverage`; додати легкий маркер/умову (напр., ідемпотентна колонка `rating_checked_at` або пропуск повторної перевірки `vote_count == 0` у межах cooldown без зміни identity), щоб визнані записи з 0 голосів не спричиняли нескінченні запити TMDB на кожному скані.
  2. У `filterUnrecognizedPaths` (`app.go:1712-1730`): паралельно з `recognized[m.Filename]` індексувати `scanPathKey(resolvedPath)` через `a.cfg.ScannedMediaPath(m.Filename)` (симетрично до `planScanCleanup:58`), щоб зміна регістру на Windows або namespace не запускала повторне розпізнавання й дублювання.
  3. У `Scanner.getLargestVideoInDir` (`internal/scanner/scanner.go:179-219`): обирати `largestVideo` передусім серед основних відео (`!isAuxiliaryVideo`), із fallback на допоміжні лише за відсутності основних, та ініціалізувати `maxSize = int64(-1)` для 0-байтових файлів.
  4. У `setMediaFolder` (`app.go:343-374`): зберігати попередній `MediaFolderPath` у `MediaSources` (як у `SetScanFolders`).
  5. Перед `DeleteMissingMovieKeys` (`app.go:834`): виключати з `cleanup.missing` ключі з активною/оновленою `ConfirmTMDBCandidate`-сесією (усунення TOCTOU).
- **Інваріанти для збереження:**
  - Не кешувати результати розпізнавання й не пропускати unresolved-записи (`TmdbID == 0`).
  - Зберегти зовнішній ключ `movies.filename`, захист F1 (порожній обхід блокує cleanup) і блокування cleanup при недоступному/неповному джерелі.
  - Зберегти сигнатуру експортованого `SelectMediaFolder`.
- **Верифікація:**
  - `go test -count=1 ./internal/scanner ./internal/config`
  - `go test -count=1 -run "TestScanCleanup|TestF1|TestEmptyScan|TestFilterUnprocessed|TestBackfill|TestPortablePaths|TestConfirm" .`
  - Нові тести: другий скан для TV з `vote_count == 0` виконує 0 запитів TMDB; Windows case-різниця не дублює запис; `Extras/huge.mkv` не витісняє основний епізод.

#### Крок 8. Безпечне очищення локальних постерів на Windows (`CleanOrphanPosters` і `DeleteMovieWithPoster`)
- **Знахідки:** `02/H-3`.
- **Цільові файли й символи:**
  - `internal/storage/storage.go` (`CleanOrphanPosters`, `protectedPosterPaths`)
  - `internal/storage/candidate_confirmation.go` (`DeleteMovieWithPoster`)
- **Що виправити:**
  1. Ввести helper `cleanPosterKey(path)` (`strings.ToLower(filepath.Clean(path))` на Windows, `filepath.Clean(path)` на інших ОС) і застосувати його в `protectedPosterPaths`, `CleanOrphanPosters` і `DeleteMovieWithPoster`.
  2. У `CleanOrphanPosters:780-783` повертати `0, 0, nil` лише коли `errors.Is(err, os.ErrNotExist)`, інакше повертати `0, 0, err`.
  3. При помилці `os.Remove(fullPath)` (`!errors.Is(err, os.ErrNotExist)`) логувати `slog.Warn("orphan_poster_remove_failed", slog.Any("error", err))`.
  4. Вирівняти legacy-гілку `protectedPosterPaths:820-822` із плоским іменуванням `DownloadPoster` (`/` і `\` → `_`) або зберегти обидві форми ключа.
- **Інваріанти для збереження:**
  - Внутрішні посилання на постери лишаються переносними відносними (`posters/...`).
  - Операції з постерами синхронізовані під `db.posterMu`, тимчасові `.poster-*.tmp` захищені при `db.activeConfirmations != 0`.
- **Верифікація:**
  - `go test -count=1 ./internal/storage`
  - `go test -count=1 -run "TestScanCleanup|TestPortablePaths" .`
  - Нові тести: розбіжність регістру літери диска/імені постера на Windows не видаляє активний постер; помилка доступу `ReadDir` повертає `err != nil`.

---

### Фаза 3 — UI-контракти Wails, HTML-вітрини, Google Sheets, `.env` і GitHub Pages (P1–P2)

#### Крок 9. Контракт подій `scan-started`/`scan-finished` для `RepairMetadata` + `RunScan` та уніфікація `FileLabel`/`FilePath`
- **Знахідки:** `02/H-4`, `02/M-3`, `02/L-2` (п. 2).
- **Цільові файли й символи:**
  - `frontend/src/main.js:262-283,560-563`
  - `app.go` (`GetMovies`, `DeleteMovie`, `FixSelected`, новий `enrichMovieDisplayFields`)
  - `app_confirm.go` (`ConfirmMovieReview`), `app_repair.go` (`RepairMetadata`), `app_ai_fix.go` (`FixIndividual`)
  - `recognition_coordinator.go:205,414`
  - `internal/utils/path_display.go` (`DisplayFileLabel`)
- **Що виправити:**
  1. У `frontend/src/main.js:262-283` не переводити `isScanning = true` і `setStopButtonState('active')` до приходу `scan-started` (лише тимчасово дизейблити кнопку на час `await RunScan()` із розблокуванням у `finally`, якщо `isScanning` лишився `false`).
  2. Додати `a.enrichMovieDisplayFields(m *storage.Movie)` і викликати його в `GetMovies`, `FixIndividual`, `ConfirmMovieReview` та `RepairMetadata` (у `repairedFieldNames` також ігнорувати `file_path` поруч із `file_label`).
  3. У `utils.DisplayFileLabel` замінювати `\` на `/` кросплатформно (`strings.ReplaceAll`), після зняття `source:.../` робити `strings.TrimLeft(cleanPath, "/")` і повертати `""` для порожнього рядка замість `"."`.
  4. У користувацьких рядках `emitProgress`/`logFront` (`recognition_coordinator.go:205,414`, `app.go:296,1445`) використовувати `utils.DisplayFileLabel(fname)` замість сирого `source:<sha256>/...`.
- **Інваріанти для збереження:**
  - Ключі БД (`movies.filename`) та payload події `movie-updated` лишаються незмінними (`WAILS_UI_CONTRACTS.md`).
  - Стабільні DOM IDs і навігація без змін.
- **Верифікація:**
  - `go test -count=1 ./internal/utils`
  - `go test -count=1 -run "TestConfirm|TestRepair|TestManualFix" .`
  - `npm --prefix frontend test`
  - Нові тести: `DisplayFileLabel("") == ""`, `DisplayFileLabel("source:abc/") == ""`, `DisplayFileLabel("/Movie.mkv") == "Movie.mkv"`, `ConfirmMovieReview`/`RepairMetadata` повертають непорожні `FileLabel` і `FilePath`.

#### Крок 10. Надійність HTML-вітрин і Google Sheets (`extractID` + діагностика `catalogExtent`)
- **Знахідки:** `02/M-1`, `02/M-2` (п. 1, п. 3), `02/L-2` (п. 3).
- **Цільові файли й символи:**
  - `internal/web/generator.go:502-504,556,590`
  - `internal/sheets/sheets.go:103-109,144-167,257-271` (`extractID`, `catalogExtent`, `SyncMovies`)
- **Що виправити:**
  1. У `internal/web/generator.go:556` обгорнути читання `localStorage.getItem('viewMode')` у `try { ... } catch (e) {}`.
  2. У `filterAndSort()` (`generator.go:590`) замінити `card.innerText.toLowerCase()` на `(card.textContent || '').toLowerCase()`.
  3. Додати `rel="noopener noreferrer"` до `<a ... target="_blank">` у `generator.go:503`.
  4. У `sheets.extractID` робити `strings.TrimSpace`, парсити через `net/url`, знаходити сегмент після `/d/` (підтримка `/spreadsheets/d/<id>` і `/spreadsheets/u/<n>/d/<id>`) та відсікати query/fragment.
  5. У `sheets.SyncMovies` уточнити діагностику для випадку старого заголовка каталогу (`len(previous.Values[0]) < len(headers)` із збігом префікса `"File"`, `"Title (UA)"`), зберігши захист від перезапису чужих даних.
- **Інваріанти для збереження:**
  - Обов’язкові HTML ID вітрини (`filteredCount`, `filteredNum`, `noResults`) та розділення локальної (`isMobile=false`) і мобільної (`isMobile=true`) вітрин.
  - Заборона перезапису користувацьких даних поза підтвердженою областю каталогу в Google Sheets.
- **Верифікація:**
  - `go test -count=1 ./internal/web ./internal/sheets`
  - Нові тести в `internal/web/generator_test.go` та `internal/sheets/sheets_test.go` (URL з `?usp=sharing`, `#gid=0`, `/u/0/d/<id>/edit`).

#### Крок 11. Безпека `.env` (ізоляція `gsk_`-ключа) і hardening `SyncToGitHub`
- **Знахідки:** `01/M-4`, `01/M-5`.
- **Цільові файли й символи:**
  - `internal/config/config.go:95,134-158` (`Load`)
  - `app_env.go:49` (`SaveEnvConfig`)
  - `app_github.go:41-64,191` (`runPagesGit`, `publishPagesAttempt`)
  - `app_git_log.go:16` (`gitDiagnosticPath`)
- **Що виправити:**
  1. У `config.Load` (`config.go:134-158`): якщо `GROK_API_KEY` починається з `gsk_` і переноситься в `GroqAPIKey`, обнуляти `grokKey`, щоб `Config.GrokAPIKey` не містив Groq-ключ і не надсилав його на `api.x.ai`.
  2. У `SaveEnvConfig` (`app_env.go:49`) після `ReplaceAll(..., "\r\n", "\n")` додати `ReplaceAll(..., "\r", "\n")`.
  3. Узгодити та задокументувати пріоритет `.env` vs системні змінні ОС (або перевести на `godotenv.Overload` з перевіркою всіх тестів `config_test.go`).
  4. У `runPagesGit` (`app_github.go:44-61`): додати `-c commit.gpgsign=false` (або `--no-gpg-sign` у `commit`), додати `GIT_HTTP_EXTRAHEADER`, `GIT_SSL_NO_VERIFY`, `GIT_EXEC_PATH`, `GIT_PROXY_COMMAND` до списку вилучених `GIT_*` змінних.
  5. У `gitDiagnosticPath` (`app_git_log.go:16`) додати маскування UNC-шляхів (`\\\\[^\s"'<>]+`).
- **Інваріанти для збереження:**
  - Редактор `.env` працює тільки з `Config.EnvPath`, перевіряє `revision` і зберігає атомарно.
  - Зберегти `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_NOSYSTEM`, `GIT_ALLOW_PROTOCOL` для ізольованих тестів `app_github_test.go`; публікацію GitHub Pages запускає лише явна дія без автоматичного pull/merge.
- **Верифікація:**
  - `go test -count=1 ./internal/config`
  - `go test -count=1 -run "TestEnv|TestGitHub|TestGitLog|TestPages" .`
  - Нові тести: legacy `GROK_API_KEY=gsk_...` залишає `cfg.GrokAPIKey == ""`; `safeGitDiagnostic` маскує `\\server\share\repo`; `commit` проходить при `commit.gpgsign=true` в ізольованому `GIT_CONFIG_GLOBAL`.

---

### Фаза 4 — Пайплайн розпізнавання, локалізація TMDB і AI-каскад (P1–P2)

#### Крок 12. Виправлення раннього виходу водоспаду TMDB `uk-UA → ru-RU → en-US` і збереження `TitleUA` при `root == nil`
- **Знахідки:** `03/H-3`.
- **Цільові файли й символи:**
  - `internal/tmdb/details.go:248-256,360-368` (`catalogMovieDetails`, `catalogTVDetails`)
  - `internal/tmdb/localization.go:74-118` (`trustedUKDetails`, `selectCatalogLocalization`)
- **Що виправити:**
  1. На ітерації `lang == "uk-UA"` дозволяти ранній `break` лише тоді, коли й назва, і опис мають **однозначне** українське підтвердження (`explicitTitle != ""` або `LocalizationLanguage == LanguageUkrainian` або `originalLanguage == "uk"`, плюс однослівна кирилична назва за однозначно українського опису); якщо хоча б одне поле має `LanguageAmbiguousCyrillic`, спочатку виконати запит `ru-RU` і лише після цього перевіряти `trustedUKDetails` із реальним `titles["ru-RU"]`/`plots["ru-RU"]`.
  2. У `selectCatalogLocalization` (`localization.go:97-102`) дозволити фінальний fallback на `titles["uk-UA"]` і `info.TitleEN` незалежно від `useRootFallback`, щоб ручні маршрути (`root == nil`) не затирали `TitleUA` у `""` при частковому збої `ru-RU`/`en-US`.
- **Інваріанти для збереження:**
  - Ранній вихід зберігається для однозначно українського тексту (0 зайвих GET для `ru-RU`/`en-US`).
  - Незалежний HTTP і context без кешу та `singleflight`; валідні українські назви TMDB захищені від перезапису ШІ.
- **Верифікація:**
  - `go test -count=1 ./internal/tmdb ./internal/utils`
  - `go test -count=1 -run "TestLocalization|TestRepair|TestConfirm" .`
  - Нові тести: багатослівна російська назва без `ы/э/ъ/ё` у відповіді `uk-UA` (напр., `"Остров проклятых"`) довантажує `ru-RU`, не позначається як `SourceUKLocale` і потрапляє на українську локалізацію; `GetDetails` (`root == nil`) за відмови `ru-RU`/`en-US` не обнуляє `TitleUA`.

#### Крок 13. Очищення стримінгових тегів (`AMZN`) і підтримка серій без `SxxExx` у ручних та одиночних потоках
- **Знахідки:** `03/H-2`, `03/H-1`.
- **Цільові файли й символи:**
  - `internal/tmdb/parser.go:91,104` (`ParseFilename`), `internal/tmdb/search.go:824,842-859,884-929` (`reProviderMetadata`, `trimTechnicalReleaseTail`, `generateTitleCandidates`), `internal/tmdb/recognition_recovery.go:15` (`recoveryReleaseTag`)
  - `app_ai_fix.go:197-206` (`fixManualRecognition`), `app.go:1423` (`FixSelected`), `recognition_coordinator.go:282-337,506` (`detectGroupedTV`, `recognizeAIBatch`)
  - `internal/tmdb/file_recognition.go:319-369` (`fileRecognition.recognize`)
- **Що виправити:**
  1. У `ParseFilename` виконувати `normalizeYearLikeTokens` до `trimTechnicalReleaseTail`; дозволити `trimTechnicalReleaseTail` знімати `AMZN` (та інші відомі теги поза `go-ptn`, як `PCOK`, `PMTP`, `MA`), коли токен стоїть безпосередньо перед `reQuality` або `reCodec` і не є першим словом назви без року; додати `AMZN` до `recoveryReleaseTag` і чистити його в `generateTitleCandidates` за наявності технічних маркерів.
  2. У `fixManualRecognition` (`app_ai_fix.go:197`) та `FixSelected` (`app.go:1423` / `recognition_coordinator.go:506`) збирати основні відеофайли батьківської підпапки (якщо файл не в корені джерела) і застосовувати `detectGroupedTV` так само, як у `runTMDBScan`.
  3. У `fileRecognition.recognize` для одиночного файла без року в змістовній підпапці поза коренем джерела, коли `CleanTitle` має вигляд `<ParentTitle> <1..3 цифри>` і файл містить технічні маркери релізу (`reQuality`/`reCodec`), дозволити opposite-type запит `/3/search/tv` за `parent` та прийняття точного TV-збігу з обов’язковим `NeedsReview = true` (`ReviewReason = "weak_episode_number"`).
- **Інваріанти для збереження:**
  - Справжні назви на кшталт `"AMZN"` і `"The AMZN Story"` (`TestProviderMetadataCandidates`) лишаються незмінними.
  - Фільми з цифрами в назві (`Superkopy.80.2026.mkv`, цифрові назви Stage 2.6) не перетворюються хибно на TV.
  - Лише типізовані `/search/movie` і `/search/tv`, межа кореня джерела (`isScanRootParent`) збережена.
- **Верифікація:**
  - `go test -count=1 ./internal/tmdb`
  - `go test -count=1 -run "TestDetectGroupedTV|TestScanInventoryGroupsEpisodes|TestManualFix|TestRecognition" .`
  - Нові регресійні тести: `"Dom.Sevidzhej.S01.AMZN.WEB-DLRip.mkv"` (без `"АМЗН"` у запитах), `"Скарпетта/Скарпетта 8.WEB-DLRip.mkv"` (авто та `FixIndividual`).

#### Крок 14. Узгодження `ReasoningEffort` Grok, бюджету резерву (Groq/Grok), `cleanJSON` і політики `quotaLocked`
- **Знахідки:** `03/H-4`, `03/M-1`, `03/M-2`, `01/M-2`.
- **Цільові файли й символи:**
  - `app_models.go:166-178` (`GetGrokModelCatalog`), `internal/ai/grok.go:62-71` (`callGrokModel`)
  - `internal/ai/recognition.go:38-48,187,234-238` (`recognitionPrompt`, `recognitionAttempts.run`)
  - `internal/ai/gemini.go:22-34,251-256,278-323,404-431,479-485,521-530` (`isQuotaExhaustedError`, `isRecognitionQuotaError`, `makeRequest`, `cleanJSON`, `translateBulkPrompt`, `translateWithModel`, `grokTranslateFallback`)
  - `internal/ai/groq.go:126-138` (`groqTranslateFallback`)
  - `app.go:1402` (`FixSelected`), `app_ai_fix.go:100` (`FixIndividual`), `app_repair.go:40` (`RepairMetadata`)
- **Що виправити:**
  1. У `GetGrokModelCatalog` допускати моделі з `"none"` або `"low"` (не виключати `grok-3-mini`), а в `callGrokModel` узгодити `ReasoningEffort` (`"low"` для `grok-3-mini*`, `"none"` для моделей із підтримкою `"none"`).
  2. У `internal/ai/recognition.go:234-238` прибрати `context.WithTimeout(ctx, 15*time.Second)`, залишивши дедлайн пачки (`BatchTimeout = 60s`) і штатний `withModelBudget` (`30s` із `errProviderTimeout`).
  3. Додати в `recognitionPrompt` вимогу raw JSON без markdown; у `cleanJSON` обробляти `</think>`, шукати code fence та на fast path при `!json.Valid([]byte(s))` обрізати хвіст за `LastIndexByte`; у `translateWithModel` перевіряти `Content != nil && len(Parts) > 0`; у локалізації продовжувати каскад до наступної моделі, якщо для непорожнього батчу отримано `0` елементів (`[]`).
  4. Уніфікувати детекцію квоти Gemini через `errors.As(err, &apiErr) && apiErr.Code == http.StatusTooManyRequests` + текстові маркери; у `translateBulkPrompt` робити `break` одразу після встановлення `quotaLocked`, якщо `c.reserveProvider() != "none"`; викликати `a.aiClient.ResetQuotaLock()` також на початку `FixSelected`, `FixIndividual` і `RepairMetadata`.
- **Інваріанти для збереження:**
  - Послідовні пачки AI (`10` розпізнавання / `20` локалізація), лімітери Gemini `15 RPM (burst=1)` і Groq/Grok `30 RPM (burst=1)`, snapshot моделей на операцію.
  - Збереження контрактів `recognition-v2.2` і `BudgetReason`.
- **Верифікація:**
  - `go test -count=1 ./internal/ai`
  - `go test -count=1 -run "Test.*RecognitionBudget|Test.*Groq|Test.*Localization|Test.*Repair|Test.*ManualFix" .`
  - Нові тести: `GetGrokModelCatalog` зберігає `grok-3-mini`; резерв у `RecognizeBulk` має бюджет `>15s` без Gemini; `cleanJSON` на преамбулі `<think>[2xUkr]</think>` перед markdown JSON-блоком та на `[...] trailing text`; `translateBulkPrompt` переходить на резерв після першої 429-помилки.

#### Крок 15. Резерв `ensureTitleEvidence` для нових AI `propose` і `preferredType` у ручному IMDb `/find`
- **Знахідки:** `03/M-3` (п. 1), `03/L-2` (п. 1).
- **Цільові файли й символи:**
  - `internal/tmdb/recognition_ai.go:343` (`verifyProposals`)
  - `internal/tmdb/client.go:276-305` (`tryFindByIMDB`, `FetchByIMDB`), `app.go:1578-1595` (`updateMovieHint`)
- **Що виправити:**
  1. У `verifyProposals` (`internal/tmdb/recognition_ai.go:343`) прибрати `reused &&`, щоб нові кандидати AI `propose` при невалідних або відсутніх вбудованих секціях мали по одному standalone-резерву `alternative_titles`/`translations` відповідно до `RECOGNITION.md:15`.
  2. Передавати опційний `preferredType` у `tryFindByIMDB` для ручного маршруту `updateMovieHint` (зберігаючи зворотну сумісність `FetchByIMDB` або через новий внутрішній метод `FetchByIMDBWithType`), щоб при подвійному результаті `movie` + `tv` у TMDB `/find` враховувався вибраний користувачем тип.
- **Інваріанти для збереження:**
  - `ensureTitleEvidence` не виконує зайвих запитів, якщо вбудована секція має статус `titleSectionValid`.
  - Явний IMDb-хінт ніколи не запускає AI-розпізнавання при промаху чи помилці (`AGENTS.md`).
- **Верифікація:**
  - `go test -count=1 ./internal/tmdb`
  - `go test -count=1 -run "TestR10|TestUpdateMovie|TestManualFix" .`
  - Нові тести: новий кандидат `propose` із невалідним вбудованим `translations` успішно підвантажує standalone-секцію; ручний IMDb-хінт із `mediaType="tv"` обирає `TvResults[0]` за наявності `MovieResults[0]`.

---

### Фаза 5 — Hardening legacy Grok, звільнення ресурсів, мертвий код і гігієна (P3)

#### Крок 16. Hardening `internal/ai/grok.go`, закриття idle HTTP-з’єднань, прибирання мертвого коду й гігієна репозиторію
- **Знахідки:** `01/L-2`, `01/L-3` (п. 2), `03/L-2` (п. 2), `03/L-1`, `01/L-1`.
- **Цільові файли й символи:**
  - `internal/ai/grok.go:53-125` (`callGrokModel`), `internal/ai/gemini.go:195` (`Close`), `app.go:201-206` (`shutdown`)
  - `internal/tmdb/models.go:98-122`, `internal/tmdb/search.go:600-602`, `app.go:1617-1624` (`updateMovieHint`)
  - Гігієна (окремою правкою): `pack.ps1`, `pack_txt.ps1`, `.vscode/settings.json`, `docs/reports/independent-audit/AUDIT.md`, `docs/reports/pre-release-audit/testdata/pass1/zz_pass1_audit_test.go`, `docs/reports/pre-release-audit/testdata/pass3/zz_pass3_audit_test.go`
- **Що виправити:**
  1. У `callGrokModel`: перенести перевірку `c.cfg.GrokAPIKey == ""` вище за `c.grokLimiter.Wait(ctx)`; додати `User-Agent: MovieList/<version>`; обмежити читання через `io.LimitReader` (`64<<10` для помилки, `4<<20` для JSON) і класифікувати HTTP-помилки без повернення сирого `apiErr.Error.Message`.
  2. Реалізувати `ai.Client.Close()` (`CloseIdleConnections()` для `grokHTTPClient`/`groqHTTPClient`) і викликати `a.aiClient.Close()` + `a.aiModelsHTTPClient.CloseIdleConnections()` у `app.shutdown()`.
  3. Видалити 16 невикористовуваних констант `Score*`/`SearchThreshold*`/`IdentityTieWindow` з `internal/tmdb/models.go` та недосяжну гілку `ReviewVerificationThreshold` у `search.go:600-602`; у `app.go:1617-1624` виводити повідомлення про пропуск Gemini лише коли `!movieNeedsLocalization(ctx, *existing)` після `applyTMDBToMovie`.
  4. Окремою гігієнічною правкою перевести 4 CRLF-файли на LF і відформатувати 2 архівні фікстури через `gofmt -w`.
- **Інваріанти для збереження:**
  - Зберегти зовнішні контракти `SearchExactTitle` та `UpdateMovie` (усі робочі тести лишаються зеленими).
  - Не повертати й не логувати сирі тексти помилок xAI.
- **Верифікація:**
  - `go test -count=1 ./...`
  - `go vet ./...`
  - `npm --prefix frontend test`
  - `gofmt -l .` (0 файлів)

---

## 4. Фінальний прогін верифікації після виконання плану

Після завершення всіх вибраних кроків виконати повний офлайн-набір перевірок (без live API, реальної БД чи публікації):

```powershell
go vet ./...
go test -count=1 ./...
npm --prefix frontend test
gofmt -l .
git status -s
```

За погодженням користувача після офлайн-перевірок виконати:
- чисту збірку `.\build.ps1 -clean` (з перевіркою нового guard у `build.ps1`);
- ручні приймальні сценарії за [DESIGN_CHECKLIST.md](../../../DESIGN_CHECKLIST.md) (у тому числі сценарій повторного сканування серіалів, закриття під час warmup/сканування, перетин `RepairMetadata` + «Сканувати» та перевірку локальної/мобільної вітрин).
