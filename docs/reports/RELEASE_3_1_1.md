# Підготовка MovieList 3.1.1

Дата перевірки 2026-12-06. Початковий стан `main...origin/main` чистий, HEAD `d851dc7bcde93e3361c36208999f825b39ddf953`, версія 3.1.0. Після стабільної ревізії `7ca36707fed39a5557f5b4970cb10ebff3162160` є два погоджені коміти `93ceec3` і `d851dc7`. Локального тегу `v3.1.1` немає. Перевірка віддаленого тегу входить до команд публікації власника.

Версію змінено в `internal/version/VERSION`. `build.ps1` синхронізував `wails.json`, `frontend/package.json`, `frontend/package-lock.json` та HTML title у `frontend/index.html`. Wails оновив `frontend/package.json.md5`. `CHANGELOG.md` описує два виправлення, `ROADMAP.md` фіксує приймання та feature freeze. [GitHub Release Notes](GITHUB_RELEASE_3_1_1.md)

Власник підтвердив нативне приймання ручного виправлення. Підтвердження live discovery Gemini надано в релізному завданні. Офлайн-тести охоплюють контракти generation, фільтрацію, порядок моделей і snapshot. Доступ та generation для окремої моделі з конкретним API key залишаються поза доказами цього випуску. [Gemini](GEMINI_MODEL_COMPATIBILITY.md) · [Ручне виправлення](MANUAL_RECOGNITION_ERROR_REPORTING_FIX.md)

## Перевірки

Go 1.27.1, Wails 2.16.0, Node 24.19.0, npm 11.17.0, Python 3.13.12. Go і npm використали кешовані залежності. Live opt-in вимкнено. Production EXE перевіряється статично.

| Команда або перевірка | Результат |
| --- | --- |
| `go test -json -count=1 -timeout=4m ./...` | PASS, 365 тестів верхнього рівня, 1070 PASS із підтестами, 7 opt-in SKIP, 0 FAIL |
| `go vet ./...` | PASS |
| `npm.cmd --prefix frontend test` | PASS, frontend suite і синхронізація версії |
| `python -B -m unittest discover -s tools -p test_analyze_logs.py` | PASS, 18/18 |
| Metadata та релізні документи | PASS, версія 3.1.1, лише поля версії в JSON, згенерований HTML title, стабільна повторна синхронізація, посилання, UTF-8/LF і збережена історія changelog |
| Portable paths і SQLite | PASS, ізольована переносна інсталяція з чужою CWD і перенесеним каталогом, звичайний `BaseDir` від EXE, міграція Round 24 |
| `git diff --check` | PASS, Git повідомляє про чинне правило `core.autocrlf` для `VERSION`, файл у робочому дереві має LF |

## Перевірочний EXE

`.\build.ps1 -WailsArguments @('-platform','windows/amd64','-m','-trimpath','-nocolour','-v','1')` — PASS. Шлях `build/bin/movielist-app.exe`. PE machine `amd64`, Windows `FileVersion` і `ProductVersion` 3.1.1, вбудований `VERSION` 3.1.1. Режим `production`, теги `desktop,wv2runtime.download,production`. Абсолютний шлях checkout відсутній у бінарнику в ASCII та UTF-16LE.

Розмір 28 788 736 байтів (27,4551 MiB), SHA-256 `C16461ED794A09948DA0E33B7CFD0C073769E3B66A6A13CAD315C46229ED2FA6`. Wrapper передав `git_commit=d851dc7bcde93e3361c36208999f825b39ddf953` і `build_dirty=true`. EXE та `frontend/dist` ігноруються Git.

Для публікації власник має зібрати EXE з чистого релізного HEAD та заново обчислити SHA-256. Нативне приймання стосується погодженого виправлення на контрольній ревізії. Цей EXE перевірено статично, публікація очікує дій власника.

**Офлайн-приймання ACCEPT. Реліз CONDITIONAL GO** після чистої перебудови та перевірки віддаленого тегу. HEAD залишився на контрольній ревізії. Diff обмежено версією, релізними метаданими й документами. Функціональний код, UI, SQLite schema та залежності збережено. Feature freeze діє.
