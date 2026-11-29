# UI/UX покращення MovieList 3.0.0

Дата: 2026-11-29. Вітка: `main` (HEAD на старті `96974a4daddc02218d05906eda06a24e92222380`).

## 1. Мета

Два локальні UX-покращення без змін алгоритмів розпізнавання, AI fallback і TMDB search:

1. Кнопка «Підтвердити» на картці фільму для записів із `TmdbID > 0` та `NeedsReview = true` — один клік знімає `needs_review` без TMDB API, AI inference, повторного recognition чи модального вікна.
2. Керування порядком AI-моделей (Gemini/Groq): вибір рядка кліком + одна пара кнопок ↑ ↓ праворуч від заголовка списку (поза прокручуваною областю) замість кнопок у кожному рядку.

## 2. Виявлена поточна реалізація

- Картки бібліотеки рендерить `renderLibrary()` у `frontend/src/main.js`; індикатор `needsReview(movie)` (`!movie.tmdb_id || movie.needs_review`) показує бейдж `.library-review-badge` у `.library-poster`.
- «Варіанти» — `SearchTMDBCandidates` + `ConfirmTMDBCandidate` у інспекторі редактора. `ConfirmTMDBCandidate` (`app.go`) завжди робить TMDB `GetDetails` і перезаписує метадані через `applyTMDBToMovie` — тому для швидкого підтвердження її використати не можна.
- Стан review зберігається в SQLite: `movies.needs_review`, `movies.review_reason` (`internal/storage/storage.go`); запис із `TmdbID = 0` завжди має `needs_review = 1` (`normalizedNeedsReview`).
- Сторінка моделей — `frontend/src/model-tables.js` (`createModelTables`), два стовпці Gemini/Groq; кожен вибраний рядок мав власні ↑ ↓; збереження порядку — `SetProviderModels(provider, names)` → `app_state.selected_<provider>_models` (`app_models.go`).

## 3. Змінені файли

| Файл | Зміна |
| --- | --- |
| `internal/storage/storage.go` | Новий `DB.ConfirmMovieReview` — атомарний guarded UPDATE лише `needs_review`/`review_reason` |
| `app_confirm.go` (новий) | `App.ConfirmMovieReview(filename, expectedTmdbID, expectedMediaType)` → оновлений `*storage.Movie`, подія `movie-updated` |
| `app_confirm_test.go` (новий) | 8 Go-тестів нового шляху |
| `frontend/wailsjs/go/main/App.js`, `App.d.ts` | Біндинг `ConfirmMovieReview` у форматі generated Wails |
| `frontend/src/main.js` | Імпорт `ConfirmMovieReview`, кнопка «Підтвердити» на картці, обробник `confirmMovieIdentity` |
| `frontend/src/model-tables.js` | Вибір рядка, ↑ ↓ у заголовку стовпця, черга збережень, Alt+↑/↓, scrollIntoView вибраного |
| `frontend/src/model-tables.test.mjs` | Переписані тести нової поведінки |
| `frontend/src/style.css` | `.library-confirm`, `.model-order-controls`, `.model-row-selected`, `position: relative` для `.library-movie` |
| `docs/architecture/WAILS_UI_CONTRACTS.md` | Рядок у таблиці Bridge про `ConfirmMovieReview` |

## 4. Підтвердження TMDB identity

Backend (`app_confirm.go` + `storage.ConfirmMovieReview`):

- Один SQL `UPDATE movies SET needs_review = 0, review_reason = '' WHERE filename = ? AND tmdb_id = ? AND COALESCE(media_type,'') = ? AND needs_review = 1` — атомарно, перевіряє існування запису, валідність і актуальність identity (захист від stale UI snapshot), інші поля не зачіпаються.
- `RowsAffected = 0` розбирається окремо: запис відсутній → помилка; `tmdb_id <= 0` → помилка; identity змінилась → помилка; вже підтверджено → ідемпотентний успіх (повторне підтвердження без помилки).
- Помилка SQLite повертається як є (`confirm review %q: %w`).
- Без TMDB/AI/recognition: метод не звертається до `tmdbClient`/`aiClient`. Після успіху емітить `movie-updated {filename, tmdb_id}` (наявний контракт подій).

UI (`main.js`) — кнопка «Підтвердити» розміщена всюди, де показано індикатор потреби перевірки, лише при `movie.tmdb_id > 0 && movie.needs_review`, і завжди безпосередньо поруч із самим індикатором (пігулка-пігулка, без зміни рядків дій):

- картка бібліотеки: `.library-confirm` зліва зверху постера (бейдж «Перевірити» — справа зверху; кнопка винесена на рівень картки, бо `<button>` не може лежати всередині `<button class="library-open">`);
- інспектор редактора: `.inspector-confirm` у мета-ряду відразу після пігулки статусу «Потребує перевірки: …» (рядок дій «Знайти варіанти / Виправити запис / Видалити» не змінюється);
- картка перегляду (панель «Перегляд»): `.movie-confirm` у `.movie-status-row` поруч із бейджем «Потребує перевірки».
- Клік: `stopPropagation` (картка не відкривається), подвійне натискання заблоковане (`confirmingReviewFilenames` + `disabled`), далі `ConfirmMovieReview(filename, tmdb_id, media_type)`; локально оновлює `allMovies`, перерендерює бібліотеку/редактор/інспектор/картку перегляду, оновлює статистику. Помилка → `alert` із текстом помилки, кнопка повертається в активний стан із початковим підписом, екран не показує неправдивий стан. Після успіху бейдж/індикатор і кнопка зникають (умова рендеру).
- «Варіанти» (`SearchTMDBCandidates`/`ConfirmTMDBCandidate`) не змінено і залишаються потрібними, коли identity треба саме змінити.

## 5. Керування порядком AI-моделей

`frontend/src/model-tables.js`:

- Пер-row кнопки ↑ ↓ прибрано. Одна пара ↑ ↓ у заголовку кожного стовпця (`model-order-controls` поруч із «Запитати доступні моделі`) — заголовок поза `.folder-table-scroll`, тому панель завжди видима при прокрутці.
- Клік по рядку (чи Enter/Space на фокусованому рядку) вибирає модель; вибір зберігається за назвою (`selectedModel`), одна модель на список, списки Gemini/Groq незалежні. Вибраний рядок — `.model-row-selected` (підсвічування темної теми). Checkbox має `stopPropagation` і не змінює вибір; його `change` зберігає попередню семантику ( додати/прибрати модель і одразу зберегти).
- ↑ ↓ переміщують вибрану модель у `current` на одну позицію через наявний `moveModel` і зберігають через `SetProviderModels`. Кнопки неактивні без вибору, ↑ — для першої, ↓ — для останньої; граничні кліки не запускають збереження.
- Швидкі натискання: усі мутації ставляться в per-провайдер чергу (`queue`), мутація обчислюється від актуального `current` у момент виконання — 5 швидких кліків ↑ дають 5 послідовних коректних збережень без втрат. Кнопки ↑ ↓ навмисно не блокуються під час збереження. Помилка `SetProviderModels` → статус із помилкою, `current` не змінюється, чекбокси перерендерюються з фактичного стану.
- Після кожного рендеру вибраний рядок підтримується у видимій області через `scrollIntoView({block:'nearest'})` — прокрутка не стрибає на початок.
- Після «Запитати доступні моделі» вибір зберігається, якщо модель ще є у списку, і скидається, якщо зникла.
- Alt+↑ / Alt+↓ (document keydown, без altKey-конфліктів у наявному коді) переміщують вибрану модель активного списку; у текстових полях/textarea/select — ігнорується. Drag & Drop не реалізовано (за вимогою).

## 6. Використані backend API

- Новий: `App.ConfirmMovieReview(filename string, expectedTmdbID int, expectedMediaType string) (*storage.Movie, error)` + біндинги `frontend/wailsjs/go/main/App.js`/`App.d.ts`.
- Наявні без змін: `GetMovies`, `GetStats`, `SetProviderModels`, `GetModelSelections`, `GetAIModelCatalog`, `GetGroqModelCatalog`, `ConfirmTMDBCandidate`, `SearchTMDBCandidates`, подія `movie-updated`.
- `ConfirmTMDBCandidate` свідомо НЕ використано для швидкого підтвердження: він перезавантажує деталі TMDB і перезаписує метадані.

## 7. Результати тестів

Усі запуски — у цьому середовищі (Windows, Go 1.27.1, Node v24.19.0):

- `go test -timeout 900s ./...` → `ok movielist-app 305.944s` та `ok` для всіх `internal/*`, `EXIT=0`, `FAIL` — 0. У т.ч. нові: `go test -run TestConfirmMovieReview -v .` — 8/8 PASS (успішне підтвердження зі збереженням метаданих, ідемпотентність, `TmdbID=0`, відсутній запис, stale identity за tmdb_id і media_type, невалідні аргументи, помилка SQLite після `db.Close()`, подія `movie-updated`).
- `go vet ./...` → без зауважень. `gofmt -l` для змінених Go-файлів → порожньо. `go build ./...` → успіх.
- `cd frontend && npm test` → усі suite passed (about dialog, settings menu, folder table, config editor, metadata popover, model table interaction, frontend state, version sync). `model-tables.test.mjs` перевіряє: початкові disabled-кнопки, запит каталогу, вибір рядка, 3 швидких ↑ (2 збереження, межа без запису), вибір зберігається за ім'ям, ↓, checkbox без зміни вибору, помилка save → відновлення чекбокса і стану, скидання вибору при зникненні моделі, незалежність Gemini/Groq, Alt+↑/↓.
- `cd frontend && npm run build` (vite build) → успіх, 17 modules transformed.

## 8. Неперевірені сценарії

- Ручний запуск Windows/Wails UI не виконувався — перевірено лише Node-тестами з fake DOM, vite build і Go-тестами. Візуальне розміщення кнопки на картці та sticky-поведінку панелі ↑ ↓ у реальному вікні варто перевірити вручну (DESIGN_CHECKLIST).
- Повний `RunScan` на реальній медіатеці не запускався; поведінка «після повторного RunScan NeedsReview не повертається в true без причини» перевірена на рівні коду (merge-upsert і `normalizedNeedsReview` не змінювалися) та наявних тестів scan-suite, але не новим live-прогоном.
- Збереження порядку моделей «після перезапуску» — через той самий механізм `app_state.selected_<provider>_models`, що й раніше; покрито наявними тестами `SetProviderModels`/`GetModelSelections`, але перезапуск застосунку як such не емулювався.
- Помилка збереження порядку моделей у реальному UI (наприклад, заблокована БД) — покрито unit-failure у `model-tables.test.mjs`, не live.

## 9. Відомі обмеження

- Кнопка «Підтвердити» доступна на картці бібліотеки, в інспекторі редактора (біля статусу review) та на картці перегляду; у рядках списку редактора (таблиця) її немає — там шлях через інспектор. Розміщення в рядку дій інспектора свідомо відхилено після ручної перевірки: четверта кнопка ламала flex-рядок і «Видалити» відлітало окремим рядком.
- `ConfirmMovieReview` очищає і `review_reason` разом із `needs_review` — це частина review-стану; UI ігнорує reason при `needs_review=false`.
- Alt+↑/↓ працює для «активного» списку (останній, у якому клікали); без жодного кліку — для Gemini.
- Під час виконання одного збереження порядку кнопка «Запитати доступні моделі» та чекбокси тимчасово неактивні (наявна семантика busy); кнопки ↑ ↓ залишаються активними для серійного переміщення.
- Wails-біндинги оновлено вручну у форматі generated-файлів (wails CLI у цьому середовищі не запускався); при наступному `wails generate` мають згенеруватися ідентично.

## 10. Підсумковий результат

**ACCEPT** — обидва UX-покращення реалізовані в межах задачі, без змін алгоритмів розпізнавання/fallback/TMDB search, усі автоматичні перевірки зелені. Ручна перевірка у Wails-вікні — єдиний відкритий пункт (див. розділ 8).
