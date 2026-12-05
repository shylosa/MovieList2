# VERIFY.md — фактичні команди, виводи та докази консолідованого проходу

Ревізія: `6e6d59eff6236e43c8247359f6ac5dc3012a4988`. Усі команди — read-only або безпечні офлайн; ключі API та live-gates знімалися лише для дочірніх команд через `env -u …` (значення не читалися), `GOPROXY=off GOFLAGS=-mod=readonly`; середовище агента не змінювалося; мережева ізоляція не заявляється (офлайн забезпечувався mock-транспортами, httptest, env-gates і GOPROXY=off). Live TMDB/AI/Sheets/Pages — 0 викликів; production EXE — не запускався; реальні .env/БД/постери/логи — не відкривалися.

## 1. Початковий стан репозиторію (зафіксовано до робіт)

```
$ git rev-parse --show-toplevel && git rev-parse HEAD && git status --short && git branch --show-current
D:/movielist2/movielist-app
6e6d59eff6236e43c8247359f6ac5dc3012a4988
?? docs/reports/pre-release-audit/
main
```
HEAD збігся з ревізією аудиту; сторонніх змін production-коду/тестів немає — аудит разрешено. `docs/reports/pre-release-audit/` — незтрекані звіти попередніх проходів (дозволені), не є зупинкою.

Наявність первинних звітів і їхні revision (прочитано напряму з JSON):

| файл | revision у JSON | висновок |
|------|-----------------|----------|
| PASS_1.json / PASS_1.md | 6e6d59eff6236e43c8247359f6ac5dc3012a4988 | збіг |
| PASS_2.json / PASS_2.md | 6e6d59eff6236e43c8247359f6ac5dc3012a4988 | збіг |
| PASS_3.json / PASS_3.md | 6e6d59eff6236e43c8247359f6ac5dc3012a4988 | збіг |

testdata/ passes: `testdata/pass1`, `testdata/pass2`, `testdata/pass3` (overlay-фікстури; production-файли не змінювалися).

## 2. Власні перевірки цього проходу (команда → результат)

```
$ go version && node --version
go version go1.27.1 windows/amd64
v24.19.0

$ env -u TMDB_API_KEY -u GEMINI_API_KEY -u GROQ_API_KEY -u GROK_API_KEY \
    -u MOVIELIST_LIVE_TMDB -u MOVIELIST_LIVE_AI -u MOVIELIST_LIVE_SHEETS \
    GOPROXY=off GOFLAGS=-mod=readonly go build ./...        -> RC=0, виводу немає (OK)

$ env -u TMDB_API_KEY -u GEMINI_API_KEY -u GROQ_API_KEY -u GROK_API_KEY \
    GOPROXY=off GOFLAGS=-mod=readonly go vet ./...           -> RC=0, без зауважень

$ env -u (ключі+live-gates) GOPROXY=off GOFLAGS=-mod=readonly go test -count=1 ./internal/...
ok  movielist-app/internal/ai        1.029s
ok  movielist-app/internal/config    0.043s
ok  movielist-app/internal/scanner   0.105s
ok  movielist-app/internal/sheets    0.163s
ok  movielist-app/internal/storage   1.164s
ok  movielist-app/internal/tmdb      5.993s
ok  movielist-app/internal/utils     0.077s
ok  movielist-app/internal/version   0.038s
ok  movielist-app/internal/web       0.189s

$ env -u (ключі+live-gates) GOPROXY=off GOFLAGS=-mod=readonly go test -count=1 -timeout 240s .
ok  movielist-app  86.575s        (live-gated тести самі пропустилися без MOVIELIST_LIVE_*)

$ env -u (ключі+live-gates) GOPROXY=off GOFLAGS=-mod=readonly go test -count=1 -run 'TestPagesProcessTreeCancellation' -v .
=== RUN   TestPagesProcessTreeCancellation
--- PASS: TestPagesProcessTreeCancellation (0.18s)
ok  movielist-app  0.216s

$ python -B -m unittest discover -s tools -p 'test_analyze_logs.py'
Ran 18 tests in 0.371s
OK

$ npm --prefix frontend test
... усі групи: editor variants, configuration editor, metadata popover, model table, frontend state, version synchronization tests passed (RC=0)
```

Безпека TestPagesProcessTreeCancellation перевірена перед запуском: app_github_test.go:336-384 — re-exec тестового бінаря (parent/child), TCP лише на 127.0.0.1, `configurePagesGitProcess` на Windows виконує `taskkill /T /F /PID <власний дочірній тест-процес>` (app_pages_process_windows.go:29-41); реальних git-репозиторіїв, remote, даних чи зовнішніх сервісів немає; інші git-тести використовують лише локальні bare file:// origins із тимчасовими GIT_CONFIG_GLOBAL/GIT_CONFIG_NOSYSTEM=1/GIT_ALLOW_PROTOCOL=file (app_github_test.go:46-62). Висновок: штатний тест безпечний, запущено адресно — PASS.

## 3. Перевірка знахідок за кодом (цитати звірено повторно, рядки — фактичні)

- **F01 (P1, PASS3-F01):**
  - `git ls-files | grep ^index.html$` → `index.html` трекується; `git show HEAD:index.html | grep -c '📁'` → **102**; приклади: `📁 9 songs.2004.BDRip-AVC_[rutracker.org]_Deerhoof.mkv`, `📁 Best Seller (1987) [2xUkr,Eng] BDRip-AVC [Hurtom].mkv`. Коміти `Update mobile showcase` у main: 5fad578, b46e750, 5873ab6, 8da4860.
  - `internal/web/generator.go:46` `m.FileLabel = utils.DisplayFileLabel(m.Filename)`; `:478-479` `<div class="file-path-badge" title="{{.FileLabel}}"> 📁 {{.FileLabel}}` (один шаблон для обох варіантів); `:34-36` mobile-режим: `posterSrc = m.LocalPosterPath` як є; `:50` `os.Create(cfg.HTMLPath)`.
  - `app_github.go:175` `web.Generate(&cfg, movies, true)`; `:196` push `HEAD:refs/heads/<branch>`; `internal/config/config.go:160` дефолт branch `main`; remote `https://github.com/shylosa/MovieList2.git`.
  - Публічність: пошуковий запит `shylosa.github.io MovieList2` → github.com/shylosa/MovieList2 у топі видачі (публічний індексований репозиторій); PASS_3 зафіксував read-only fetch Pages із 101 записом і бейджами. Це read-only evidence, не інтеграція з Pages.
- **F02 (P2, PASS1-F01 = історичний F10):** `internal/storage/storage.go:684` `func (db *DB) CleanOrphanPosters`, `:721` `os.Remove(fullPath)`; захист лише DB-шляхів + legacy `stem+".jpg"` (:699). `app.go:836` cleanup після успішного скану; `app.go:1299` `a.wg.Add(1)` + `go func()` у ConfirmTMDBCandidate без isScanning-guard; `:1306` DownloadPoster `"%d_%s"`; `:1310` SaveMoviesBatch із LocalPosterPath; `client.go:858` os.Rename temp→path. `isScanning` перевіряють лише app.go:317, app_folders.go:36,153, app_repair.go:33.
- **F03 (P2, PASS2-F01):** `recognition_rank.go:231-233` `if err := r.verify(p, appendResources); err != nil { return err }`; `client.go:209-211` ErrNotFound без ретраю; `recognition_ai.go:311-316` AI-шлях: `errors.Is(err, ErrNotFound)` → `candidate_not_found` → `continue`. REPRODUCED у PASS_2 overlay-тестом (search→id 42, details 404 → err="TMDB HTTP 404: resource not found", calls=[/3/search/movie /3/movie/42]; контроль 500 → рівно 3 спроби).
- **F04 (P2, PASS3-F03 = F6):** `sheets.go:63` Values.Clear, `:88-90` Update із `ValueInputOption("RAW")` (:89), `:127-136` retry із `time.Sleep(5 * time.Second)` (:132) без ctx; `app.go:393-430` снімок БД до Clear.
- **F05 (P2, PASS3-F02 = частина F15):** `app.go:290-292` `func (a *App) OpenURL(url string) { wailsRuntime.BrowserOpenURL(a.ctx, url) }` без валідації; фронтові call sites main.js:663,1134,1351 — лише сконструйовані TMDB URL.
- **F06:** `generator.go:50` os.Create; callers app.go:385, app.go:1771 без спільного mutex.
- **F07:** `client.go:673-676` `return fmt.Errorf("doRequest: %w", err)` без redactAPIKeyError (редакція лише :53-63,748-750); `:215-219` Warn із сирою помилкою.
- **F08:** `client.go:756` `io.ReadAll(resp.Body)`; `client.go:851` `io.Copy(f, resp.Body)`; `grok.go:105` ReadAll, `:124` Decode без ліміту; контраст `groq.go:96` LimitReader 4MB.
- **F09 (=F16):** `logger.go:50` `os.OpenFile(..., O_CREATE|O_WRONLY|O_APPEND, 0666)`, ротації немає.
- **F10:** `git diff --check cac0da9..HEAD` → 6 рядків trailing whitespace у `frontend/wailsjs/go/models.ts` (+1 у історичному звіті).
- **F11:** `main.js:1579-1593` подвійний init.
- **F12 (SUSPECTED):** `recognition_coordinator.go:93,385,470,503` `unit := recognitionUnitFor(...)` без nil-check; recover лише в main() (main.go:23-33), worker-gорутини мають recover (:181-187).
- **F13:** `recognition_metadata.go:168-197` AutomaticPolicyReason/AutomaticMovieReview — zero callers (grep по repo).

## 4. Міжпрохідні взаємодії (докази)

- STOP × tx × publish: `app_ai_fix.go:21-37` wg.Add під scanMutex із closing-check; `app.go:432-446` SyncToGitHub wg.Add під githubSyncMutex із `githubSyncClosing`; `app.go:168-192` shutdown: closing-flags під mutex → cancelScan → wg.Wait → Close. Транзакції беруть ctx (storage.go:653-682 DeleteMissingMovieKeys) → rollback при cancel.
- Portability × keys: `media_paths.go:45-70` MediaIdentifier/ResolveMediaPath round-trip; `:73-88` ScannedMediaPath — лише відомі namespace + IsLocal; `app_scan_cleanup.go:28-72` unknown/порожні джерела → protected/blocked; `scanPathKey` case-insensitive на Windows.
- Localization × CAS: `internal/storage/localization.go:26-70` — одна tx, UPDATE лише title_ua/plot/fingerprint за умовою filename+tmdb_id+media_type+точний вхідний текст.

## 5. Історичні звіти (прочитані після перевірок проходів)

Наявні: `docs/reports/independent-audit/AUDIT.md` (F1–F20), `VERIFY.md`, `docs/reports/TMDB_AI_FALLBACK_AUDIT.md`, `F1_EMPTY_SCAN_FIX.md`, `EARLY_CANDIDATE_PRIORITIZATION.md`, `EARLY_CANDIDATE_PRIORITIZATION_REVIEW.md`, `EARLY_CANDIDATE_PRIORITIZATION_REGRESSION_FIX.md`, `UKRAINIAN_LOCALIZATION_FIX.md`, `RELIABILITY_HARDENING.md`, `ROADMAP.md`. Відсутніх із заданого переліку немає. Таблиця відповідності — у AUDIT.md (розділ «Історичні ризики»).

## 6. Невиконані перевірки та причини

1. `go test -race` — немає cgo/C-компілятора (CGO_ENABLED=0); відсутність інструмента, не падіння.
2. Live TMDB/AI/Sheets/Pages і будь-які мережеві інтеграції застосунку — 0 за mandate; зовнішні докази лише read-only (пошук, сторінка Pages у PASS_3).
3. Production EXE / перший запуск / Wails build — заборонено; робочі артефакти не перезаписувалися.
4. GitHub API (visibility) — блокує автоматизований доступ; замінено пошуковим індексом.
5. Downgrade — лише SQL-рівнем за точним DDL cac0da9 (старий бінар не запускався).
6. Мутаційне тестування — не проводилося (заборонено).
7. Жива медіатека власника (real acceptance) — поза офлайном, лишається власнику (ROADMAP фіксує відкриті PARTIAL/REJECT приймання).

## 7. Кінцевий стан робочого дерева

```
$ git status --short
?? docs/reports/pre-release-audit/
```
`git diff` порожній. Нові файли цього проходу: `AUDIT.md`, `VERIFY.md`, `FINDINGS.json` у `docs/reports/pre-release-audit/`. Жодних git-операцій запису не виконувалося; production-код, тести, конфігурація, ROADMAP, версія, історичні звіти не змінювалися; первинні PASS_* не редагувалися.
