# Аудит, частина 2 — Сканер, SQLite-сховище, ідемпотентність, вітрина й Google Sheets (MovieList App)

- **Дата аудиту:** 2026-12-11
- **Репозиторій / HEAD:** `main` @ `280122f` (MovieList `3.1.1`)
- **Стан робочого дерева на початку:** `?? docs/audit/` (жодні файли застосунку не змінювалися; аудит строго read-only)
- **Межі аудиту:** лише файлове сканування (`internal/scanner/`, `app.go`, `app_scan_cleanup.go`, `internal/config/media_paths.go`), збереження в SQLite та цілісність даних (`internal/storage/`), ідемпотентність послідовних сканів, UI-мітки (`internal/utils/path_display.go`), генерація HTML-вітрин (`internal/web/`), синхронізація Google Sheets (`internal/sheets/`) і Wails-контракти (події, експортовані методи, обов’язкові HTML ID).

---

## 1. Виконані перевірки та межі доказів

| Перевірка | Результат | Примітки |
| --- | --- | --- |
| `go test -count=1 ./internal/scanner ./internal/storage ./internal/web ./internal/sheets ./internal/config ./internal/utils` | **PASS** | Усі 6 пакетів зелені (`< 1s` кожен), ізольовано з тимчасовою SQLite та mock-транспортами |
| `go test -count=1 -run "TestScanCleanup\|TestF1\|TestEmptyScan\|TestStage102\|TestFilterUnprocessed\|TestBackfill\|TestPortablePaths\|TestGitHub" .` | **PASS** | `17.5s`, без live API і без реальної БД |
| `npm --prefix frontend test` | **PASS** | 10/10 наборів Node-тестів включно з `sync-version.test.mjs` |
| Статична звірка Bridge API, подій Wails, SQL-запитів і HTML-шаблону | **Виконано** | 39 експортованих методів `*App`, 8 подій Wails, 3 таблиці SQLite |
| Live API / реальна `movies.db` / `.env` / `local_index.html` / `index.html` | **Не виконувалося** | Обмеження read-only аудиту та `AGENTS.md` |

---

## 2. Підсумок верифікованих контрактів і інваріантів

| Область / контракт | Статус | Підтвердження в коді |
| --- | --- | --- |
| SQLite PRAGMA та пул (`WAL`, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`, `SetMaxOpenConns(1)`) | **Дотримано** | `internal/storage/storage.go:131,154,213-227` |
| `ai_resolutions` збережено для сумісності без робочих читань/записів/очищення | **Дотримано** | `internal/storage/storage.go:46-48,186-196,249-252` (0 викликів у робочому коді) |
| Чанковані `IN`-запити (`filenameChunkSize = 500`) і транзакційний `SaveMoviesBatch` | **Дотримано (із зауваженнями H-2, L-1)** | `internal/storage/storage.go:57,398-401,521-658,863-921` |
| Збереження обов’язкових HTML ID вітрини (`filteredCount`, `filteredNum`, `noResults`) | **Дотримано (із ризиком M-1)** | `internal/web/generator.go:489,523,604-606` |
| Розділення локальної (`local_index.html`, `isMobile=false`) і публічної (`index.html`, `isMobile=true`) вітрин + atomic temp-rename під `showcaseMu` | **Дотримано** | `internal/web/generator.go:29-59,89-121`; `internal/web/stage102_test.go:16-114` |
| Узгодженість `utils.DisplayFileLabel` між `GetMovies()`, локальною вітриною та Google Sheets | **Дотримано (із прогалинами M-3, L-2)** | `app.go:253`, `internal/web/generator.go:49`, `internal/sheets/sheets.go:196` |
| Збереження всіх 39 експортованих методів `*App` між Go, `App.js` і `App.d.ts` | **Дотримано (із зауваженням L-2)** | 39/39 збігів; `ProviderModels` відсутній у `frontend/wailsjs/go/models.ts` |
| Події Wails (`scan-started`, `scan-progress`, `scan-finished`, `log-message`, `github-sync-*`, `movie-updated`, `wails:ready`) | **Часткова прогалина (H-4)** | Усі 8 подій мають емітери й підписники; перетин `RepairMetadata` + `RunScan` може підвісити `isScanning` |

---

## 3. Знахідки (за критичністю)

### Critical

#### C-1. Порушення ідемпотентності послідовних сканів: уже розпізнані серіали (зокрема з `year: 0`, `media_type: "tv"`, як `How.to.Get.to.Heaven.From.Belfast.S01...mkv`) повторно скануються та/або повторно запитуються в TMDB

- **Локація / символи:**
  - `app.go:798-806`, `app.go:870-906` (`RunScan`, `backfillCatalogRatings`)
  - `internal/scanner/scanner.go:142-154`, `internal/scanner/scanner.go:179-220` (`scanRoot`, `getLargestVideoInDir`, `isAuxiliaryVideo`)
  - `app.go:1712-1730` (`filterUnrecognizedPaths`) vs `app_scan_cleanup.go:35-60` (`planScanCleanup`, `scanPathKey`)
  - `internal/tmdb/parser.go:84-94,132` (`ParseFilename`), `internal/utils/path_display_test.go:22`
- **Першопричина (підтверджено кодом; виявлено 4 взаємопов’язані механізми):**
  1. **Нескінченний цикл `backfillCatalogRatings` для розпізнаних записів із `vote_count == 0` (`app.go:800, 870-906`):**
     На кожному `RunScan()` ще до етапу розпізнавання (навіть коли `plannedTotal == 0`) викликається `backfillCatalogRatings(scanCtx, catalog, cleanup.skip)`:
     ```go
     // app.go:876-897
     if skip[movie.Filename] || movie.TmdbID <= 0 || movie.VoteCount > 0 {
         continue
     }
     ...
     details, err := a.tmdbClient.GetCandidateDetails(fileCtx, mediaType, movie.TmdbID)
     ...
     movie.VoteAverage, movie.VoteCount = details.VoteAverage, details.VoteCount
     patches = append(patches, movie)
     ```
     Для будь-якого вже розпізнаного серіалу чи фільму (`TmdbID > 0`), у якого на TMDB наразі `vote_count == 0` (типово для нових релізів 2026 року на кшталт `How to Get to Heaven from Belfast` або нішевих TV-записів), умова `movie.VoteCount > 0` ніколи не стає істинною. Запис на **кожному послідовному скані** робить мережевий запит `GET /3/tv/{id}`, безумовно додається у `patches` (навіть коли `details.VoteCount == 0`) і провокує зайву write-транзакцію `SaveMoviesBatch` (`app.go:901`), після чого все повторюється на наступному скані.
  2. **Волатильний ключ представницького епізоду в `Scanner.getLargestVideoInDir` (`internal/scanner/scanner.go:143, 179-220`):**
     Для папки серіалу першого рівня (напр., `How.to.Get.to.Heaven.From.Belfast.S01.2026.../How.to.Get.to.Heaven.From.Belfast.S01E08....mkv`, див. `path_display_test.go:22`) сканер обирає один найбільший відеофайл (`if info.Size() > maxSize`, `scanner.go:206`), і саме шлях до цього конкретного епізоду зберігається як PK `movies.filename`.
     - Коли в папку серіалу додається більший епізод (або замінюється/видаляється попередній найбільший), `largestVideo` змінюється на інший `.mkv`. Оскільки `filterUnrecognizedPaths` (`app.go:1712-1730`) перевіряє лише точний `recognized[fname]`, уже розпізнаний серіал **не пропускається**, повторно парситься (у назві епізоду немає року -> `ParseFilename` видає `year: 0`, `media_type: "tv"`, `StrictTV: true`, що логується у `filename_parsed` на `internal/tmdb/file_recognition.go:169-170`), повторно запитується в TMDB/AI, а старий рядок (`.../S01E08...mkv`) видаляється у `DeleteMissingMovieKeys` (`app_scan_cleanup.go:62-63`, `app.go:834`) разом із ручними правками, підтвердженням review і постером.
     - У `getLargestVideoInDir` (`scanner.go:196-209`) `isAuxiliaryVideo(path, dirPath)` рахує допоміжні відео (`sample`, `trailer`, `extras`, `featurettes`) в `evidence.AuxiliaryCount`, але **не виключає їх** із перевірки `info.Size() > maxSize` — більший файл у `Extras/` здатен витіснити епізод як представника папки. Крім того, початкове `maxSize = 0` із суворою нерівністю `>` ігнорує 0-байтові `.mkv` (`VideoCount > 0`, але `largestVideo == ""` -> `SourceEmpty`).
  3. **Асиметрія нормалізації регістру/namespace на Windows між `planScanCleanup` (`app_scan_cleanup.go:53-60`) та `filterUnrecognizedPaths` (`app.go:1712-1730`):**
     `planScanCleanup` (`app_scan_cleanup.go:58`) явно захищає запис, якщо фізичний шлях збігається без урахування регістру на Windows або через інший namespace (`actualPaths[scanPathKey(path)]`). Натомість `filterUnrecognizedPaths` (`app.go:1716-1727`) перевіряє лише точний регістрозалежний ключ `recognized[fname]`. Якщо збережений `movies.filename` відрізняється регістром (напр., після перейменування каталогу в інший регістр на Windows), бекслешами або переходом між legacy-ключем і `source:<sha256>/...`, уже розпізнаний запис **не пропускається**, повторно запитується в TMDB і створює **другий дублюючий рядок** для того самого фізичного файла (бо `planScanCleanup` старий рядок не видаляє).
  4. **Повторна обробка unresolved-записів (`TmdbID == 0`) без обмеження (`app.go:1716`):**
     `filterUnrecognizedPaths` вносить у `recognized` лише рядки з `m.TmdbID > 0`. Якщо TV-файл (зокрема з `year: 0`, `media_type: "tv"`) не пройшов верифікацію й зберігся як unresolved placeholder (`TmdbID = 0`), він повторно запускає повний каскад TMDB + AI на кожному наступному скані.
- **Вплив:** Зайві HTTP-запити до TMDB та зайві SQLite-транзакції на кожному скані; втрата ручних виправлень, локалізації й постерів серіалу при зміні найбільшого епізоду; поява дублікатів записів на Windows при зміні регістру або namespace.
- **Мінімальне цільове виправлення (згідно з `AGENTS.md`):**
  - **Не** кешувати результати розпізнавання й не відновлювати читання/запис `ai_resolutions`.
  - У `backfillCatalogRatings` (`app.go:870-906`): не додавати запис у `patches`, якщо `details.VoteCount == movie.VoteCount && details.VoteAverage == movie.VoteAverage`; додати легкий маркер/умову (напр., колонку `rating_checked_at` або пропуск повторного backfill у межах cooldown/одного разу для `vote_count == 0` без зміни identity).
  - У `filterUnrecognizedPaths` (`app.go:1712-1730`): паралельно з `recognized[m.Filename]` індексувати `scanPathKey(resolvedPath)` через `a.cfg.ScannedMediaPath(m.Filename)` (симетрично до `planScanCleanup`), щоб зміна регістру на Windows чи namespace не запускала повторне сканування й дублювання.
  - У `Scanner.getLargestVideoInDir` (`internal/scanner/scanner.go:179-219`): обирати `largestVideo` насамперед серед основних відео (`!isAuxiliaryVideo`), із fallback на допоміжні лише за відсутності основних, та ініціалізувати `maxSize = int64(-1)` для коректної обробки 0-байтових файлів. Стабілізацію ключа серіальної папки (щоб додавання нового епізоду не змінювало `movies.filename`) винести в окреме узгоджене рішення, оскільки `movies.filename` є стабільним зовнішнім ключем за `AGENTS.md`.

---

### High

#### H-1. `PatchMovie` неатомарний, ламає ізоляцію метаданих при зміні identity і не захищає `TmdbID > 0` від unresolved-перезапису

- **Локація / символи:** `internal/storage/storage.go:324-337` (`DB.PatchMovie`), `internal/storage/storage.go:339-393` (`mergeMoviePatch`).
- **Першопричина (підтверджено кодом):**
  1. **Неатомарний read-modify-write:** `PatchMovie` читає рядок через `db.GetMovieByFilename(ctx, patch.Filename)` (`storage.go:328`) поза транзакцією й без `db.posterMu`, зливає поля в пам’яті (`mergeMoviePatch`), а потім відкриває окрему транзакцію через `db.SaveMovie(ctx, merged)` (`storage.go:336`). Паралельне оновлення між читанням і записом (напр., `PublishCandidatePoster`, `SaveLocalizationBatch`, `ConfirmMovieReview`) тихо затирається застарілим знімком `*existing`.
  2. **Витік метаданих старого твору при зміні identity:** `mergeMoviePatch` (`storage.go:339-393`) починає з `out := base` і замінює лише непорожні поля `patch`. Якщо `patch` змінює `TmdbID` або `MediaType` (напр., `movie/1 -> tv/2`), усі незаповнені поля `patch` (`Plot`, `Genres`, `Cast`, `PosterURL`, `LocalPosterPath`, `Year`, `TitleUA`, `VoteAverage`, `VoteCount`) залишаються зі старого твору і передаються в `movieUpsertQuery` як заповнені `excluded.*` — повністю обходячи ізоляцію `{{identity_change}}` у `storage.go:68-103`.
  3. **Обхід SQL-захисту `excluded.tmdb_id = 0 AND movies.tmdb_id > 0`:** Якщо в `PatchMovie` передати структуру з `TmdbID: 0` (напр., unresolved placeholder із `TitleUA`/`TitleEN`/`Year`/`NeedsReview`), `mergeMoviePatch` залишає `out.TmdbID = base.TmdbID` (`> 0`), тому `SaveMovie` перезаписує `title_ua`, `title_en`, `year`, `needs_review`, `review_reason` підтвердженого запису. (Окремо `storage.go:380`: `if patch.NeedsReview { out.NeedsReview = true }` унеможливлює зняття `NeedsReview` через `PatchMovie`.)
- **Вплив:** Хоча на поточному `HEAD` `PatchMovie` не має production-викликів (викликається лише в `internal/storage/storage_test.go:306,358`), це експортований метод сховища з прихованою гонкою та порушенням інваріантів цілісності з `AGENTS.md` / `STORAGE_LIFECYCLE.md`.
- **Мінімальне цільове виправлення:**
  - Виконувати читання й запис `PatchMovie` в одній транзакції під `db.posterMu`.
  - При виявленні зміни typed identity (`patch.TmdbID > 0 && (patch.TmdbID != existing.TmdbID || (existing.MediaType != "" && patch.MediaType != "" && patch.MediaType != existing.MediaType))`) не копіювати старі метадані `base`, а передавати чистий `patch` у `movieUpsertQuery`.
  - Заборонити `PatchMovie` перезаписувати підтверджену identity unresolved-плейсхолдером (`patch.TmdbID == 0 && patch.NeedsReview && patch.ReviewReason == "unresolved"`).

---

#### H-2. Неповний SQL-захист `movieUpsertTemplate` для `TmdbID=0` поверх `TmdbID>0` та ризик `NULL` у `tmdb_id` і текстових колонках legacy-БД

- **Локація / символи:** `internal/storage/storage.go:61-108` (`movieUpsertTemplate`, `identityChangeSQL`), `internal/storage/storage.go:166-175,232-241` (`InitSchema`), `internal/storage/storage.go:258` (`GetAllMovies`), `internal/storage/storage.go:682` (`getMovieAndReviewCandidate`), `internal/storage/storage.go:851` (`GetStatsCounts`), `internal/storage/storage.go:888-911` (`GetMoviesByFilenames`).
- **Першопричина (підтверджено кодом):**
  1. **Неповний захист колонок у `movieUpsertTemplate`:** Умова `WHEN excluded.tmdb_id = 0 AND movies.tmdb_id > 0 THEN movies.<col>` захищає `title_ua`, `title_en`, `year`, `media_type`, `recognition_source`, `recognition_confidence`, `verification_score`, `needs_review`, `review_reason`, **але відсутня** для `genres` (`:83`), `"cast"` (`:84`), `plot` (`:85`), `poster_url` (`:86`), `local_poster_path` (`:87`), `vote_average` (`:102`), `vote_count` (`:103`):
     ```sql
     -- internal/storage/storage.go:83-87 (missing guard for excluded.tmdb_id = 0 AND movies.tmdb_id > 0)
     genres = CASE WHEN {{identity_change}} THEN excluded.genres ELSE COALESCE(NULLIF(excluded.genres, ''), movies.genres) END,
     "cast" = CASE WHEN {{identity_change}} THEN excluded."cast" ELSE COALESCE(NULLIF(excluded."cast", ''), movies."cast") END,
     plot = CASE WHEN {{identity_change}} THEN excluded.plot ELSE COALESCE(NULLIF(excluded.plot, ''), movies.plot) END,
     poster_url = CASE WHEN {{identity_change}} THEN excluded.poster_url ELSE COALESCE(NULLIF(excluded.poster_url, ''), movies.poster_url) END,
     local_poster_path = CASE WHEN {{identity_change}} THEN excluded.local_poster_path ELSE COALESCE(NULLIF(excluded.local_poster_path, ''), movies.local_poster_path) END,
     ```
     Нині `buildUnresolvedMovie` (`recognition_coordinator.go:435-450`) залишає ці поля порожніми, але будь-який `SaveMoviesBatch`/`SaveMovie` з `TmdbID: 0` і непорожнім `plot`/`genres`/`poster_url` чи `vote_count > 0` перезапише їх у підтвердженого запису.
  2. **Тризначна логіка SQLite для `movies.tmdb_id IS NULL` у legacy-БД:** `tmdb_id INTEGER` (`storage.go:166,232`) не має `NOT NULL DEFAULT 0`.
     - `GetStatsCounts` (`storage.go:851`) виконує `SELECT COUNT(*) FROM movies WHERE tmdb_id = 0` — рядки з `tmdb_id IS NULL` **не враховуються в `unrec`**, хоча `GetAllMovies` (`:258`) читає їх як `COALESCE(tmdb_id, 0) = 0`, а `review_candidate.go:62` перевіряє `COALESCE(tmdb_id, 0) = 0`.
     - В `identityChangeSQL` (`storage.go:107`) `excluded.tmdb_id != movies.tmdb_id` для `movies.tmdb_id IS NULL` обчислюється як `UNKNOWN` (`FALSE`), тому перехід із `NULL` на валідний `tmdb_id > 0` не очищує старі плейсхолдер-поля.
  3. **Nullable текстові колонки без `COALESCE` і тихе викидання рядків у `GetMoviesByFilenames`:** У `movies` колонки `title_ua`, `title_en`, `year`, `genres`, `"cast"`, `plot`, `poster_url`, `local_poster_path` допускають `NULL` (`storage.go:167-174`), але в `GetAllMovies` (`:258`), `getMovieAndReviewCandidate` (`:682`) і `GetMoviesByFilenames` (`:888`) читаються напряму в Go `string` без `COALESCE(..., '')`. Наявність `NULL` у legacy-рядку:
     - повністю зриває `GetAllMovies` (`rows.Scan` error -> не працюють `GetMovies`, `RunScan`, `OpenShowcase`, `SyncToCloud`, `SyncToGitHub`);
     - у `GetMoviesByFilenames` (`storage.go:907-910`) **тихо поглинається (`slog.Error` + `continue`)**, повертаючи неповну мапу без помилки.
- **Вплив:** Порушення інваріанта незмінності підтвердженого запису при частковому `TmdbID=0` upsert; хибний лічильник `unrec` і падіння читання каталогу або тиха втрата записів на старих БД із `NULL`-полями.
- **Мінімальне цільове виправлення:**
  - Додати гілку `WHEN excluded.tmdb_id = 0 AND COALESCE(movies.tmdb_id, 0) > 0 THEN movies.<col>` до `genres`, `"cast"`, `plot`, `poster_url`, `local_poster_path`, `vote_average`, `vote_count` у `movieUpsertTemplate`; замінити `movies.tmdb_id` -> `COALESCE(movies.tmdb_id, 0)` та `movies.media_type` -> `COALESCE(movies.media_type, '')` у `movieUpsertTemplate`, `identityChangeSQL` і `GetStatsCounts` (`WHERE COALESCE(tmdb_id, 0) = 0`).
  - Додати `COALESCE(..., '')` для всіх 8 текстових колонок у `GetAllMovies`, `getMovieAndReviewCandidate` та `GetMoviesByFilenames`, і в `GetMoviesByFilenames:907-910` повертати помилку сканування замість `continue`.

---

#### H-3. `CleanOrphanPosters` і `DeleteMovieWithPoster`: регістрозалежне зіставлення шляхів на Windows та проковтування помилок ФС

- **Локація / символи:** `internal/storage/storage.go:773-825` (`DB.CleanOrphanPosters`, `DB.protectedPosterPaths`), `internal/storage/candidate_confirmation.go:107-122` (`DB.DeleteMovieWithPoster`), `app.go:908-917` (`cleanOrphanPostersAfterSuccess`), `internal/tmdb/client.go:803-816` (`DownloadPoster`).
- **Першопричина (підтверджено кодом):**
  1. **Регістрозалежна мапа шляхів на Windows (`storage.go:795,818`, `candidate_confirmation.go:116`):**
     ```go
     // internal/storage/storage.go:794-799
     fullPath := filepath.Join(cfg.PostersDir, entry.Name())
     if !allValid[fullPath] {
         if err := os.Remove(fullPath); err == nil {
             deletedCount++
         }
     }
     ```
     `allValid` (`map[string]bool`) порівнює шляхи з урахуванням регістру. На Windows NTFS будь-яка відмінність регістру літери диска (`d:\...` vs `D:\...`), каталогу або імені файла між `movies.local_poster_path` (зокрема з legacy абсолютних шляхів) та результатом `os.ReadDir(cfg.PostersDir)` дає `allValid[fullPath] == false`, і **`CleanOrphanPosters` видаляє чинний постер, на який посилається БД** (аналогічно `DeleteMovieWithPoster` може видалити постер, що використовується іншим записом).
  2. **Помилка `os.ReadDir` маскується як успіх (`storage.go:780-783`):**
     ```go
     entries, err := os.ReadDir(cfg.PostersDir)
     if err != nil {
         return 0, 0, nil
     }
     ```
     Не розрізняється `os.ErrNotExist` і реальна помилка доступу/диска (`os.ErrPermission`, I/O error): повертається `err == nil`, після чого `cleanOrphanPostersAfterSuccess` (`app.go:915-916`) логує `poster_cleanup_completed` (`checked=0, deleted=0`) і звітує `"completed"` замість `"failed"`.
  3. **Тихе ігнорування помилок `os.Remove` (`storage.go:796-798`):** Якщо постер заблокований іншим процесом на Windows, помилка видалення не логується й не повертається.
  4. **Некоректна legacy-гілка в `protectedPosterPaths` (`storage.go:820-822`):** `filepath.Join(cfg.PostersDir, stem+".jpg")` не враховує, що `DownloadPoster` (`internal/tmdb/client.go:807-810`) замінює `/`, `\` та спецсимволи на `_` у плоскому `posters/`; для вкладених ключів (`Series/ep.mkv`) і `source:<sha256>/...` формується неіснуючий вкладений шлях.
  5. **Уточнення щодо назв подій логу:** У поточному коді подія очищення записів називається `missing_movies_cleaned` (`app.go:845`), а подія очищення постерів — `poster_cleanup_started` / `poster_cleanup_completed` / `poster_cleanup_failed` (`app.go:909-915`); подія `orphan_posters_cleaned` у коді відсутня.
- **Вплив:** Видалення валідних локальних постерів на Windows за розбіжності регістру; хибно-позитивний статус `poster_cleanup="completed"` при помилках доступу до `posters/`; невидимість збоїв видалення файлів у журналі.
- **Мінімальне цільове виправлення:**
  - Нормалізувати ключі шляхів у `protectedPosterPaths`, `CleanOrphanPosters` і `DeleteMovieWithPoster` через спільний helper `cleanPosterKey(path)` (`strings.ToLower(filepath.Clean(path))` на Windows, `filepath.Clean(path)` на інших ОС).
  - У `CleanOrphanPosters:781` повертати `0, 0, nil` тільки коли `errors.Is(err, os.ErrNotExist)`, інакше повертати `0, 0, err`.
  - При `err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist)` логувати `slog.Warn("orphan_poster_remove_failed", slog.Any("error", err))`.

---

#### H-4. Розрив контракту подій `scan-started` / `scan-finished` між `RepairMetadata` і `RunScan` може назавжди заблокувати UI у стані сканування

- **Локація / символи:** `app_repair.go:32-53,143` (`App.RepairMetadata`), `app.go:653-659` (`App.RunScan`), `frontend/src/main.js:262-283,433-463,495-516`.
- **Першопричина (підтверджено кодом):**
  1. `RepairMetadata` (`app_repair.go:38`) встановлює `a.isScanning = true` для серіалізації з іншими API-операціями, **але не емітить** ані `scan-started`, ані `scan-finished` (лише `movie-updated` на `app_repair.go:143`).
  2. Обробник кліку «Сканувати» (`frontend/src/main.js:262-283`) **до** виклику `await RunScan()` оптимістично виставляє:
     ```js
     // frontend/src/main.js:267-276
     isScanning = true;
     setScanState(true);
     switchTab('library', 'Бібліотека');
     setStopButtonState('active');
     ...
     await RunScan();
     ```
  3. Коли `RunScan()` (`app.go:655-659`) викликається під час активного `RepairMetadata`, `a.beginScanOperation("scan")` повертає `nil, nil`; `RunScan()` пише `"Сканування або виправлення вже триває."` і завершується **без помилки й без еміту `scan-finished`**.
  4. `catch` у `main.js:277` не спрацьовує, а `RepairMetadata` по завершенні `scan-finished` не шле. Фронтенд назавжди лишається з `isScanning = true`, неактивною кнопкою «Сканувати», червоною кнопкою STOP та активним індикатором.
- **Вплив:** Повне блокування запуску сканування в UI до перезапуску застосунку після перетину `RepairMetadata` і натискання «Сканувати».
- **Мінімальне цільове виправлення:**
  - У `frontend/src/main.js:262-283` не переводити `isScanning` і `setStopButtonState('active')` до приходу події `scan-started` (залишити лише тимчасове блокування кнопки на час `await RunScan()` із розблокуванням у `finally`, якщо `isScanning` лишився `false`), зберігши контракт `WAILS_UI_CONTRACTS.md:25`.

---

### Medium

#### M-1. Необгорнутий `localStorage.getItem('viewMode')` у шаблоні HTML-вітрини ламає скрипт (`#filteredCount`, `#filteredNum`, `#noResults`), а `card.innerText` ламає пошук у мобільній сітці

- **Локація / символи:** `internal/web/generator.go:556` (`localStorage.getItem('viewMode')`), `internal/web/generator.go:365-370,589-594` (`filterAndSort`, `card.innerText`), `internal/web/generator.go:489,523,604-606` (`#filteredCount`, `#filteredNum`, `#noResults`).
- **Першопричина (підтверджено кодом):**
  1. Усі звернення до `localStorage` у `htmlLayout` (`generator.go:546-551, 571, 596-602, 628`) захищені `try/catch`, але рядок `556`:
     ```js
     // internal/web/generator.go:556 (unguarded top-level access)
     let isListView = localStorage.getItem('viewMode') === 'list';
     ```
     виконується без `try/catch`. У браузерах/профілях, де `localStorage` заборонено для `file://` (локальна вітрина `local_index.html`) або в ізольованих webview, `SecurityError` обриває `<script>` **до** ініціалізації пошуку, сортування, кнопки скидання, модалки та оновлення `#noResults`, `#filteredCount`, `#filteredNum`.
  2. У `filterAndSort()` (`generator.go:590`) фільтрація читає `card.innerText.toLowerCase()`. На екранах `<= 600px` у режимі сітки (`generator.go:365-370`) `.genre`, `.title-en`, `.details`, `.file-path-badge` мають `display: none !important`. Оскільки `innerText` не включає приховані елементи (`display: none`), пошук за оригінальною назвою, жанром, акторами чи файловою міткою на мобільному в grid-режимі повертає `0` збігів і показує `#noResults`.
- **Вплив:** Повна відмова інтерактивності локальної вітрини при обмеженому `localStorage`; непослідовний пошук у мобільній сітці `index.html`.
- **Мінімальне цільове виправлення:**
  - Обгорнути читання `viewMode` на `generator.go:556` у `try { isListView = localStorage.getItem('viewMode') === 'list'; } catch (e) {}`.
  - У `generator.go:590` замінити `card.innerText.toLowerCase()` на `(card.textContent || '').toLowerCase()`.

---

#### M-2. Google Sheets: крихкий `extractID` для стандартних URL, відсутність таймауту/скасування `SyncToCloud` при `shutdown` та жорстка діагностика старіших аркушів

- **Локація / символи:** `internal/sheets/sheets.go:53,95-109,144-167,257-271` (`SyncMovies`, `catalogExtent`, `extractID`), `app.go:422-459` (`App.SyncToCloud`), `app.go:176-207` (`App.shutdown`).
- **Першопричина (підтверджено кодом):**
  1. `extractID` (`sheets.go:257-271`) очікує точний префікс `"https://docs.google.com/spreadsheets/d/"` і розбиває залишок лише за `"/"`:
     - URL без фінального `/` (`https://docs.google.com/spreadsheets/d/<ID>?usp=sharing` або `#gid=0`) повертає `<ID>?usp=sharing` як `spreadsheetID`;
     - URL із multi-account префіксом (`https://docs.google.com/spreadsheets/u/0/d/<ID>/edit`) або зайвими пробілами не збігається з префіксом і передає в API повний рядок URL.
  2. `App.SyncToCloud()` (`app.go:422-459`) виконується синхронно на нескасовному `a.ctx` без `context.WithTimeout`, не додається до `a.wg` і не має cancel-хука у `shutdown()`. Клієнт `sheets.NewService(ctx, option.WithCredentialsFile(...))` не задає HTTP-таймауту — при завислому з’єднанні прапор `a.isCloudSyncing` може залишитися `true` до перезапуску, блокуючи всі повторні виклики.
  3. У `catalogExtent` (`sheets.go:144-167`) старіший аркуш каталогу з іншою шириною заголовків (напр., 8 колонок до додавання `TMDB Rating`/`TMDB Votes`) дає `owned = 0`, після чого `sheets.go:103-109` блокує синхронізацію повідомленням `рядок 1 аркуша ... містить дані поза підтвердженою областю каталогу` без підказки щодо міграції старого експорту.
- **Вплив:** Помилки синхронізації на коректних посиланнях Google Sheets; ризик безстрокового блокування `SyncToCloud` при мережевому зависанні.
- **Мінімальне цільове виправлення:**
  - У `extractID` виконати `strings.TrimSpace`, розпарсити через `net/url`, знайти сегмент після `/d/` (підтримуючи `/spreadsheets/d/<id>` і `/spreadsheets/u/<n>/d/<id>`) та відсікати query/fragment.
  - У `App.SyncToCloud` використовувати `ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)` (з реєстрацією `cloudSyncCancel` у `shutdown()` і `a.wg.Add(1)`/`Done()`).

---

#### M-3. Неузгодженість `FileLabel` / `FilePath` у Wails RPC (`ConfirmMovieReview`, `RepairMetadata`) та граничні випадки `utils.DisplayFileLabel`

- **Локація / символи:** `app_confirm.go:33-51` (`App.ConfirmMovieReview`), `app_repair.go:142-155` (`App.RepairMetadata`), `app.go:253-256` (`App.GetMovies`), `app_ai_fix.go:180-182` (`App.FixIndividual`), `internal/utils/path_display.go:12-24` (`DisplayFileLabel`), `frontend/src/main.js:560-563`.
- **Першопричина (підтверджено кодом):**
  1. `GetMovies()` (`app.go:253-256`) та `FixIndividual()` (`app_ai_fix.go:180-181`) заповнюють обидва UI-поля `FileLabel` і `FilePath`. Натомість:
     - `ConfirmMovieReview()` (`app_confirm.go:33-51`) повертає `*storage.Movie` з порожніми `FileLabel` і `FilePath` (через що `frontend/src/main.js:562` змушений вручну переносити `file_label`/`file_path` зі старого елемента);
     - `RepairMetadata()` (`app_repair.go:142`) заповнює лише `after.FileLabel`, але залишає `after.FilePath == ""`.
  2. У `utils.DisplayFileLabel` (`internal/utils/path_display.go:12-24`):
     - `DisplayFileLabel("")` та `DisplayFileLabel("source:abc/")` повертають `"."` (оскільки `filepath.Base("") == "."`), а не `""`; у шаблоні вітрини (`generator.go:515`: `{{if .FileLabel}}`) `"."` вважається непорожнім;
     - `DisplayFileLabel("/Movie.mkv")` повертає `""` (`parts[0]`);
     - `filepath.ToSlash` перетворює `\` лише на Windows, тому кросплатформний тест `Windows backslash` (`path_display_test.go:36-39`) залежить від ОС.
- **Вплив:** Порушення однорідності DTO `storage.Movie` між різними Wails-методами; артефакт `"."` за порожнього/обрізаного ключа.
- **Мінімальне цільове виправлення:**
  - Додати спільний helper `a.enrichMovieDisplayFields(m *storage.Movie)` (із `utils.DisplayFileLabel` і `a.cfg.ResolveMediaPath`) та викликати його в `GetMovies`, `FixIndividual`, `ConfirmMovieReview` і `RepairMetadata`.
  - У `utils.DisplayFileLabel`: нормалізувати `\` через `strings.ReplaceAll(relativePath, "\\", "/")`, після зняття `source:.../` робити `strings.TrimLeft(cleanPath, "/")`, і повертати `""`, якщо результат порожній.

---

#### M-4. Legacy `setMediaFolder` втрачає історію старого anchor-кореня, а `DeleteMissingMovieKeys` має TOCTOU-вікно відносно паралельного `ConfirmTMDBCandidate` / `DeleteMovie`

- **Локація / символи:** `app.go:343-374` (`App.setMediaFolder`), `app.go:775-840` (`App.RunScan`), `app.go:283-298` (`App.DeleteMovie`), `app.go:1269-1325` (`App.ConfirmTMDBCandidate`), `app_scan_cleanup.go:30-73` (`planScanCleanup`).
- **Першопричина (підтверджено кодом):**
  1. `SelectMediaFolder()` -> `setMediaFolder(path)` (`app.go:360,367-368`) змінює `a.cfg.MediaFolderPath = path` і `a.cfg.MediaFolders = []string{path}`, **не додаючи** попередній `MediaFolderPath` до `MediaSources` (на відміну від `SetScanFolders` у `app_folders.go:81-104`). Попередні legacy-ключі починають інтерпретуватися відносно нового кореня в `ScannedMediaPath`, а на наступному скані нового непорожнього кореня `planScanCleanup` відносить їх до нового `SourceNonempty` і видаляє.
  2. У `RunScan` (`app.go:775-834`) план видалення `cleanup.missing` формується на початку скану (`:776`), а виконується після тривалих мережевих фаз (`:834`). Протягом цього часу `ConfirmTMDBCandidate` і `DeleteMovie` не блокуються `a.isScanning`: якщо користувач під час скану підтвердив запис, який потрапив у `cleanup.missing`, фінальний `DeleteMissingMovieKeys` усе одно видалить його.
- **Вплив:** Ризик видалення записів попередньої теки при використанні legacy `SelectMediaFolder`; можливе видалення щойно підтвердженого запису в кінці довгого скану.
- **Мінімальне цільове виправлення:**
  - У `setMediaFolder` зберігати попередній `MediaFolderPath` в `MediaSources` (або викликати спільну логіку збереження коренів, не змінюючи сигнатуру експортованого `SelectMediaFolder`).
  - Перед `DeleteMissingMovieKeys` (або в UI/бекенді `ConfirmTMDBCandidate`) узгодити захист записів, підтверджених після початку скану (напр., виключати з `cleanup.missing` ключі з активною/оновленою `ConfirmTMDBCandidate`-сесією або заборонити підтвердження під час фінального cleanup під одним м’ютексом).

---

### Low

#### L-1. Дрібні прогалини надійності у SQLite-шарі (`InitSchema`, `SaveMoviesBatch`, `DeleteMissingMovieKeys`, `CleanMissingMovies`, `GetMoviesByFilenames`)

- **Локація / символи:** `internal/storage/storage.go:241` (`InitSchema`), `storage.go:563-595` (`saveMoviesBatch`), `storage.go:710-770` (`CleanMissingMovies`, `DeleteMissingMovieKeys`), `storage.go:863-921` (`GetMoviesByFilenames`).
- **Першопричина (підтверджено кодом):**
  1. `InitSchema` (`storage.go:241`) виконує `_, _ = db.db.ExecContext(ctx, "ALTER TABLE movies ADD COLUMN localization_fingerprint ...")` без перевірки існування колонки (на відміну від `review_candidate` на `:242-248`). Якщо запит зірветься через `ctx.Err()` або блокування БД, `InitSchema` поверне `nil`, а подальші запити `ForEachRecognizedLocalization`/`SaveLocalizationBatch` впадуть із `no such column: localization_fingerprint`.
  2. `saveMoviesBatch` (`storage.go:563-595`) не перевіряє `m.Filename != ""` (на відміну від `PatchMovie:325`), допускаючи вставку порожнього PK `""`.
  3. `DeleteMissingMovieKeys` (`storage.go:749-763`) виконує `tx.ExecContext` у циклі без `tx.PrepareContext` і без перевірки `ctx.Err()` на початку ітерації; експортований legacy-метод `CleanMissingMovies` (`storage.go:710-734`) нормалізує `actualFiles` (`filepath.ToSlash`), але не нормалізує `fname` з БД, не перевіряє `ctx.Err()` у `rows.Next()` і тихо ігнорує помилку `rows.Scan(&fname)`.
  4. `GetMoviesByFilenames` (`storage.go:863-921`) не дедуплікує вхідний зріз `filenames` перед розбиттям на чанки по `filenameChunkSize = 500` і не перевіряє `ctx.Err()` на межі чанків.
- **Вплив:** Потенційна недіагностована помилка міграції на перерваному старті; можливість запису порожнього ключа; зайва робота на великих дубльованих списках імен.
- **Мінімальне цільове виправлення:**
  - Додати перевірку `SELECT localization_fingerprint FROM movies LIMIT 0` у `InitSchema` (як для `review_candidate`).
  - Додати `if m.Filename == "" { return nil, fmt.Errorf("saveMoviesBatch: filename required") }` у `saveMoviesBatch`.
  - Використовувати `tx.PrepareContext` + `ctx.Err()` у `DeleteMissingMovieKeys`, дедуплікацію + `ctx.Err()` у `GetMoviesByFilenames` та перевірку помилки `rows.Scan` у `CleanMissingMovies`.

---

#### L-2. Розбіжність `App.d.ts` vs `models.ts` (`main.ProviderModels`), сирі `source:<sha256>/` у прогресі/логах UI та відсутність `rel="noopener noreferrer"` у вітрині

- **Локація / символи:** `frontend/wailsjs/go/main/App.d.ts:29` vs `frontend/wailsjs/go/models.ts`, `recognition_coordinator.go:205,414`, `app.go:296,1445`, `internal/web/generator.go:502-504`.
- **Першопричина (підтверджено кодом):**
  1. `App.d.ts:29` оголошує `GetModelSelections(): Promise<Record<string, main.ProviderModels>>`, але клас `ProviderModels` відсутній у `frontend/wailsjs/go/models.ts` (відоме обмеження генератора Wails v2 для struct-значень у `map`, зафіксоване в `WAILS_UI_CONTRACTS.md:14`). На JS-фронтенд не впливає, але заважає `tsc`-перевірці bindings.
  2. `emitProgress` (`recognition_coordinator.go:205`, `app.go:1445`) та `logFront` (`app.go:296`, `recognition_coordinator.go:414`) відображають сирий ключ `fname` замість `utils.DisplayFileLabel(fname)` — для додаткових коренів сканування користувач бачить у прогресі та «Активності» 64-символьний хеш `source:<sha256>/...`.
  3. Посилання TMDB у шаблоні вітрини (`internal/web/generator.go:502-504`) відкривається з `target="_blank"` без `rel="noopener noreferrer"`.
- **Вплив:** Погіршення читабельності прогресу/логу для додаткових папок сканування; дрібна гігієнічна прогалина в HTML-посиланнях і TS-деклараціях.
- **Мінімальне цільове виправлення:**
  - Форматувати користувацький текст у `emitProgress`/`logFront` через `utils.DisplayFileLabel(fname)` (не змінюючи ключі БД та `movie-updated` payload).
  - Додати `rel="noopener noreferrer"` до `<a>` на `internal/web/generator.go:503`.
  - Зберегти поточну сумісність `App.js` / `GetModelSelections`, зафіксувавши обмеження `models.ts` до оновлення генератора bindings.
