# Аудит, частина 1 — Harness, збірка, життєвий цикл і конкурентність (MovieList App)

- **Дата аудиту:** 2026-12-11
- **Репозиторій / HEAD:** `main` @ `280122f77320fc22b2e81dfeea45e39f43e16205` (MovieList `3.1.1`)
- **Стан робочого дерева на початку:** чисте (жодних змін до файлів застосунку не вносилося; аудит строго read-only)
- **Оточення:** Windows amd64, `go1.27.1`, `wails` CLI `v2.16.0` (зібраний `go1.27.1`, `golang.org/x/tools v0.47.0`, `CGO_ENABLED=0`), Node `v24.19.0`, npm `11.17.0`
- **Межі аудиту:** лише harness/збірка, конфігурація `.env` і `SyncToGitHub`, життєвий цикл (startup/shutdown/WebView2), контексти й інваріанти конкурентності.

---

## 1. Виконані перевірки та межі доказів

| Перевірка | Результат | Примітки |
| --- | --- | --- |
| `go vet ./...` | **PASS** | 0 попереджень |
| `go test -count=1 ./...` | **PASS** | Усі 10 пакетів зелені (root `135.1s`, `internal/*` `< 6s`); `MOVIELIST_LIVE_*` не задавалися |
| `go mod verify` | **PASS** | `all modules verified` |
| `npm --prefix frontend test` | **PASS** | 10/10 наборів, включно з `scripts/sync-version.test.mjs` |
| `gofmt -l .` | **2 зауваження** | Лише архівні фікстури у `docs/reports/pre-release-audit/testdata/` (весь робочий код — чисто) |
| UTF-8 / BOM / LF перевірка | **4 CRLF** | 0 невалідного UTF-8, 0 BOM; 4 файли з CRLF (`pack.ps1`, `pack_txt.ps1`, `.vscode/settings.json`, `docs/reports/independent-audit/AUDIT.md`) |
| `go test -race ./...` | **SKIP (недоступно)** | `CGO_ENABLED=0`, C-компілятор (`gcc`) відсутній — data races перевірялися статично |
| Live API / реальна БД / запуск EXE | **Не виконувалося** | За умовами read-only аудиту та `AGENTS.md` |

---

## 2. Знахідки (за критичністю)

### Critical

#### C-1. `wails build -clean` на Go 1.27.1 + Wails CLI v2.12.0 падає з `internal error: package "embed" without types was imported from "movielist-app/internal/version"`

- **Локація / символи:** `go.mod:3,9`, `internal/version/version.go:5,9`, `build/icon.go:3,5`, `main.go:4,18`, `build.ps1:54`; у кеші модулів Wails: `wails/v2@v2.12.0/pkg/commands/build/build.go:164-193` (`CreateEmbedDirectories`), `wails/v2@v2.12.0/internal/staticanalysis/staticanalysis.go:29-32` (`GetEmbedDetails`), `golang.org/x/tools@v0.30.0/internal/pkgbits/version.go:14-32`, `golang.org/x/tools@v0.30.0/go/packages/packages.go:1080,1229-1232`.
- **Першопричина (підтверджено кодом Wails та `x/tools`):**
  1. Під час `wails build -clean` CLI викликає `CreateEmbedDirectories()` -> `staticanalysis.GetEmbedDetails(path)` (`staticanalysis.go:29-32`), яка запускає:
     ```go
     // Wails requests full type checking even though GetEmbedDetailsForFile only reads //go:embed comments.
     pkgs, err := packages.Load(&packages.Config{
         Mode: packages.NeedName | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedCompiledGoFiles,
         Dir:  absPath,
     }, "./...")
     ```
  2. `wails/v2@v2.12.0` (`go.mod:46`) зафіксований на `golang.org/x/tools v0.30.0`, де декодер unified IR (`internal/pkgbits/version.go:14-32`) підтримує версії експортних даних лише до **`V2` (`numVersions = 3`)**. Натомість компілятор **Go 1.27.1** генерує експортні дані формату **`V4`** (підтримка `V3`/`V4` додана в `golang.org/x/tools v0.47.0`, на який перейшов `wails/v2@v2.16.0`).
  3. Коли `packages.Load` запускає `go list` через активний Go 1.27.1 і намагається завантажити стандартний пакет `"embed"` (який імпортують `internal/version/version.go:5`, `build/icon.go:3`, `main.go:4`) через `loadFromExportData(lpkg)` (`packages.go:1080`), декодування падає, залишаючи `ipkg.Types` незавершеним (`!ipkg.Types.Complete()`). Під час type-checking `movielist-app/internal/version` замикання `importer` (`packages.go:1229-1232`) аварійно завершує процес:
     ```go
     log.Fatalf("internal error: package %q without types was imported from %q", path, lpkg)
     ```
  4. **Поточний стан у `HEAD` (`280122f`):** `go.mod` вже оновлено до `github.com/wailsapp/wails/v2 v2.16.0` (коміт `986403c`), а локальний `wails.exe` (`<GOPATH>\bin\wails.exe`) перезібрано з `go1.27.1` і `v2.16.0` (`x/tools v0.47.0`). Проте **`build.ps1` не перевіряє відповідність версії встановленого `wails` CLI та його компілятора до `go.mod`**, тому будь-який старий `wails.exe` (`v2.12.0` або зібраний старішим Go) миттєво відтворює цю аварію.
  5. **Додаткова крихкість `//go:embed VERSION`:** `CreateEmbedDirectories` (`build.go:177`) вважає кожен embed-шлях без розширення (`filepath.Ext(fullPath) == ""`) каталогом і створює в ньому `gitkeep`, якщо файл відсутній. Наявність `internal/version/VERSION` зараз маскує цю евристику.
- **Вплив:** Повна неможливість виконати `wails build -clean` (або `.\build.ps1`) у середовищах із розсинхронізованим `wails` CLI та Go 1.27.1.
- **Мінімальне цільове виправлення (згідно з `AGENTS.md` і `movielist-build`):**
  - Не знижувати Go в `go.mod` і не мігрувати на Wails v3; залишити `wails/v2 v2.16.0` та Go `1.27.1`.
  - У `build.ps1` перед викликом `& wails` додати перевірку `go version -m (Get-Command wails).Source`: звірити версію модуля `github.com/wailsapp/wails/v2` у `wails.exe` із версією в `go.mod` та версію Go CLI з активним `go version`, виводячи точну команду `go install github.com/wailsapp/wails/v2/cmd/wails@<version>` при розбіжності.

---

#### C-2. Асинхронний `OnStartup` гониться з RPC фронтенду та `OnShutdown`, а Wails v2 ніколи не скасовує `a.ctx` при завершенні

- **Локація / символи:** `app.go:136-162` (`App.startup`), `app.go:176-207` (`App.shutdown`), `app.go:239-277` (`GetMovies`, `GetStats`), `app_ai_fix.go:77-93` (`beginScanOperation`), `app_env.go:31-45`, `app_folders.go:33-43,150-161`, `app_repair.go:28`, `frontend/src/main.js:1604-1618`; Wails v2.16.0 `internal/frontend/desktop/windows/frontend.go:184,228-232,614`, `internal/app/app_production.go:17-25,31`, `internal/app/app_dev.go:31-39,45`.
- **Першопричина (підтверджено кодом застосунку та Wails v2.16.0):**
  1. У Wails Windows frontend (`frontend.go:184,614`) `f.setupChromium()` викликає `chromium.Navigate(f.startURL.String())` **до** запуску `OnStartup`. Сама функція `app.startup(f.ctx)` запускається **у фоновій горутині** (`frontend.go:228-232`):
     ```go
     go func() {
         if f.frontendOptions.OnStartup != nil {
             f.frontendOptions.OnStartup(f.ctx)
         }
     }()
     ```
  2. `app.startup` послідовно присвоює `a.ctx`, відкриває `a.db`, виконує `InitSchema`, відновлює `a.cfg` (`restoreMediaFolder`, `restoreExcludedFolders`, `restoreScanFolders` — без `a.scanMutex`), створює `a.tmdbClient`/`a.aiClient` і запускає `auditDuplicateMovieIdentities(ctx)`. Жодного бар’єра готовності або трекінгу `startup` у `a.wg` немає.
  3. Водночас `frontend/src/main.js:1604-1618` викликає `GetStats()` і `GetMovies()` як по `wails:ready`, так і через `setTimeout(..., 500)`. Якщо IPC або `app.shutdown` виконуються до завершення `startup`:
     - `a.ctx` ще `nil` (`beginScanOperation` на `app_ai_fix.go:80`, `GetEnvConfig` на `app_env.go:34`, `SetScanFolders` на `app_folders.go:41` викликають `a.ctx.Err()` -> nil-pointer panic);
     - `a.db` ще `nil` або `InitSchema` ще триває (`GetMovies`/`GetStats` -> panic або помилка схеми);
     - `shutdown()` може виконати `a.db.Close()` паралельно з `auditDuplicateMovieIdentities` або побачити `a.db == nil` до `storage.New`, залишивши відкритий дескриптор БД.
  4. **Фундаментальна невідповідність щодо `a.ctx`:** у Wails v2 `app_production.go:31` і `app_dev.go:45` створюють `ctx := context.Background()` і додають до нього лише `context.WithValue(...)` — **Wails ніколи не обгортає `a.ctx` у `context.WithCancel` і не скасовує його в `shutdown`**. Усі перевірки `a.ctx.Err() != nil` (`app.go:250`, `app_ai_fix.go:80`, `app_env.go:34,43,80`, `app_folders.go:41,159`, `app_repair.go:28`) у production/dev завжди повертають `nil`.
- **Вплив:** Гонка на старті (порожній/зламаний UI або panic в IPC-диспетчері, через що користувач закриває вікно без сканування); гонка `startup` vs `shutdown`; неможливість скасувати операції, прив’язані до `a.ctx`, під час закриття застосунку.
- **Мінімальне цільове виправлення:**
  - Додати в `App` власний lifecycle-контекст `lifecycleCtx, lifecycleCancel := context.WithCancel(ctx)` (похідний від Wails `ctx`, щоб зберегти Wails-значення для `EventsEmit`/`OpenDirectoryDialog`, але скасовний у `shutdown()` до `a.wg.Wait()`).
  - Ініціалізувати `a.db`, `a.tmdbClient`, `a.aiClient` та `restore*` синхронно (або блокувати/захищати старт через `startupDone chan struct{}` і `a.wg.Add(1)` до запуску `wails.Run` / на початку `startup`), тримаючи `a.scanMutex` при оновленні `a.cfg`.
  - Зберегти інваріант `AGENTS.md`: `STOP` (`StopScan`) скасовує лише `scanCancel`, а `warmup` і `finalizeScan` використовують `lifecycleCtx` (переживають `STOP`, але скасовуються при `shutdown()`).

---

### High

#### H-1. Повторні події `app_closed` з інтервалом ~15 с до `[WebView2] Environment created successfully` та передчасне закриття сесій без сканування

- **Локація / символи:** `main.go:21-76`, `app.go:136-207`, `internal/utils/logger.go:62-63,75,188-200,248-258`, `frontend/src/main.js:288-291`; Wails v2.16.0 `cmd/wails/internal/dev/dev.go:95-130`, `pkg/commands/bindings/bindings.go:30-107`, `internal/app/app_bindings.go:19-73`, `go-webview2@v1.0.23/pkg/edge/chromium.go:161-213,308-328`.
- **Першопричина (підтверджено кодом і логами):**
  1. **Двічі запущений `main()` у `-tags bindings` за ~15 с до старту WebView2:**
     - У `wails dev` (`dev.go:95-130`) Wails викликає `build.Build` двічі до запуску самого застосунку: спершу для фронтенду + `GenerateBindings` (`dev.go:97`), потім запускає Vite dev server (5–15 с очікування, `dev.go:107`), і в `restartApp` (`dev.go:129`) викликає `build.Build` + `GenerateBindings` вдруге.
     - Кожен `GenerateBindings` (`bindings.go:37-97`) компілює проєкт із `-tags bindings` у `%TEMP%\wailsbindings.exe` і **виконує `main()`**. `wails.Run` потрапляє в `app_bindings.go:19-73`, генерує `frontend/wailsjs` і повертає `nil` без WebView2, `OnStartup` і `OnShutdown`.
     - Історично (до перенесення `slog.Info("app_closed")` із `CloseLogger()` до `App.shutdown()`, див. `logger.go:248`) кожен вихід `wailsbindings.exe` (або звичайного `go build` без тегів) записував у лог `app_closed` без `app_started` — даючи серію `app_closed` з інтервалом ~15 с **до** того, як реальний dev-бінарник доходив до `chromium.go:318` (`log.Printf("[WebView2] Environment created successfully\n")`).
     - **Що лишилося невиправленим у `HEAD`:** `main.go` досі не відокремлений від `-tags bindings`. Кожен `wails build`/`wails dev` виконує `main.go:22-51` всередині `%TEMP%\wailsbindings.exe` (`devMode = false`), створюючи/дописуючи `%TEMP%\logs\app.jsonl`, запускаючи горутину `periodicSync`, і намагаючись розпарсити `%TEMP%\.env` (пошкоджений `%TEMP%\.env` зламає збірку!).
  2. **Чому реальні сесії закриваються передчасно без сканування:**
     - **Немає `SingleInstanceLock` (`main.go:53-69`):** повторний запуск `movielist-app.exe` відкриває другий процес на тому самому WebView2 `UserDataFolder` (`%AppData%\movielist-app.exe`, `chromium.go:175`), `movies.db` і `logs/app.jsonl`. Конфлікт профілю WebView2 або закриття дубліката вікна записує коротку сесію `app_started` -> `app_closed` без сканування.
     - **Немає `OnBeforeClose` (`main.go:53-69`):** закриття вікна (Alt+F4, системний хрестик або `#btn-close` на `frontend/src/main.js:288-291`) миттєво шле `WM_QUIT` і переводить у `shutdown()` навіть під час старту або активного сканування.
     - **Вразливе вікно у `chromium.Embed()` (`chromium.go:195-211`):** під час очікування WebView2 працює внутрішній Win32 message loop до прив’язки `OnClose`/`OnStartup`; отримання `WM_QUIT` до завершення ініціалізації (`e.inited == 0`) виводить із циклу з `e.webview == nil`, викликаючи nil-panic у `e.Init(...)`.
     - **Втрата WebView2-діагностики у `standardLogBridge` (`internal/utils/logger.go:188-200`):** `go-webview2` пише і успіх (`[WebView2] Environment created successfully`), і помилки ініціалізації (`[WebView2] Environment creation failed...`, `chromium.go:311`) через стандартний `log.Printf`, який `standardLogBridge` глушить у `DEBUG "standard_log_omitted"` (підтверджено в `logs/app.jsonl:3`). У режимі `LOG_LEVEL=info` помилки WebView2 повністю невидимі в журналі.
- **Вплив:** Засмічення `%TEMP%\logs\app.jsonl` і ризик падіння збірки від `%TEMP%\.env`; раптові короткі сесії без сканування при подвійному запуску або ранньому закритті; сліпа зона діагностики WebView2 у `app.jsonl`.
- **Мінімальне цільове виправлення:**
  - Додати `main_bindings.go` (`//go:build bindings`) для мінімального `wails.Run` без `InitLogger`/`config.Load`, а основний `main.go` позначити `//go:build !bindings`.
  - Додати `SingleInstanceLock` у `options.App` (`main.go:53-69`) із підняттям активного вікна у `OnSecondInstanceLaunch`.
  - У `standardLogBridge` (`internal/utils/logger.go:188-200`) окремо класифікувати `[WebView2] Environment creation failed` як `slog.Error("webview2_environment_failed")` (без сирих шляхів/повідомлень) та `[WebView2] Environment created successfully` як `slog.Debug("webview2_environment_ready")`.

---

#### H-2. Warmup моделей ШІ (`ai_models_warmup_failed`): історичний `context canceled` після швидкого скану, але чинні дефекти — нескасовний `a.ctx` блокує `shutdown()` до 15 с, а `fetchAIModels` ігнорує переданий `ctx`

- **Локація / символи:** `app.go:96` (`aiModelsHTTPClient`), `app.go:512-558` (`GetAIModelCatalog`), `app.go:576-625` (`fetchAIModels`), `app.go:745-756` (`RunScan` warmup goroutine).
- **Першопричина:**
  1. **Походження `ai_models_warmup_failed` з `context canceled` після швидких дискових сканів:** до коміту `bb02619` горутина warmup у `RunScan` викликала `a.fetchAIModels(scanCtx)`. Коли дисковий скан завершувався за мілісекунди (0 нових файлів), `defer end()` у `RunScan` миттєво скасовував `scanCtx`, перериваючи фоновий HTTP-запит каталогу Gemini з `context canceled`. У `bb02619`/`d0ee4c7` це переведено на `warmupCtx := utils.WithOperation(a.ctx, "gemini_model_warmup")` (`app.go:752`).
  2. **Три дефекти, що залишаються в `HEAD` (`280122f`):**
     - **Блокування `shutdown()` на 10–15 с:** warmup зареєстрований у `a.wg.Add(1)` (`app.go:747`), але працює на `a.ctx`, який Wails ніколи не скасовує (див. C-2). Якщо користувач закриває програму одразу після натискання «Сканувати» при повільній/недоступній мережі, `a.wg.Wait()` у `shutdown()` (`app.go:200`) зависає до таймауту HTTP/контексту (`10–15 с`).
     - **`fetchAIModels(ctx)` ігнорує `ctx` при виклику `GetAIModelCatalog()`:** рядок `app.go:595` викликає `a.GetAIModelCatalog()` без параметрів; усередині `modelsGroup.Do("gemini_catalog", ...)` (`app.go:517-522`) створюється новий контекст від `a.ctx` з `operation="gemini_model_catalog"`. Переданий `warmupCtx` (його скасування, дедлайн і `operation="gemini_model_warmup"`) втрачається на мережевому рівні.
     - **Невідповідність таймаутів і «мертвий» кеш для `aiClient`:** `a.aiModelsHTTPClient` має `Timeout: 10s` (`app.go:96`), що коротше за `context.WithTimeout(..., 15*time.Second)` (`app.go:522`). Крім того, коментар `app.go:745` стверджує, що warmup прогріває список для `aiClient`, але `fetchAIModels` записує лише `a.aiModelsCache` (`app.go:622`) і не викликає `a.aiClient.SetModels(...)` — а `RunScan` уже зафіксував моделі через `a.modelContext` до старту warmup (єдиний побічний ефект для `aiClient` — `RefreshModelAvailability()` на `app.go:550`).
- **Вплив:** Зависання закриття вікна на 10–15 с при мережевому таймауті warmup; втрата `operation` у трейсінгу warmup; неможливість скасувати `fetchAIModels(ctx)` через його аргумент `ctx`.
- **Мінімальне цільове виправлення:**
  - Базувати `GetAIModelCatalog` і warmup на скасовному в `shutdown()` контексті `a.lifecycleCtx` (не `scanCtx`, щоб зберегти інваріант переживання `STOP`), передаючи `ctx` у внутрішній `getAIModelCatalog(ctx)` (із `singleflight` та узгодженим таймаутом 15 с).
  - Уточнити коментар у `app.go:745` щодо фактичної ролі warmup (`RefreshModelAvailability` + `discoveredAIModels`/`aiModelsCache`).

---

#### H-3. Незахищені від `shutdown()` та `App.wg` експортовані методи (`SyncToCloud`, `UpdateMovie`, `SearchTMDBVariants`, `ConfirmMovieReview`, `DeleteMovie`, каталоги ШІ)

- **Локація / символи:** `app.go:176-207` (`shutdown`), `app.go:283-298` (`DeleteMovie`), `app.go:406-459` (`OpenShowcase`, `SyncToCloud`), `app.go:512-558` (`GetAIModelCatalog`), `app.go:959-1116` (`SearchTMDBVariants`), `app.go:1378-1390` (`GetTMDBCandidateDetails`), `app.go:1512-1528` (`UpdateMovie`), `app_confirm.go:18-52` (`ConfirmMovieReview`), `app_models.go:101-199` (`GetGrokModelCatalog`), `app_groq_models.go:30-107` (`GetGroqModelCatalog`).
- **Першопричина:** `shutdown()` (`app.go:176-207`) закриває прийом і скасовує лише 4 маршрути: `confirm`, `repair`, `githubSync`, `scan`. Решта експортованих Wails-методів:
  - не додають себе в `a.wg`;
  - не перевіряють прапорець закриття;
  - використовують нескасовний `a.ctx` (зокрема `SyncToCloud`, який виконує до 3×3 retry-циклів у `internal/sheets/sheets.go:67,93,131,211-229`, та `UpdateMovie`, який виконує TMDB + `processTranslationQueue`).
- **Вплив:** При закритті вікна під час `SyncToCloud`, `UpdateMovie` або редакторського запиту `shutdown()` миттєво викликає `a.tmdbClient.Close()` і `a.db.Close()`, залишаючи активні горутини з помилками `sql: database is closed` або незавершеними зовнішніми запитами.
- **Мінімальне цільове виправлення:** Ввести єдиний метод реєстрації коротких/мережевих операцій у `a.wg` під спільним `closing`-прапорцем із похідним контекстом від `a.lifecycleCtx` (який скасовується в `shutdown()` до `a.wg.Wait()`).

---

#### H-4. Data race на полях `a.cfg` між мутаторами папок/виключень та конкурентними читачами без `a.scanMutex`

- **Локація / символи:** запис під `a.scanMutex`: `app_folders.go:112-114` (`SetScanFolders`), `app_folders.go:187` (`SetExcludedFolders`), `app.go:367-368` (`setMediaFolder`); запис без м’ютекса: `app.go:154-156` (`startup`); читання без м’ютекса: `app_github.go:77` (`syncToGitHub`: `cfg := *a.cfg`), `app.go:992` (`SearchTMDBVariants`), `app.go:1639` (`updateMovieHint`, викликається з `UpdateMovie` без `isScanning`).
- **Першопричина:** `GetMovies()` (`app.go:247-257`) коректно бере `a.scanMutex` перед `a.cfg.ResolveMediaPath(...)`, однак `syncToGitHub`, `SearchTMDBVariants`, `UpdateMovie` (`updateMovieHint`) і `startup` звертаються до тих самих полів `a.cfg` (`MediaFolderPath`, `MediaFolders`, `MediaSources`, `ExcludeFolders`) без синхронізації.
- **Вплив:** Невизначена поведінка / data race (пошкодження slice header або panic) при одночасній зміні папок сканування під час `SyncToGitHub`, пошуку варіантів або `UpdateMovie`. Стандартний прогін тестів цього не ловить через `CGO_ENABLED=0`.
- **Мінімальне цільове виправлення:** Захистити копіювання `*a.cfg` у `syncToGitHub` та виклики `a.cfg.ResolveMediaPath` у `SearchTMDBVariants`/`updateMovieHint` (а також `restore*` у `startup`) за допомогою `a.scanMutex` (або окремого `cfgMu sync.RWMutex`).

---

### Medium

#### M-1. `os.Exit(1)` обходить `defer utils.CloseLogger()`, `safeLogAttr` вирізає `panic`/`stack`, а `CloseLogger()` не чекає горутину `periodicSync`

- **Локація / символи:** `main.go:29,32-41,46,74`, `app.go:147,152`, `recognition_coordinator.go:183-186`, `internal/utils/logger.go:36-37,62-63,98-99,234-258`.
- **Першопричина:**
  1. У `main.go:39,46,74` та `app.go:147,152` викликається `os.Exit(1)`, що скасовує виконання `defer utils.CloseLogger()` (`main.go:29`), залишаючи файл без фінального `Sync()`/`Close()`.
  2. У `internal/utils/logger.go:98-99`:
     ```go
     case "url", "stack", "panic", "entry", "body", "response", "prompt":
         return slog.Attr{}
     ```
     Це повністю прибирає поля `"panic"` і `"stack"` із записів `unhandled_panic` (`main.go:35-38`), `panic_in_goroutine` (`recognition_coordinator.go:183-186`) та `log_front_emit_panic` (`app.go:217`).
  3. У `CloseLogger()` (`logger.go:249-258`) закриття `syncStop` не чекає завершення горутини `periodicSync` (`logger.go:234-245`), а одразу викликає `logFile.Sync()` і `logFile.Close()` (не обнуляючи `logFile`), створюючи гонку з `f.Sync()` (`logger.go:240`).
- **Вплив:** Порожні записи про паніки в `app.jsonl` (неможливо діагностувати крах); потенційна втрата останніх записів при фатальному виході; гонка закриття дескриптора логу.
- **Мінімальне цільове виправлення:**
  - Винести тіло `main()` у `run() int`, щоб `defer utils.CloseLogger()` завжди виконувався перед `os.Exit(code)`, і викликати `utils.CloseLogger()` перед `os.Exit(1)` у `startup` (або повертати помилку).
  - Додати `syncDone chan struct{}` і `sync.Mutex` у `logger.go`, щоб `CloseLogger()` дочекався `<-syncDone` перед `logFile.Close()` і обнулив `logFile`.
  - Для панік логувати санітизований тип/помилку та функції стеку без абсолютних шляхів і секретів (через `safeLogText`), замість повного видалення атрибутів.

---

#### M-2. `quotaLocked` скидається лише на старті `RunScan()`, залишаючи ручні AI-операції заблокованими до наступного повного скану

- **Локація / символи:** `app.go:765` (`RunScan`), `app.go:1394-1497` (`FixSelected`), `app.go:1512-1528` (`UpdateMovie`), `app_ai_fix.go:95-185` (`FixIndividual`), `app_repair.go:25-156` (`RepairMetadata`), `internal/ai/gemini.go:41,199-203,251-255,404-431`, `internal/ai/recognition.go:97,182,187`.
- **Першопричина:** `a.aiClient.ResetQuotaLock()` викликається виключно в `RunScan()` (`app.go:765`). Якщо під час скану або редагування спрацювало тимчасове вичерпання квоти Gemini (`quotaLocked = true`), усі подальші `FixSelected`, `FixIndividual`, `UpdateMovie`, `ConfirmTMDBCandidate` і `RepairMetadata` назавжди пропускають Gemini (переходячи на fallback або падаючи без нього), доки користувач не запустить `RunScan()` або не перезапустить програму. Крім того, паралельний `RunScan()` може скинути `quotaLocked` у момент, коли фонова локалізація `ConfirmTMDBCandidate` ще використовує спільний `a.aiClient`. Також `translateBulkPrompt` (`gemini.go:424-426`) після встановлення `quotaLocked` продовжує цикл по решті Gemini-моделей (задокументовано в `STORAGE_LIFECYCLE.md:43`, але асиметрично щодо `recognition.go:187`, де цикл зупиняється за наявності резервного провайдера).
- **Вплив:** Тривалий обхід Gemini у ручних операціях після відновлення квоти.
- **Мінімальне цільове виправлення:** Викликати `a.aiClient.ResetQuotaLock()` також на початку `FixSelected`, `FixIndividual` і `RepairMetadata` (усі вони вже взаємовиключні з `RunScan` через `a.isScanning`), або додати часовий TTL для `quotaLocked`.

---

#### M-3. SQLite DSN у `storage.New` не містить `_synchronous=NORMAL` і `_foreign_keys=1`

- **Локація / символи:** `internal/storage/storage.go:124-156` (`New`), `internal/storage/storage.go:212-227` (`InitSchema`); `modernc.org/sqlite@v1.60.1/driver.go:131-136`.
- **Першопричина:** `storage.New` додає у DSN лише `?_busy_timeout=5000&_journal_mode=WAL` (обидва ключі коректно розпізнаються `modernc.org/sqlite@v1.60.1`, підтверджено в `driver.go:131-136`), тоді як `PRAGMA synchronous = NORMAL` і `PRAGMA foreign_keys = ON` виконуються один раз у `InitSchema()`. Якщо `database/sql` перевідкриє єдине з’єднання (`SetMaxOpenConns(1)`), на новому з’єднанні ці два per-connection PRAGMA повернуться до дефолтів (`FULL` і `OFF`).
- **Вплив:** Помірний (за відсутності `SetConnMaxLifetime` перевідкриття малоймовірне), але послаблює гарантії PRAGMA після будь-якого скидання з’єднання.
- **Мінімальне цільове виправлення:** Додати `&_synchronous=NORMAL&_foreign_keys=1` у DSN в `storage.New()` (зберегти також явну перевірку WAL у `InitSchema`).

---

#### M-4. Завантаження `.env` (`internal/config`): пріоритет системних env-змінних, витік `gsk_`-ключа у `GrokAPIKey` та неповна нормалізація CR у `SaveEnvConfig`

- **Локація / символи:** `internal/config/config.go:95,134-158` (`Load`), `app_env.go:49` (`SaveEnvConfig`), `app_models.go:26,101-125`.
- **Першопричина:**
  1. `godotenv.Load(envPath)` (`config.go:95`) не перезаписує змінні, вже задані в середовищі ОС. Зміни користувача в редакторі `.env` після перезапуску будуть мовчки проігноровані, якщо відповідний ключ існує в системних/користувацьких змінних Windows.
  2. При legacy-сумісності (`config.go:134-138`): якщо `GROQ_API_KEY == ""` і `GROK_API_KEY` починається з `gsk_`, ключ копіюється в `GroqAPIKey`, **але також залишається в `Config.GrokAPIKey` (`config.go:156`)**. Через це `GetModelSelections()` показує Grok як налаштований, а `GetGrokModelCatalog()` надсилає Groq-ключ на `https://api.x.ai/v1/language-models`.
  3. `SaveEnvConfig` (`app_env.go:49`) замінює `\r\n` на `\n`, але не нормалізує одиночні `\r`.
- **Вплив:** Несподіване ігнорування правок `.env` при наявності системних env-змінних; передача `gsk_`-ключа на сторонній хост `api.x.ai` у legacy-конфігурації.
- **Мінімальне цільове виправлення:** Обнуляти `grokKey` після перенесення `gsk_` у `groqKey` (`config.go:136-138`), додати нормалізацію `\r` -> `\n` у `app_env.go:49`, та узгодити політику пріоритету `.env` vs OS env (явно задокументувати або використати `godotenv.Overload` з урахуванням `config_test.go`).

---

#### M-5. `SyncToGitHub`: відсутність `--no-gpg-sign`, неповний фільтр небезпечних `GIT_*` env-змінних і немасковані UNC-шляхи у діагностиці

- **Локація / символи:** `app_github.go:41-64` (`runPagesGit`), `app_github.go:191` (`publishPagesAttempt`), `app_git_log.go:13-30` (`safeGitDiagnostic`).
- **Першопричина:**
  1. `app_github.go:191` виконує `git commit --only -m "Update mobile showcase" -- index.html` без `--no-gpg-sign` / `-c commit.gpgsign=false`. Якщо в глобальному `.gitconfig` користувача увімкнено `commit.gpgsign = true`, коміт або падає, або зависає на pinentry до 5-хвилинного таймауту.
  2. `runPagesGit` (`app_github.go:46-61`) санітизує 20 `GIT_*` змінних (свідомо зберігаючи `GIT_CONFIG_GLOBAL`/`GIT_CONFIG_NOSYSTEM`/`GIT_ALLOW_PROTOCOL` для ізольованих тестів `app_github_test.go:48-50`), але пропускає `GIT_HTTP_EXTRAHEADER`, `GIT_SSL_NO_VERIFY`, `GIT_EXEC_PATH` і `GIT_PROXY_COMMAND`.
  3. `gitDiagnosticPath` (`app_git_log.go:16`) маскує шляхи з літерою диска (`C:\...`), але не маскує мережеві UNC-шляхи (`\\server\share\...`).
- **Вплив:** Непрацездатність публікації GitHub Pages при глобальному GPG-підписі; послаблений захист від ін’єкції HTTP-заголовків/вимкнення TLS через середовище; можливий витік UNC-шляху в `git_command_failed`.
- **Мінімальне цільове виправлення:** Передати `-c commit.gpgsign=false` у `runPagesGit` (або `--no-gpg-sign` у `commit`), додати `GIT_HTTP_EXTRAHEADER`, `GIT_SSL_NO_VERIFY`, `GIT_EXEC_PATH`, `GIT_PROXY_COMMAND` до списку вилучених змінних у `runPagesGit`, та розширити `gitDiagnosticPath` для UNC-шляхів.

---

### Low

#### L-1. Порушення `gofmt` і CRLF у допоміжних та архівних файлах репозиторію

- **Локація:**
  - `gofmt -l .`: `docs/reports/pre-release-audit/testdata/pass1/zz_pass1_audit_test.go:174-178`, `docs/reports/pre-release-audit/testdata/pass3/zz_pass3_audit_test.go:42-48`.
  - CRLF (`\r\n`): `pack.ps1`, `pack_txt.ps1`, `.vscode/settings.json`, `docs/reports/independent-audit/AUDIT.md` (суперечить `.gitattributes` для `*.md`/`*.json` і `.editorconfig`).
  - Увесь робочий Go/JS-код відповідає UTF-8 без BOM, LF, табам (`gofmt`).
- **Вплив:** Дрібні шуми у diff/інструментах лінтингу; не впливає на runtime.
- **Мінімальне цільове виправлення:** Окремою гігієнічною правкою перевести зазначені файли на LF (і додати `*.ps1 text eol=lf` у `.gitattributes` за потреби) та вирівняти два архівні `*_test.go` через `gofmt -w`.

---

#### L-2. Необмежене читання тіла відповіді й сире повідомлення провайдера у legacy `internal/ai/grok.go`, порожній `ai.Client.Close()`

- **Локація / символи:** `internal/ai/grok.go:105-125` (`callGrokModel`), `internal/ai/gemini.go:88-89,195` (`NewClient`, `Close`), `app.go:201-206` (`shutdown`).
- **Першопричина:** На відміну від `internal/ai/groq.go:109` (`io.LimitReader(resp.Body, 4<<20)`), `grok.go:105,123` читає `resp.Body` без ліміту байтів і повертає сирий `apiErr.Error.Message` у помилці (при тому що `app_models.go:201-202` застерігає, що xAI може повертати API-ключ у тексті помилки). Також `ai.Client.Close()` є порожнім і не викликає `CloseIdleConnections()` для `grokHTTPClient`/`groqHTTPClient` (і не викликається у `app.shutdown()`).
- **Вплив:** Ризик надмірного споживання пам’яті на пошкодженій/великій відповіді xAI та витоку тексту помилки в UI; дрібний залишок idle-з’єднань при завершенні.
- **Мінімальне цільове виправлення:** Обмежити читання через `io.LimitReader` (`64<<10` для помилки, `4<<20` для JSON), класифікувати помилки Grok без повернення сирого повідомлення, і закривати idle-з’єднання в `ai.Client.Close()` + викликати його в `app.shutdown()`.

---

#### L-3. Надмірне утримання `a.scanMutex` у `GetMovies()` та незакриті idle-з’єднання `aiModelsHTTPClient`

- **Локація / символи:** `app.go:96` (`aiModelsHTTPClient`), `app.go:247-258` (`GetMovies`).
- **Першопричина:** `GetMovies()` утримує `a.scanMutex` протягом усього циклу по всіх фільмах каталогу, де `a.cfg.ResolveMediaPath` викликає `filepath.Abs` + `sha256.Sum256` на кожен корінь і кожен файл. Окремо `a.aiModelsHTTPClient.CloseIdleConnections()` не викликається в `shutdown()`.
- **Вплив:** Короткочасне блокування `RunScan`/`StopScan`/`SetScanFolders` на великих бібліотеках.
- **Мінімальне цільове виправлення:** Зробити копію конфігу джерел під `a.scanMutex`, звільнити м’ютекс і виконувати резолюцію шляхів поза блокуванням; додати `a.aiModelsHTTPClient.CloseIdleConnections()` у `shutdown()`.

---

## 3. Підтверджені інваріанти (перевірено кодом)

- **Жодної компіляції regex у циклах:** усі 49 викликів `regexp.MustCompile` у production-коді оголошені на рівні пакетів (`var`).
- **Відсутність конкурентної мутації спільних мап:** усі 7 пакетних мап (`videoExts`, `transliterationMap`, `transliterationSuffixOnly`, `monographMap`, `cyrillicCorrections`, `genreTranslations`, `genericParentDirs`) — read-only після ініціалізації; `recognitionLog.units` під `sync.Mutex`, `db.confirmations` під `db.posterMu`, `unavailableModels` і `catalogLocalizationKey` на `sync.Map`, `RequestCounts` під `sync.Mutex`.
- **SQLite транзакційність і пул:** `SetMaxOpenConns(1)` (`storage.go:154`), WAL/`NORMAL`/`busy_timeout=5000`/`foreign_keys=ON` у `InitSchema`, єдина транзакція з prepared `movieUpsertQuery` і `defer tx.Rollback()` у `SaveMoviesBatch` із захистом підтвердженої identity (`excluded.tmdb_id = 0 AND movies.tmdb_id > 0`), узгоджений `posterMu` для публікації/очищення/видалення постерів.
- **Послідовний rate-limiting ШІ та TMDB fail-fast:** Gemini обмежений `rate.Every(4*time.Second)` із `burst=1` (15 RPM), резерв Groq/Grok — `rate.Every(2*time.Second)` із `burst=1` (30 RPM), пачки розпізнавання (`10`) й локалізації (`20`) йдуть послідовно; TMDB обмежений до 10 воркерів, `rate.Every(50*time.Millisecond)` (`burst=5`), context-aware backoff-таймери (`time.NewTimer` + `select`), і fail-fast `ScanAuthorization` на HTTP 401/403.
- **`singleflight.Group`:** `App.modelsGroup` використовується лише для каталогів моделей (`gemini_catalog`, `groq_catalog`, `grok_catalog`); деталі та preview TMDB працюють незалежно без кешу та `singleflight`.
- **Windows-скасування дерева Git-процесів:** `app_pages_process_windows.go` коректно використовує `CREATE_SUSPENDED` + `JobObject` (`KILL_ON_JOB_CLOSE` + `ACTIVE_PROCESS` при drain) до `ResumeThread`, що гарантує завершення дочірніх процесів Git до `os.RemoveAll(dir)`.
