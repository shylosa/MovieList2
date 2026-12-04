# Roadmap MovieList

Погоджена черговість робіт. Закриття етапу потребує доказів для його критеріїв і приймання користувачем.

1. Observability. **Stage 1 — ACCEPT** за рішенням користувача на підставі Stage 1, Stage 1.1 та Stage 1.2. Історичні офлайн-вердикти й задокументовані обмеження збережено. Ротацію відкладено. [Підсумкове приймання](docs/reports/OBSERVABILITY_IMPROVEMENT.md#підсумкове-приймання-stage-1)
2. Покращення ручного пошуку «Варіанти» та відновлення втрачених кандидатів. Загальний стан Stage 2 **PARTIAL**, закриття етапу відкрите.
   - **Stage 2.1 B1 — ACCEPT.** Офлайн підтверджено збереження підказки Taking Chance між запусками. Журнал production 3.0.5 фіксує збереження, показ, ручне підтвердження та очищення підказки для The Banshees of Inisherin в одній сесії. [Звіт Stage 2.1](docs/reports/MANUAL_CANDIDATE_RECOVERY.md#stage-21) · [Production-доказ](docs/architecture/RECOGNITION_ALGORITHM.md#9-випадки-і-межі-доказів)
   - **Stage 2.1 B2/B3** призупинено з вердиктом **PARTIAL** через стійкий транспортний збій і неповне покриття реальними відповідями. Використано 9 із 500 спроб TMDB, нових відповідей 0, залишок бюджету 491. Фікстури, стенд і журнал спроб збережено для відтворення. [Артефакти експерименту](docs/reports/testdata/manual-candidate-recovery)
   - **Stage 2.2 — Recognition Algorithm AS-IS — ACCEPT.** Власник прийняв опис фактичної поведінки 3.0.5. Матриці охоплюють пошук, верифікацію й деталі, scoring, AI, редактор та стани запису. Межі архівів і журналів зафіксовано в документі. [Recognition Algorithm AS-IS](docs/architecture/RECOGNITION_ALGORITHM.md)
   - **Stage 2.3 — Recognition Algorithm TO-BE — ACCEPT** за рішенням власника. [Recognition Algorithm TO-BE](docs/architecture/RECOGNITION_ALGORITHM_TO_BE.md)
   - **Stage 2.4** завершив окрему дослідницьку фазу.
     - **2.4.1 — H1, TMDB Language Impact Research — ACCEPT.** H1 частково підтверджена. Власник завершив 50 основних і 6 контрольних триплетів. Перша сторінка дала 38/48 еталонів у кожній локалі та їх об’єднанні. Локалізована назва може змінити прийняття того самого ID. [Звіт H1](docs/reports/TMDB_LANGUAGE_IMPACT_RESEARCH.md)
     - **2.4.2 — H3 → H2, Unicode JW та alternative titles — PARTIAL.** Окреме дослідження завершено за рішенням власника. У майбутній реалізації використати rune-based JW із регресійними тестами й чинними порогами, Unicode-aware нормалізацію та захист від exact match порожніх назв. Скорочення alias lookup за варіантами B/C Stage 2.4.2 відхилено. 90 відсутніх GET не збираємо. [Звіт H3/H2](docs/reports/UNICODE_AND_ALTERNATIVE_TITLES_RESEARCH.md)
     - **2.4.3 — H4, H5, H10, Minimal Metadata Retrieval — ACCEPT за критеріями збору й API.** Власник зібрав 21/21 запланованих відповідей із 30 доступних спроб. Результати підтвердили combined Details і паритет двох пар movie/TV. Ефект гібриду C на кінцеві рішення й HTTP перевіряється в Stage 2.6. [Звіт](docs/reports/MINIMAL_METADATA_RETRIEVAL.md)
   - **Stage 2.5 — ACCEPT.** Визначено детермінований гібрид C, відповідальність компонентів, AI-контракт та план перевірок. H6–H9 входять до реалізації відповідних блоків. [Recognition Algorithm Design](docs/architecture/RECOGNITION_ALGORITHM_DESIGN.md)
   - **Stage 2.6 — PARTIAL.** Детермінований маршрут інтегровано й зіставлено з 3.0.5 на наявних повних парах. Решту маршрутів обмежує неповна касета або синтетичний доказ. [Звіт реалізації](docs/reports/RECOGNITION_ALGORITHM_IMPLEMENTATION.md)
   - **Stage 2.6.1 — PARTIAL.** Додано часові бюджети AI, мінімальний підтримуваний thinking та адресні виправлення детермінованого маршруту. Ефект на реальну медіатеку має підтвердити власник. [Звіт](docs/reports/RECOGNITION_PERFORMANCE_RECOVERY.md)
3. Реальне приймання Stage 6/7 дало **REJECT**. Stage 6/7.1 додає відновлення AI-слотів, запис правдоподібного select із review і діагностику порожніх «Варіантів». Приймання на порівнянній медіатеці відкрите. Перевірити AI-чергу, тривалість, TV, identity, review, HTTP, unresolved і ручну роботу. [Звіт Stage 6/7.1](docs/reports/RECOGNITION_RECOVERY.md)
   - **Stage 6/7.2 — PARTIAL офлайн.** Усунуто відхилення AI-назви через допоміжні поля й блокування ручного fallback підказкою B1. Відтворення спирається на історичні AI-об’єкти та наявні касети TMDB. Приймання на медіатеці відкрите. [Звіт Stage 6/7.2](docs/reports/RECOGNITION_STABILIZATION.md)
4. Захист від TMDB request storm при 401/403.
5. Захист від частково порожнього сканування. F1 покриває нульовий загальний результат за наявних записів, а частково порожній обхід є окремим сценарієм. [Звіт F1](docs/reports/F1_EMPTY_SCAN_FIX.md)
6. Передавання TMDB-кандидатів до AI. Реалізовано в Stage 6/7, підсумок офлайн-перевірок наведено в звіті.
7. Єдиний AI-контракт і ручне відновлення. Реалізовано перевірку `select` і `propose`, B1/B2/B3, обмежену pagination та виправлення з картки. Реальне приймання відкрите. [Звіт Stage 6/7](docs/reports/AI_RECOGNITION_AND_MANUAL_RECOVERY.md)
8. Комплексне приймання та випуск MovieList 3.1.0.

Опціональний `internal/mediainfo` розглядається після реального приймання, якщо власник підтвердить потребу. Мета полягає у визначенні тривалості за неоднозначності кандидатів. Початкові формати MKV, MP4 та AVI. Реалізація pure Go з обмеженим читанням метаданих контейнера, без декодування відео, сторонніх EXE, DLL і CGO. Тривалість може доповнити інші ознаки для перевірки identity.

Оптимізація harness виконана окремо від цієї черги. [Звіт](docs/reports/HARNESS_OPTIMIZATION.md)
