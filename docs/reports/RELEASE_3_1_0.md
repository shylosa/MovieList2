# MovieList 3.1.0 · Звіт випуску

**READY FOR RELEASE.** EXE технічно готовий до публікації власником. Нативне та live-приймання залишаються відкритими.

Контрольна ревізія `3e43233e2ed07994686adf71cd387aaf93d65ce5`, гілка `main`. Попередній реліз 3.0.5 — `cac0da9b248a52c8fca2140344072218cfbcd444`. Початкове дерево було чистим. Релізний diff містить версію, згенеровані метадані збірки та документацію.

## Що увійшло до 3.1.0

- Детермінований пошук TMDB зіставляє Unicode-назви, очищені назви файлів і папок, транслітерацію, рік та сигнали movie/TV. `vote_count` розрізняє рівнозначні збіги після перевірки незалежних ознак. Невизначені випадки залишаються на перевірці або нерозпізнаними. [Стабілізація](RECOGNITION_STABILIZATION.md) · [Відновлення якості](AUTOMATIC_RECOGNITION_QUALITY_RECOVERY.md) · [Фіналізація](RECOGNITION_FINALIZATION.md) · [Регресії vote_count](EARLY_CANDIDATE_PRIORITIZATION_REGRESSION_FIX.md)
- AI має обмежені бюджети часу та спроб для `select` і `propose`. Застосунок перевіряє тип та ID у TMDB. «Варіанти» розширюють ручний пошук, а окремі дії редактора підтверджують ідентичність або оновлюють метадані. Підтверджений root `404` виключає недоступного кандидата, технічні збої обробляються окремо. [Алгоритм, AI та редактор](../architecture/RECOGNITION.md) · [F03](PRE_RELEASE_FIXES.md#f03--класифікація-та-бюджет-http)
- Українська локалізація захищає придатні метадані, перекладає звичайні іншомовні назви й описи за відсутності придатних даних TMDB та може переглянути запис за новою політикою. Запізнілий фоновий результат проходить перевірку актуальності. [Українська локалізація](UKRAINIAN_LOCALIZATION_FIX.md) · [Фонове підтвердження](PRE_RELEASE_FIXES.md#f02--цілісність-і-завершення-confirm)
- Очищення захищає записи та постери порожніх, частково порожніх і недоступних джерел. TMDB `401/403` припиняє запити поточного скану. Shutdown чекає завершення зареєстрованих операцій, а скасування публікації в Windows завершує дерево Git-процесів. [Надійність](RELIABILITY_HARDENING.md) · [Windows Process Cancellation](WINDOWS_PROCESS_CANCELLATION.md)
- Google Sheets атомарно замінює керований діапазон `A:J`. Публічна вітрина приховує файлові мітки, а GitHub Pages за замовчуванням використовує `gh-pages`. Обидві HTML-вітрини отримали адаптивний список, обрізання довгих текстів повними рядками та запис через заміну готового файла. [Виправлення F01–F07](PRE_RELEASE_FIXES.md) · [Верстка вітрин](SHOWCASE_LAYOUT_FIX.md)
- Розширено діагностику рішень розпізнавання, локалізації та завершення скану. Підтверджені передрелізні дефекти покрито регресійними тестами. Статуси F08–F13 збережено в roadmap. [Незалежна верифікація](pre-release-audit/CODEX_VERIFICATION.md) · [Roadmap](../../ROADMAP.md)

## Фінальні перевірки

Використано чинний harness, тимчасові SQLite та локальні Git-репозиторії, mock HTTP і фікстури. Live та production-опт-іни вимкнено. Стандартний Go cache був недоступний для запису в sandbox. Повний цикл пройшов із тимчасовим `GOCACHE`.

| Перевірка | Результат |
| --- | --- |
| `go test -json -count=1 -timeout=240s ./...` | **357 PASS, 7 SKIP, 0 FAIL** для тестів верхнього рівня. Основний пакет — 129,853 с. Пропуски відповідають live, локальним і дослідницьким opt-in сценаріям. |
| Windows Git cancellation | Обидва тести пройшли у фінальному suite, зокрема `TestPagesProcessTreeCancellation` і `TestPagesWindowsJobAfterParentExit`. Попередні серії 10/10 і 30/30 залишаються доказами Stage 10.3. |
| `go vet ./...` | PASS |
| `npm --prefix frontend test` | PASS, усі дев’ять груп frontend і тест sync-version. |
| `python -B -m unittest discover -s tools -p test_analyze_logs.py` | **18/18 PASS** |
| `gofmt -l` | PASS, 158 tracked Go-файлів поза історичними фікстурами звітів. |
| `git diff --check`, `git status`, HEAD | PASS для релізного дерева. HEAD відповідає контрольній ревізії. |
| Синхронізація версій | PASS. Повторний запуск штатного sync не змінив файли. Підтверджено Wails, npm, кореневий пакет lockfile, Wails MD5 та вихідний і збудований frontend title. |
| Версія в UI і HTML-вітрині | Wails title, `GetAppVersion` для About і генератор використовують `version.Current`. Пройшов тест вбудованої версії та перевірка заголовка у suite `internal/web`. |
| Portable BaseDir | PASS у `TestPortableInstallation`, включно з чужим CWD, переносом і чистою інсталяцією, та `TestBaseDirRegularBuildAlwaysUsesExecutableDir`. |
| SQLite 3.0.5 | `InitSchema` ідентичний 3.0.5 після нормалізації кінців рядків. Пройшли `TestInitSchemaUpgradesRound24Database`, `TestReviewCandidateMigrationAndLifecycle` і `TestStage8LocalizationReopensLegacySnapshotAndPreservesReviewHint` на тимчасових БД. |

## Production EXE і спосіб розповсюдження

`.\build.ps1 -WailsArguments @('-platform','windows/amd64','-m','-nocolour','-v','1')` успішно згенерував bindings, зібрав frontend та backend і створив свіжий EXE. `-m` пропускає `go mod tidy`. Wails CLI 2.16.0, Go 1.27.1, Node 24.19.0, npm 11.17.0. Для Go і npm використано офлайн-режим. Метадані Go в EXE показують `GOOS=windows`, `GOARCH=amd64`, теги `desktop,wv2runtime.download,production`, контрольну ревізію та `build_dirty=true` через релізні зміни в робочому дереві.

| Поле | Значення |
| --- | --- |
| Артефакт | `build/bin/movielist-app.exe` |
| Розмір | 28 829 184 байти |
| SHA-256 | `06BB8BFD304453E9BE7392A48DC6767B618D1E0023BB39439D132782B4C5FB95` |
| Windows FileVersion / ProductVersion | `3.1.0` / `3.1.0` |
| ProductName / FileDescription | `movielist-app` / `movielist-app` |
| Іконка PE | Група 3. Усі шість зображень і параметри ICO збігаються з `build/windows/icon.ico`. |

Швидкий старт проєкту передбачає завантаження самостійного portable EXE. Релізний комплект складається з одного файла. Вбудований `frontend/dist` звірено за списком дозволених файлів. Він містить HTML, CSS, JS, іконку й заглушку постера. Інші вбудовані ресурси застосунку — `VERSION` та іконка. [Швидкий старт](../../README.md#-швидкий-старт)

## Оновлення з 3.0.5

1. Закрийте MovieList.
2. Створіть резервну копію каталогу переносної інсталяції.
3. Замініть `movielist-app.exe` в каталозі чинної інсталяції.
4. Збережіть наявні `.env`, SQLite, постери й налаштування. Якщо підключено Google Sheets, збережіть також свої `credentials.json`.
5. Запустіть MovieList. Наявний каталог доступний одразу. Для самого оновлення повне сканування не потрібне.

## Межі перевірки

- EXE не запускався. Нативне приймання Wails/WebView2, оновлення реальної інсталяції, live API та сканування реальної медіатеки залишаються відкритими. Сумісність SQLite підтверджено за кодом 3.0.5 та ізольованими тестами.
- Серії Windows 10/10 і 30/30 та 24/24 браузерних сценаріїв вітрини є попередніми прийнятими доказами. Їх не повторювали у фінальному циклі. Кількісні цілі розпізнавання на реальній медіатеці залишаються відкритими. [Windows](WINDOWS_PROCESS_CANCELLATION.md) · [Вітрина](SHOWCASE_LAYOUT_FIX.md) · [Розпізнавання](RECOGNITION_FINALIZATION.md)
- Race detector пропущено. `CGO_ENABLED=0`, GCC відсутній у PATH. Системні компоненти не встановлювалися.

[Готовий текст GitHub Release](GITHUB_RELEASE_3_1_0.md)
