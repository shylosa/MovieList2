# Stage 10.3. Скасування дерева Git-процесів у Windows

**ACCEPT офлайн.** Адресний тест пройшов 10/10, Windows-регресія після виходу батьківського процесу пройшла 30/30, повний Go suite і Wails-збірка пройшли.

Контрольна ревізія A — `e7a12539166b01f7c7718fbb1548b0fe75dc5001`, версія 3.0.5. B — робоче дерево. Перевірки 5 грудня 2026 року на Windows 10 22H2/amd64 (19045), Go 1.27.1, Git for Windows 2.45.1. Використано loopback, тимчасову SQLite та локальні Git-репозиторії з `GIT_ALLOW_PROTOCOL=file`. Live TMDB, AI, Sheets і GitHub Pages — 0.

## Першопричина

У наявному обмеженому Windows-середовищі `C:\Windows\System32\taskkill.exe /T /F /PID …` запускається, але повертає exit code 1, порожній stdout і stderr `ERROR: Access denied`. В overlay незміненого тесту це сталося за 73 мс за бюджету 5 с. Контекст `taskkill` лишився активним, а handle батьківського процесу до і після виклику повернув `WAIT_TIMEOUT`. TCP-з’єднання підтвердило, що helper уже працював до cancellation, і залишилось відкритим протягом 8 с після нього. Fallback `Process.Kill` завершує тільки безпосередній процес. Початковий збій відтворено з живим батьківським процесом. Окрема фікстура після його штатного виходу теж відтворила дефект.

У baseline `CommandContext` викликає `Cancel` через watcher. `WaitDelay` production-команди обмежує очікування кореня й I/O, але не завершує пропущені дочірні процеси. Якщо `Wait` уже отримав exit status кореня, watcher може закінчитись до cancellation під час зчитування успадкованих pipes. Старий тест перевіряв живе з’єднання, тому отримане падіння справжнє. Нова фікстура додатково перевіряє Windows process handle. У Stage 10.2 зафіксовано негативні результати на A і B. Mistral зафіксував PASS, проте той прогін не записував exit code і stderr `taskkill`. [Stage 10.2](PRE_RELEASE_FIXES.md) · [Передрелізна перевірка](pre-release-audit/VERIFY.md)

## Рішення

Кожна Windows-команда Pages запускається з `CREATE_SUSPENDED`. Її приєднують до приватного Job Object і відновлюють потік після перевірки його власника. Job успадковують transport і credential helpers, створені в цьому дереві. Cancellation лишається активним до завершення `Cmd.Wait`, включно зі зчитуванням pipes. Під час завершення runner встановлює ліміт нових учасників Job у нуль, отримує список його процесів і чекає сигналу виходу за process handles у межах спільного 2-секундного бюджету. Перед кожним `TerminateProcess` runner перевіряє належність handle до Job. У разі помилки діють `TerminateJobObject` і `KILL_ON_JOB_CLOSE`. Windows використовує наявний `golang.org/x/sys v0.48.0`. Штатний `os/exec` зберігає аргументи, env, combined output і статус Git. Unix виконує попередні `Setpgid` і `SIGKILL` групи. [Windows Job Objects](https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects) · [Ліміт Job](https://learn.microsoft.com/en-us/windows/win32/api/winnt/ns-winnt-jobobject_basic_limit_information) · [TerminateProcess](https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-terminateprocess)

Абсолютний шлях до `taskkill` уже був правильний. Діагностика помилки або довший timeout не розширюють `Process.Kill` на дерево. Повторний обхід за PID також залежить від існування кореня й не охоплює нащадка, який стартував після snapshot. Запуск під Job із наступним відновленням первинного потоку усуває це вікно, зберігаючи штатний запуск через `os/exec`.

Проміжний варіант із `TerminateJobObject` та очікуванням `ActiveProcesses == 0` пройшов адресну десятку. У стрес-прогоні в 3 із 20 повторів handle helper ще не сигналізував вихід після повернення runner. Це обґрунтувало очікування за handle без збільшення тестових timeout. Перший повний suite на проміжному коді вичерпав 240 с на `TestR6AutomaticScanWithoutL2/fresh_no_l2` на тлі паралельних збірок. Фінальний suite виконано окремо від збірок.

Зміни внесено до [runner Pages](../../app_github.go), [Windows](../../app_pages_process_windows.go), [Unix](../../app_pages_process_unix.go), [фікстур Pages](../../app_github_test.go), [Windows-регресії](../../app_pages_process_windows_test.go), [go.mod](../../go.mod) та [ROADMAP.md](../../ROADMAP.md).

## A/B і приймальні перевірки

Незмінений тест A скомпільовано окремо через `go test -c`. Для зіставлення однакових фікстур на A використано тимчасовий Go overlay зі старим `configurePagesGitProcess`, штатним `CombinedOutput` і записом діагностики `taskkill`. B використовує новий production runner. Аргументи тестових бінарів передано окремими рядками. Попередні команди без тимчасового Go cache і з некоректним PowerShell quoting зупинились до входу в тест.

| Сценарій | A | B |
| --- | --- | --- |
| 10 окремих запусків `TestPagesProcessTreeCancellation` | 10 FAIL, `child process survived cancellation` | 10 PASS, активне й раннє скасування |
| Активний helper, однакова фікстура | FAIL після 8 с | PASS, TCP закрито, `Wait` повернувся |
| Cancellation після виходу кореня | FAIL, `exec: canceling Cmd: invalid argument` | PASS, корінь вийшов із кодом 0, активний до скасування helper завершився й Windows handle сигналізує вихід після `Wait` |
| Cancellation після реального локального clone | FAIL, helper живий і `github_pages_cleanup_failed` | PASS, з’єднання закрито, каталог клону видалено |
| Контекст скасований до старту | PASS | PASS, процес не запущено |

| Прогін | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| A, FAIL, секунди | 8.12 | 8.07 | 8.08 | 8.06 | 8.06 | 8.08 | 8.11 | 8.13 | 8.11 | 8.06 |
| B, PASS, секунди | 0.12 | 0.15 | 0.14 | 0.14 | 0.17 | 0.21 | 0.12 | 0.14 | 0.13 | 0.12 |

- `TestPagesWindowsJobAfterParentExit`, `-test.count=30` — 30/30 PASS. Стан Windows handle підтвердив завершення helper у 30 із 30 випадків.
- Тимчасовий тест повторив 20 штатних і 20 скасованих запусків після прогріву. Загальний лічильник handles у першій перевірці зріс зі 170 до 178. Повтор із розподілом за типами об’єктів показав `Process` 0 → 0, `Job` 0 → 0, `Thread` 15 → 16 і `Event` 40 → 41. Усі сценарії виходу helper в цьому прогоні пройшли. [Формат знімка handles](https://ntdoc.m417z.com/process_handle_snapshot_information) · [Визначення типу об’єкта](https://learn.microsoft.com/en-us/windows/win32/api/winternl/nf-winternl-ntqueryobject)
- `go test -json -count=1 -timeout=240s ./...` — 357 PASS, 7 SKIP і 0 FAIL для тестів верхнього рівня. Основний пакет пройшов за 130,606 с. Усі 8 `TestPages*` пройшли, включно зі штатною публікацією, конкурентним push, ізоляцією відмов, shutdown і cleanup. Один пакет без тестів.
- `go vet ./...` — PASS. `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c .` — PASS. Unix runtime у цьому середовищі не перевірено.
- Ізольована збірка Wails 2.16.0 для Windows/amd64 — PASS. У тимчасовій копії виконано `npm --prefix frontend run build` з наявними node modules і `build.ps1` з `-s -skipbindings -platform windows/amd64`. Перша команда запуску wrapper зупинилась через PowerShell path resolution, наступна виявила пропущений `build/icon.go` у копії. Фінальна зібрала EXE 3.0.5, SHA-256 `6EBBD498334AAE7A950E1AA1D3B663E44409643877A4AA71B76C0E91F51113DD`. EXE не запускався.
- `gofmt -l`, `git diff --check`, UTF-8 без BOM, LF і відносні посилання звіту — PASS. HEAD збігається з контрольною ревізією.

Тимчасовий каталог `movielist-stage103-5b638221f9c1442786f884e46d7d6194` містить `baseline.log`, `ab-a.log`, `post-fix-final.log`, `go-suite.jsonl`, `go-suite-final.jsonl`, журнали діагностики handles, Go overlays та ізольований результат збірки.

## Межі

Перевірені нащадки створені локальною фікстурою. Живі credential helpers і зовнішні сервіси не залучалися. Якщо зовнішній Windows Job забороняє вкладене приєднання, запуск повертає помилку до відновлення Git. Десять прогонів покривають адресний критерій Stage 10.3. Нативне приймання MovieList 3.1.0 власником і реліз лишаються окремим етапом.
