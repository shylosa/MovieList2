# Індекс контексту для агента

Застосуйте [AGENTS.md](../../AGENTS.md), виберіть рядок для поточної задачі й прочитайте потрібний розділ. Далі звірте пов’язаний код і тести. Історичні звіти відкривайте для конкретного рішення чи відтворення експерименту. Для наскрізної роботи використовуйте [карту підсистем](../architecture/OVERVIEW.md).

| Джерело | Призначення |
| --- | --- |
| [AGENTS.md](../../AGENTS.md) | Обов’язковий контракт проєкту. |
| INDEX.md | Маршрут до контексту задачі. |
| [architecture](../architecture) | Актуальні архітектурні контракти з посиланнями на код і тести. |
| [DEVELOPMENT.md](../operations/DEVELOPMENT.md) | Збірка, конфігурація й перевірки. |
| [ROADMAP.md](../../ROADMAP.md) | Погоджена черговість робіт. |
| [reports](../reports) | Докази, вердикти та відтворення аудитів й експериментів. |
| [CHANGELOG.md](../../CHANGELOG.md) | Історія змін. |
| [Skills](../../.agents/skills) | Процедури, які підключаються за потреби. |

| Задача | Що відкрити |
| --- | --- |
| Парсер, IMDb, TMDB, scoring, ручне уточнення, Repair | [Алгоритм AS-IS](../architecture/RECOGNITION_ALGORITHM.md), [розпізнавання](../architecture/RECOGNITION.md), [координатор автоматичного розпізнавання R9-A](../../recognition_coordinator.go), [тести пошуку](../../internal/tmdb/search_test.go), [тести ручного уточнення](../../app_updatemovie_test.go) |
| Цільова архітектура розпізнавання Stage 2.3 | [Алгоритм TO-BE](../architecture/RECOGNITION_ALGORITHM_TO_BE.md), [Roadmap](../../ROADMAP.md) |
| Проєкт Stage 2.5 і реалізація Stage 2.6 | [Recognition Algorithm Design](../architecture/RECOGNITION_ALGORITHM_DESIGN.md), [докази combined Details](../reports/MINIMAL_METADATA_RETRIEVAL.md), [Roadmap](../../ROADMAP.md) |
| Gemini, Groq, legacy Grok, quota, локалізація | [Розпізнавання](../architecture/RECOGNITION.md#ai-гіпотеза-та-перевірка), [ліміти та контексти](../architecture/STORAGE_LIFECYCLE.md#межі-запитів-у-коді), [збережений вибір моделей](../../app_models.go) |
| SQLite, джерела, STOP, shutdown, cleanup | [Сховище й життєвий цикл](../architecture/STORAGE_LIFECYCLE.md), [тести SQLite](../../internal/storage/storage_test.go), [тести lifecycle](../../app_lifecycle_github_test.go) |
| Wails API, навігація, події, Редактор | [Контракти Wails і UI](../architecture/WAILS_UI_CONTRACTS.md), [Node suite](../../frontend/src/test-runner.mjs), [ручні сценарії](../../DESIGN_CHECKLIST.md) |
| `.env`, папки й моделі | [Розробка](../operations/DEVELOPMENT.md#налаштування-логи-й-експорт), [контракти Wails](../architecture/WAILS_UI_CONTRACTS.md), [шаблон .env](../../.env.example) |
| Переносність, базовий каталог, постери | [Операційні контракти](../operations/DEVELOPMENT.md#налаштування-логи-й-експорт), [шляхи](../../internal/config/internal_paths.go), [тести конфігурації](../../internal/config/config_test.go), [докази 3.0.2](../reports/PORTABLE_PATHS_3_0_2.md) |
| Реліз, версія, build/dev | [Розробка](../operations/DEVELOPMENT.md), [movielist-build](../../.agents/skills/movielist-build/SKILL.md), [VERSION](../../internal/version/VERSION) |
| Вітрина, Sheets, GitHub Pages | [Розробка](../operations/DEVELOPMENT.md#налаштування-логи-й-експорт), [життєвий цикл](../architecture/STORAGE_LIFECYCLE.md#скасування-й-зовнішні-ефекти), [тести GitHub](../../app_lifecycle_github_test.go) |
| Лог конкретного запуску | [movielist-log-analysis](../../.agents/skills/movielist-log-analysis/SKILL.md), [розпізнавання](../architecture/RECOGNITION.md) або [життєвий цикл](../architecture/STORAGE_LIFECYCLE.md) за подією |
| Вибір перевірок або зміна документації | [movielist-verify](../../.agents/skills/movielist-verify/SKILL.md), [movielist-docs](../../.agents/skills/movielist-docs/SKILL.md), [матриця перевірок](../operations/DEVELOPMENT.md#вибір-перевірки) |
| Алгоритмічний експеримент | [Процедура офлайн A/B](../operations/DEVELOPMENT.md#контрольоване-ab-порівняння), [межі попередніх рішень](../architecture/RECOGNITION.md#межі-алгоритмічних-експериментів) |
| Явно запитане рев’ю | [reviewer](../../.codex/agents/reviewer.toml) або [deep-reviewer](../../.codex/agents/deep-reviewer.toml) з [однойменним workflow](../../.agents/skills/deep-reviewer/SKILL.md) |

[README](../../README.md) містить швидкий старт і приклади виклику Skills. `CHECKLIST.md` може бути відсутнім у checkout. Production-приймання спирається на докази погодженого сценарію. [Ручні сценарії](../../DESIGN_CHECKLIST.md)

Архівні [Round 25 handoff](../../ROUND25_HANDOFF.md), [Deep Review checklist](../../DEEP_REVIEW_CHECKLIST.md), [implementation plan](../../implementation_plan.md) та [датований аудит контексту](../reports/AGENT_CONTEXT_BASELINE.md) відкривайте для історичних питань або перевірки походження висновку.
