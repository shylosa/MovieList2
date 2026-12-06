# Roadmap MovieList

Погоджена черговість робіт. Закриття етапу потребує доказів для його критеріїв і приймання користувачем.

Реалізацію погодженої модернізації та передрелізний аудит завершено в контрольній ревізії `3e43233e2ed07994686adf71cd387aaf93d65ce5`. Технічну готовність 3.1.0 фіксує [звіт випуску](docs/reports/RELEASE_3_1_0.md). Вердикти нижче описують фактичні результати кожного етапу. Приймання власником на реальній медіатеці, live-локалізація та нативна перевірка WebView2 залишаються відкритими.

Адресне виправлення сумісності Gemini після 3.1.0 пройшло офлайн A/B. Live-сумісність нових моделей і чинного резерву відкрита. [Звіт про сумісність Gemini](docs/reports/GEMINI_MODEL_COMPATIBILITY.md)

Адресне виправлення ручного пошуку відокремлює штатне завершення без змін від технічного збою. Редактор і «Активність» показують короткий результат, причини відмови від текстового збігу зберігаються в JSONL. Нативне приймання відкрите. [Звіт ручного виправлення](docs/reports/MANUAL_RECOGNITION_ERROR_REPORTING_FIX.md)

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
   - **Stage 6/7.3 — PARTIAL офлайн.** Додано обмежений автоматичний recovery на основі пошукових форм «Варіантів», послідовну перевірку AI Search із роком і захист стану інспектора. Реальне приймання на 104 файлах і перевірка спостереження з «Ебігейл» у WebView2 відкриті. [Звіт Stage 6/7.3](docs/reports/AUTOMATIC_RECOGNITION_QUALITY_RECOVERY.md)
   - **Stage 6/7.4 — PARTIAL офлайн.** Усунуто відсів доступної форми для OCR-року, додано фінальний recovery після AI propose, статистичний вибір рівнозначних movie і діагностику рішень. Повнота записаних відповідей обмежує оцінку цілей для 104 файлів. [Звіт Stage 6/7.4](docs/reports/RECOGNITION_FINALIZATION.md)
   - **Stage 6/7.5 — REJECT за коректністю.** Незалежне рев’ю відтворило хибні identity без review у бюджеті AI Details та OCR recovery. [Звіт Stage 6/7.5](docs/reports/EARLY_CANDIDATE_PRIORITIZATION.md) · [Незалежне рев’ю](docs/reports/EARLY_CANDIDATE_PRIORITIZATION_REVIEW.md)
   - **Stage 6/7.5.1.** Виправлено порядок Details, оцінку кандидатів поза бюджетом відносно підтвердженого лідера, походження OCR-доказу та діагностику. Реальне приймання на 104 файлах відкрите. [Регресійний звіт та офлайн-вердикт](docs/reports/EARLY_CANDIDATE_PRIORITIZATION_REGRESSION_FIX.md)
4. **Stage 9.1** реалізує зупинку TMDB API в межах поточного скану при 401/403 і зберігає вже підтверджені результати. [Офлайн A/B і вердикт Stage 9](docs/reports/RELIABILITY_HARDENING.md)
5. **Stage 9.2** захищає частково порожні та невизначені джерела, включно з їхніми постерами. Штатне очищення працює для повністю обстежених непорожніх джерел. [Звіт Stage 9](docs/reports/RELIABILITY_HARDENING.md) · [Історичний звіт F1](docs/reports/F1_EMPTY_SCAN_FIX.md)
6. Передавання TMDB-кандидатів до AI. Реалізовано в Stage 6/7, підсумок офлайн-перевірок наведено в звіті.
7. Єдиний AI-контракт і ручне відновлення. Реалізовано перевірку `select` і `propose`, B1/B2/B3, обмежену pagination та виправлення з картки. Реальне приймання відкрите. [Звіт Stage 6/7](docs/reports/AI_RECOGNITION_AND_MANUAL_RECOVERY.md)
8. Комплексне приймання та випуск MovieList 3.1.0.
   - **Stage 10.1 — ACCEPT офлайн.** Історичний NO-GO стосувався ревізії `6e6d59e`. Регресії цілісності фонового confirm, приватності вітрини та атомарної заміни діапазону Sheets закрито в Stage 10.2. [Незалежна верифікація](docs/reports/pre-release-audit/CODEX_VERIFICATION.md)
   - **Stage 10.2 — історичний PARTIAL.** F01–F07 виправлено й перевірено офлайн. `TestPagesProcessTreeCancellation` падав на тодішньому контролі та робочому дереві. Причину усунуто в Stage 10.3. [Передрелізні виправлення](docs/reports/PRE_RELEASE_FIXES.md)
   - **Stage 10.3 — ACCEPT офлайн.** Windows Git-процеси Pages ізольовано в Job Object. Підтверджено завершення helper і cleanup клону після cancellation. Адресний тест пройшов 10/10, повний Go suite і Wails-збірка пройшли. Нативне приймання 3.1.0 власником відкрите. [Windows Process Cancellation](docs/reports/WINDOWS_PROCESS_CANCELLATION.md)
   - **Верстка HTML-вітрин — ACCEPT офлайн.** Виправлено list-mode і підтверджено 24/24 браузерних сценаріїв на тимчасових фікстурах. [Звіт виправлення](docs/reports/SHOWCASE_LAYOUT_FIX.md)
   - **Stage 8 — українська локалізація, ACCEPT офлайн.** Виправлення охоплює пакетний переклад і точкове «Оновити метадані» для каталогізованих творів. Реальне приймання перекладу власником відкрите. [Офлайн-перевірки Stage 8](docs/reports/UKRAINIAN_LOCALIZATION_FIX.md)

Стан відкладених і спростованих знахідок за [незалежною верифікацією](docs/reports/pre-release-audit/CODEX_VERIFICATION.md) та [Stage 10.2](docs/reports/PRE_RELEASE_FIXES.md#стан-f01f13).

| ID | Стан |
| --- | --- |
| F08 | Відкладено байтові ліміти HTTP-відповідей. |
| F09 | Відкладено ротацію журналу. |
| F10 | Відкладено нормалізацію історичного whitespace у bindings і звіті. |
| F11 | Підтверджено два місця виклику frontend loaders. Подвійний штатний запуск у runtime залишається непідтвердженим. |
| F12 | Досяжність заявленого nil dereference спростовано для описаного маршруту. |
| F13 | Відкладено видалення невикористаних policy helpers. |

Опціональний `internal/mediainfo` розглядається після реального приймання, якщо власник підтвердить потребу. Мета полягає у визначенні тривалості за неоднозначності кандидатів. Початкові формати MKV, MP4 та AVI. Реалізація pure Go з обмеженим читанням метаданих контейнера, без декодування відео, сторонніх EXE, DLL і CGO. Тривалість може доповнити інші ознаки для перевірки identity.

Оптимізація harness виконана окремо від цієї черги. [Звіт](docs/reports/HARNESS_OPTIMIZATION.md)
