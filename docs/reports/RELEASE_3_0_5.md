# MovieList 3.0.5

03.12.2026. **ACCEPT для оновлення версії та production-збірки Windows amd64.** Базова ревізія `b3c32bc88694cfce2dbbce1d1521861143590390`, вихідне робоче дерево чисте. HEAD після збірки збігається з базовою ревізією.

Версію змінено в `internal/version/VERSION`. `build.ps1` синхронізував `wails.json`, `frontend/package.json`, обидва поля версії в `frontend/package-lock.json` і заголовок у `frontend/index.html`. Під час збірки Wails оновив контрольну суму `frontend/package.json.md5`.

У `CHANGELOG.md` описано звірку лічильників Stage 1.2 і збереження редакторської підказки Stage 2.1 B1 між запусками. У `ROADMAP.md` призупинено B2/B3 з вердиктом **PARTIAL**, фікстурами та залишком 491 спроби TMDB. Погоджений Stage 2.2 додано в чергу без початку виконання. Stage 1 має **ACCEPT**, B1 має офлайн **ACCEPT** і очікує ручного приймання. Stage 2 залишається відкритим зі статусом **PARTIAL**.

| Перевірка | Результат |
| --- | --- |
| `go test ./internal/version` | Пройшла. |
| `npm --prefix frontend test` | Пройшла, включно з тестами синхронізації версії. |
| `powershell -NoProfile -File tools/test_build_metadata.ps1` | Пройшла. |
| `python -B -m unittest discover -s tools -p test_analyze_logs.py` | 9 тестів пройшли. |
| Звірка файлів | Джерело, похідні поля й заголовок у `frontend/dist/index.html` містять `3.0.5`. Перевірено UTF-8/LF, цілі посилань і `git diff --check`. |
| `.\build.ps1 -WailsArguments @('-platform', 'windows/amd64')` | Пройшла. Wails CLI і модуль 2.16.0, Go 1.27.1, Node 24.19.0, npm 11.17.0. Стандартний кеш Go був недоступний для запису, тому повторний прогін використав тимчасовий кеш. Go та npm працювали без мережевого доступу до реєстрів залежностей. |

Готовий файл `build/bin/movielist-app.exe`, 27 982 848 байтів. PE-ресурс містить `FileVersion=3.0.5` і `ProductVersion=3.0.5`, числові поля обох мають значення `3.0.5.0`. `go version -m` підтвердив `GOOS=windows`, `GOARCH=amd64`, тег `production` та linker metadata `linkedRevision=b3c32bc88694cfce2dbbce1d1521861143590390`, `linkedDirty=true`. SHA у метаданих ідентифікує базовий коміт. SHA-256 саме цієї збірки `660e27361e06c8c7bc7d0969dd83bf8ba2c3b76832a04ff8c50d56cdb2dd5c48`.

Перевірки цього випуску охоплюють версію, артефакт збірки та аналізатор. Готовий застосунок не запускався. Зовнішніх API, робочої БД і ручних сценаріїв у цій перевірці не використовували. Функціональна логіка, SQLite-схема й алгоритми залишаються на контрольній ревізії.
