# Аудит, частина 3 — Парсинг імен файлів, скоринг TMDB і AI-каскад (MovieList App)

- **Дата аудиту:** 2026-12-11
- **Репозиторій / HEAD:** `main` @ `280122f` (MovieList `3.1.1`)
- **Стан робочого дерева на початку:** `?? docs/audit/` (жодні існуючі файли застосунку не модифікувалися; аудит строго read-only)
- **Межі аудиту:** виключно парсинг імен файлів, визначення `media_type`, транслітерація й пошукові фолбеки (`internal/tmdb/`, `recognition_coordinator.go`, `internal/utils/lang.go`), скоринг кандидатів і водоспад локалізації TMDB (`uk-UA → ru-RU → en-US`, `app_localization.go`, `app_repair.go`), а також каскад розпізнавання й перекладу Gemini → Groq / legacy Grok (`internal/ai/`, `app_models.go`, `app_groq_models.go`).

---

## 1. Виконані перевірки та межі доказів

| Перевірка | Результат | Примітки |
| --- | --- | --- |
| `go test -count=1 ./internal/tmdb ./internal/ai ./internal/utils` | **PASS** | `5.84s` (`tmdb`), `0.60s` (`ai`), `0.05s` (`utils`); офлайн mock-транспорти |
| `go test -count=1 -run "TestR13A\|TestR6\|TestDetectGroupedTV\|TestScanInventoryGroupsEpisodes\|TestLocalization\|TestRepair\|TestRecognition\|TestManualFix\|TestUpdateMovie" .` | **PASS** | `27.43s`; ізольовані тимчасові SQLite-бази та loopback HTTP-сервери |
| `go vet ./internal/tmdb ./internal/ai ./internal/utils .` | **PASS** | 0 попереджень |
| Статична звірка коду, `go-ptn@v1.0.0` у `GOMODCACHE` та read-only `git log` | **Виконано** | Повне трасування всіх гілок `internal/tmdb/*`, `internal/ai/*`, `recognition_coordinator.go`, `app_localization.go` |
| Live API (`MOVIELIST_LIVE_*`), реальна `movies.db`, `.env`, приватні логи | **Не виконувалося** | Суворе дотримання read-only меж `AGENTS.md` |

---

## 2. Трасування пайплайна та звірка архітектурних інваріантів

### 2.1. Строгий пайплайн парсингу, типів і пошукових фолбеків (`internal/tmdb/`)

1. **Парсинг і групове визначення серіалу:**
   - `ParseFilename` (`internal/tmdb/parser.go:41-187`) знімає один кінцевий суфікс зі списку `reExt` (`.mkv`, `.mp4`, `.avi`, `.mov`, `internal/tmdb/search.go:815`), витягує маркери `{tmdb-...}` (`reTMDB`, `:36`) і IMDb ID (`reIMDB`, `:38`) з basename та несезонної батьківської папки (`:49-79`, із захистом кореня колекції `isScanRootParent` у `internal/tmdb/file_recognition.go:124-132`), прибирає мовні теги `reLangTag` / `reNakedLang` (`[2xUkr,Eng]`, `3xRus`, `:81-82`), фіксує явні серіальні маркери `reSeason` (`StrictTV`, `:84-85`), обрізає технічний хвіст після року (`trimTechnicalReleaseTail`, `:91`), нормалізує OCR-нулі в році (`2O09` → `2009`, `:104`), викликає `ptn.Parse(nameForPTN)` (`:127`) та дочищає залишки `cleanResidual` (`:168`).
   - Під час автоматичного скану `runTMDBScan` (`recognition_coordinator.go:146-156, 220-233`) додатково викликає `detectGroupedTV` (`:282-337`) над усіма `MainVideos` кожної підпапки: за сильного маркера або слабких числових номерів епізодів (сусідні `n, n+1` або `>= 5` різних номерів одного шаблону поза коренем джерела) примусово встановлює `MediaType = "tv"`, `StrictTV = true`, `UseParentTitle = true` (див. знахідку **H-1** щодо одиночних епізодів і ручних потоків).
2. **Пріоритет зовнішніх ID та IMDb `/find`:**
   - У `fileRecognition.recognize()` (`internal/tmdb/file_recognition.go:228-267`) конфлікт кількох зовнішніх ID або конфлікт типу з `StrictTV` негайно завершує розпізнавання термінальним `unresolved` (`external_id_conflict` / `external_id_type_conflict`) без звернення до ШІ.
   - Наявний `IMDBID` викликає `findIMDb` (`file_recognition.go:577-600`: `GET /3/find/{imdb_id}?external_source=imdb_id&language=uk-UA`) і верифікує знайдений typed ID через `r.verify(explicit, "")`. Якщо `/find` дав чистий промах (0 результатів), виконується детермінований пошук за назвою; якщо й він не знайшов переможця, `Lookup()` (`file_recognition.go:216-218`) виставляє `decision.unresolved = "imdb_unresolved"`, що **блокує перехід до AI-черги** (`recognition_coordinator.go:397-403`) відповідно до `AGENTS.md`.
3. **Виключно типізований пошук (`/search/movie`, `/search/tv`, ніколи не `/search/multi`):**
   - Усі автоматичні, recovery, AI-верифікаційні та редакторські пошуки проходять через `readTypedPage` (`internal/tmdb/search.go:371-405`), який звертається виключно до `/3/search/movie` (параметр `year`) або `/3/search/tv` (параметр `first_air_date_year`; для автоматичного TV-пошуку рік епізоду/файла не передається, `file_recognition.go:395-397`). Входжень `/search/multi` у кодовій базі **0**. Пошукові спроби дедуплікуються в межах одного файла за ключем `(kind, lower(trim(query)), locale, year)` у `r.searched` (`file_recognition.go:404-407, 475-478`), без міжфайлового кешу.
4. **Транслітерація (поліграфи/диграфи перед одиночними символами) та каскад фолбеків:**
   - Конвертер латиниця → кирилиця `latinToCyrillic` (`internal/tmdb/client.go:312-382`) перебирає вікно `for width := min(4, len(runes)-i); width >= 2; width--` по `transliterationMap` (`shch`/`sch` → `щ`, `lja`/`nja`..., `sh`/`ch`/`zh`/`kh`/`ts`/`ya`/`ju`/`yo`/`ej`/`ck`, із суфіксним обмеженням `transliterationSuffixOnly` для `yi`/`yj`/`ij`/`iy`/`yy`) **суворо перед** одиночними символами `monographMap` та застосовує скомпільований `cyrillicReplacer` (`client.go:648-661`). Евристичний поріг слов’янського трансліту `isLikelySlavicTransliteration` (`client.go:384-429`) вимагає `score >= 4`.
   - Зворотний конвертер кирилиця → латиниця `utils.CyrillicToLatin` (`internal/utils/lang.go:72-139`) обробляє подвоєні приголосні `cyrToLatDoubles` (`"тт" → "tt"`, `"Скарпетта" → "Skarpetta"`) перед одинарними `cyrToLatSingles`. Історичний безумовний пошуковий каскад кирилиця → латиниця було вилучено за вердиктом REJECT у Stage 2.6 (`RECOGNITION.md:36`); у чинному `HEAD` крос-скриптове зіставлення виконується локально через `commonScriptTitle` (`recognition_rank.go:48-81`, де виявлено критичне пошкодження **C-1**), а обмежений пошуковий recovery (`recoverTitle`, `internal/tmdb/recognition_recovery.go:48-152`) виконує до `recoverySearchLimit = 4` логічних Search для максимум 2 форм `manualReverseSpellings`.
   - Фолбек за батьківською папкою (`file_recognition.go:319-337, 532-548`) захищений від службових каталогів (`genericParentDirs`), суто цифрових назв, дублювання `CleanTitle` та виходу за межу кореня джерела (`isScanRootParent`, `search.go:762-779`). Після нього за потреби виконуються opposite-type пошук (`file_recognition.go:353-369`, лише коли `!StrictTV && ExplicitType == ""` і немає `hasVerifiedExact`) та мовний фолбек `uk-UA → ru-RU` (`file_recognition.go:371-377`).

### 2.2. Скоринг кандидатів TMDB та водоспад метаданих (`uk-UA → ru-RU → en-US`)

| Аспект / інваріант | Фактична реалізація у `HEAD` (`3.1.1`) | Статус |
| --- | --- | --- |
| Ваги скорингу та жорстке відхилення без доказу назви (`titleScore == 0`) | Stage 2.6 замінив адитивний `scoreResult` в автокаскаді на ординальну шкалу класів `titleEvidence` (`file_recognition.go:42-53`, `recognition_rank.go:16-45`): `titleNone (0)` < `titleFuzzy (1, JW > 0.85)` < `titlePartial (2)` < `titleNear (3, JW > 0.90)` < `titleStrong (4, JW > 0.95)` < `titleTransliterated (5)` < `titleExact (6)` < `titleIMDb (7)`. Кандидати з `proof.class == titleNone` (та все нижче `titleStrong`/`titleExact`) **жорстко відхиляються** в `choose()` (`recognition_rank.go:490-493`, `insufficient_title_evidence`) незалежно від збігу року чи популярності. У ручному `SearchExactTitle` (`search.go:670-674`) `manualCandidateScore` повертає `0, 0, false` при відсутності exact-збігу назви. Історичні константи `Score*` у `models.go:100-121` залишилися мертвим кодом (**L-1**). | **Дотримано (із зауваженнями M-3, L-1)** |
| Предметні пороги після typed Details (рік, країна, FLPR, `vote_count`) | Рік для `movie` (`yearClass`, `recognition_rank.go:413-427`): `Δ<=1` сумісний, `Δ==2` дає `NeedsReview` (`year_conflict`), `Δ>=3` жорстко відхиляється (`year_mismatch`). Країна (`countryPolicy`, `recognition_metadata.go:127-148`): суто `"RU"` з роком `<=0` або `>=2010` блокується термінальним `production_country_ru`. FLPR (`:446-461`): повнометражний фільм (`>=60` хв) витісняє короткометражку (`<40` хв); прийнятий `1..59` хв отримує `short_runtime` review. Неточний `titleStrong` приймається без review лише за `JW >= 0.97`, `>=10` значущих рун, збігу цифр, точного року й `runtime >= 60` (`strongIndependentMovieProof`, `:676-681`). Статистичний лідер `voteTiebreaker` (`recognition_votes.go:82-136`) вимагає `votes >= 100` та переваги `>= 10x` над кожним конкурентом (включно з неперевіреними кандидатами поза бюджетом 3 Details). | **Дотримано** |
| Водоспад деталей `uk-UA → ru-RU → en-US` і ранній вихід | `catalogMovieDetails` (`details.go:172-280`) та `catalogTVDetails` (`:287-392`) повторно використовують вже завантажений `uk-UA` root без другого GET (`:186, 301`), далі за потреби запитують `ru-RU` та `en-US`. Пріоритет fallback для назви — `en-US → ru-RU`, для опису — `ru-RU → en-US` (`selectCatalogLocalization`, `localization.go:87-118`). Виявлено дефект раннього виходу на `uk-UA`, коли `titles["ru-RU"]` ще порожній (**H-3**). | **Частковий дефект (H-3)** |
| Обхід Gemini за валідної української `TitleUA` з TMDB | Якщо і `TitleUA`, і непорожній `Plot` мають довірену українську локалізацію (`trustedLocalizationText` == `true`, `app_localization.go:59-66`), `movieInfoNeedsTranslation` (`recognition_coordinator.go:708-715`) та `needsStoredLocalization` (`app.go:1928-1935`) повертають `false` — запис **повністю оминає ШІ** (`0` викликів Gemini/Groq/Grok). Якщо `TitleUA` валідна українська, а перекладу потребує лише `Plot`, `localizationInput` (`app_localization.go:70-75`) залишає `item.Title = ""` (не передає `TitleUA` на переклад), а `prepareLocalizationUpdate` фіксує `trusted_title_preserved` (`:133, 162-165`), ніколи не перезаписуючи українську назву TMDB відповіддю ШІ. | **Дотримано (окрім дефекту H-3 та логу L-1)** |
| Збереження назви за відсутності української локалізації | За збою/таймауту/відсутності ШІ `prepareLocalizationUpdate` (`app_localization.go:155-165`) зберігає fallback-назву TMDB (`en-US` / `TitleEN`) без встановлення `localization_fingerprint`. Якщо ШІ повертає оригінал без змін, `preservableOriginal` (`:89-111`) дозволяє завершити локалізацію (`original_preserved`) лише для числових назв, коротких акронімів (`2–3` літери або акронім із цифрами) та стилізацій із внутрішнім регістром (`<=16` символів); звичайні іншомовні фрази отримують статус `untranslated` і лишаються відкритими для повторної спроби. | **Дотримано (із зауваженням H-3 для `root == nil`)** |

### 2.3. AI-каскад, верифікація гіпотез, `ai_resolutions` та квотний захист (`internal/ai/`)

| Аспект / інваріант | Фактична реалізація у `HEAD` (`3.1.1`) | Статус |
| --- | --- | --- |
| Використання SDK `google.golang.org/genai` (без сирого HTTP) | І генерація (`client.Models.GenerateContent` із `genai.GenerateContentConfig`, `ResponseMIMEType: "application/json"`, `ResponseSchema`, `ThinkingConfig` у `internal/ai/gemini.go:164-191, 229-248, 461-474`), і отримання каталогу моделей (`genClient.Models.All(ctx)` у `app.go:528-533`) працюють виключно через офіційний SDK `google.golang.org/genai` (`BackendGeminiAPI`). Сирих HTTP-запитів до Gemini немає. | **Дотримано** |
| Централізована валідація відповідей ШІ (замість LLM `confidence`) | У `recognition-v2.2` (`internal/ai/recognition.go:55-66`, `internal/ai/recognition_response.go:146-421`) самооцінку `confidence` замінено дискретними діями `select`, `propose`, `reject_all`, `abstain`. Централізований декодер відхиляє дублікати ключів JSON, невідомі/дубльовані `request_id`, суперечливі поля, керівні символи або `>240` рун у `search_title`, порушення `StrictTV` та `candidate` поза whitelist файла (`candidate_not_in_whitelist`), дозволяючи 1 технічний дозапит підмножини (`ai_missing_slots_fallback`, `recognition.go:114-141`). | **Дотримано** |
| Jaro-Winkler верифікація проти TMDB (еволюція `geminiTMDBVerifyMinJW`) | Історичний поріг `geminiTMDBVerifyMinJW = 0.85` (R10-A) у Stage 6/7 посилено в `VerifyHypothesis` (`internal/tmdb/recognition_ai.go:166-441`): назва від ШІ слугує лише для пошуку ID і виключається з доказів файла (`independentAIProof` бере тільки поля typed Details, `alternative_titles` і `translations`, `:617-619`). Для автоматичного запису identity вимагається `titleExact`, `titleTransliterated` (movie `>=60` хв, рік `<=±1`) або `strongIndependentMovieProof` (`JW >= 0.97`, `>=10` значущих рун, збіг цифр, точний рік, `runtime >= 60`). Слабші збіги (зокрема `0.85..0.95` або `titlePartial`) не записують identity, а формують щонайбільше одну редакторську підказку `B1` (`movies.review_candidate`) із причиною `filename_title_unverified` (`:429-430`). | **Дотримано (із дефектом M-3)** |
| Кешування L2 у `ai_resolutions` | **Свідомо вимкнено в R6 згідно з `AGENTS.md`:** таблиця `ai_resolutions` створюється/мігрується в `internal/storage/storage.go:46-48, 186-196, 249-252` виключно для зворотної сумісності схеми наявних БД. Жодних робочих читань, записів чи очищень у коді немає (`recognition_coordinator.go:419-422`), що захищено регресійним набором `app_r6_l2_test.go`. Відновлення L2-кешу заборонене `AGENTS.md`. | **Дотримано за контрактом R6 / `AGENTS.md`** |
| Резервний каскад, `quotaLocked`, `grokLimiter` (30 RPM, burst=1), `ReasoningEffort`, чистий JSON | Лімітер Gemini — `rate.Every(4*time.Second)`, `burst=1` (15 RPM, `gemini.go:85`); спільний лімітер резерву `grokLimiter` — `rate.Every(2*time.Second)`, `burst=1` (30 RPM, `gemini.go:87`), застосовується і до Groq (`groq.go:53-57`), і до legacy xAI Grok (`grok.go:53-57`). Пріоритет резерву: Groq (`GROQ_API_KEY`) → legacy Grok (`GROK_API_KEY`, дефолт `grok-3-mini`) лише за відсутності Groq (`gemini.go:491-499`). Виявлено суперечність `ReasoningEffort` (`"none"` vs `"low"`), жорстке 15-секундне обрізання бюджету резерву (**H-4**), вразливості `cleanJSON` і відсутність інструкції без markdown у `recognitionPrompt` (**M-1**) та асиметрію `quotaLocked` (**M-2**). | **Виявлено дефекти (H-4, M-1, M-2, L-2)** |

---

## 3. Знахідки (за критичністю)

### Critical

#### C-1. Пошкодження таблиці `phoneticForms` (mojibake `"??"` / `"?"` замість `šč` / `č` / `š` / `ž`) ламає крос-скриптову верифікацію `commonScriptTitle` і спотворює всі назви зі знаком питання

- **Локація / символи:** `internal/tmdb/recognition_rank.go:48-81` (`commonScriptTitle`, `phoneticForms`, `phoneticTitle`), внесено в коміті `3edc89d2` (`Recognition Pipeline Finalization (Stage 6/7)`).
- **Першопричина (підтверджено кодом та `git log -S phoneticForms -p`):**
  1. У `internal/tmdb/recognition_rank.go:71-75` глобальний `strings.NewReplacer` містить пошкоджені ASCII-символи `'?'` (`0x3F`) на місці чеських/хорватських/ISO-9 діакритиків `šč`, `č`, `š`, `ž`:
     ```go
     // internal/tmdb/recognition_rank.go:71-75
     var phoneticForms = strings.NewReplacer(
         "shch", "sch", "??", "sch", "chj", "ch", "?", "ch", "?", "sh", "?", "zh",
         "ja", "ya", "ju", "yu", "kh", "h", "yi", "i", "iy", "i", "yj", "i", "ij", "i", "yy", "i",
         "'", "", "ʼ", "", "’", "",
     )

     func phoneticTitle(value string) string {
         value = strings.ToLower(value)
         value = phoneticCyrillic.Replace(value)
         return normalizeForCompare(phoneticForms.Replace(utils.CyrillicToLatin(value)))
     }
     ```
  2. Оскільки `phoneticForms.Replace(...)` викликається **до** `normalizeForCompare(...)` (яка мала б відкинути пунктуацію), кожен literal знак питання `'?'` у назві, оригінальній назві, аліасі чи перекладі TMDB перетворюється на приголосні `"ch"` (або `"sch"` для `"??"`), а правила `"?", "sh"` та `"?", "zh"` узагалі ніколи не виконуються через first-wins пріоритет ключів у `strings.NewReplacer`.
  3. Імена файлів у Windows NTFS/FAT не можуть містити символ `?` (`<>:"/\|?*`), тому реліз завжди називається без знака питання (напр., `Kto.ya.2014.BDRip.mkv` → query `"Kto ya"` → `phoneticTitle("Kto ya") == "kto ya"`), тоді як офіційна назва в TMDB містить `?` (`"Кто я?"` → `utils.CyrillicToLatin` `"kto ya?"` → `phoneticForms.Replace` **`"kto yach"`**). Зіставлення `"kto ya"` проти `"kto yach"` втрачає `titleExact` (і має Jaro-Winkler `0.933 < 0.95`), через що `commonScriptTitle` повертає порожній `titleEvidence{}` (`titleNone`).
  4. Одночасно слов’янські латинські назви з реальними літерами `šč`, `č`, `š`, `ž` у `Details` / `alternative_titles` залишаються ненормалізованими й також не проходять `commonScriptTitle`.
- **Вплив:** Повна відмова крос-скриптового підтвердження `titleTransliterated` (як у детермінованому каскаді, так і під час верифікації AI-гіпотез `independentAIProof`) для всіх фільмів із питальними назвами (`"Кто я?"`, `"Где ты, Адам?"`, `"О чем говорят мужчины?"`, `"А что, если?"`) та латинських назв із гачеками.
- **Мінімальне цільове виправлення (згідно з `AGENTS.md`):**
  ```go
  // Replace corrupted "?" placeholders with explicit Unicode escapes for sc/c/s/z carons.
  var phoneticForms = strings.NewReplacer(
      "shch", "sch", "\u0161\u010d", "sch", "chj", "ch", "\u010d", "ch", "\u0161", "sh", "\u017e", "zh",
      "ja", "ya", "ju", "yu", "kh", "h", "yi", "i", "iy", "i", "yj", "i", "ij", "i", "yy", "i",
      "'", "", "ʼ", "", "’", "",
  )
  ```

---

#### C-2. Runtime-паніка `slice bounds out of range [:-1]` у `ParseFilename` → `ptn.Parse` на дволітерних назвах `"US"` / `"UK"` та межі витоку розширень у `CleanTitle`

- **Локація / символи:** `internal/tmdb/parser.go:41-43,127` (`ParseFilename`), `internal/tmdb/search.go:747-752,815` (`cleanExactContextTitle`, `reExt`), `app.go:1252-1258` (`normalizeCandidatePlaceholder`), `recognition_coordinator.go:181-188` (`runTMDBScan`); зовнішній модуль `github.com/razsteinmetz/go-ptn@v1.0.0/parser.go:81-89,116,124,136-139` та `patterns.go:12,14`.
- **Першопричина (підтверджено кодом застосунку та `go-ptn@v1.0.0`):**
  1. **Механізм витоку розширення в `clean_title` (кейс `"The Death of Robin Hood.mkv"`):**
     У `go-ptn@v1.0.0/parser.go:81-89,116` змінна `endIndex` ініціалізується значенням `len(filename)`, а розпізнаний контейнер `.mkv` відрізається лише від робочої копії `cleanName` (`cleanName = cleanName[0 : len(cleanName)-4]`), не зменшуючи `endIndex`. Якщо у файлі немає року чи розпізнаного технічного тегу, рядок `116` (`raw := strings.Split(filename[startIndex:endIndex], "(")[0]`) бере зріз оригінального `filename` **разом із `.mkv`**, а рядок `124` (`if strings.ContainsRune(cleanName, '.') && !strings.ContainsRune(cleanName, ' ')`) не замінює крапку перед `mkv` на пробіл, оскільки в `"The Death of Robin Hood.mkv"` уже є пробіли.
     - **Стан у `HEAD` (`280122f`):** коміт `24054ea` (`R13-A`) усунув цей витік для 4 форматів сканера (`reExt = (?i)\.(mkv|mp4|avi|mov)$`), знімаючи суфікс на `parser.go:42` і передаючи в `ptn.Parse(nameForPTN)` рядок без розширення (`parser.go:127`).
     - **Залишкові вектори витоку розширень у `HEAD`:** `ParseFilename` (`parser.go:42`) не виконує `strings.TrimSpace` перед `filepath.Base(fullPath)` (кінцевий пробіл блокує якір `$` у `reExt`), не знімає подвоєні розширення (`.mkv.mkv`) і пропускає в `ptn.Parse` усі відеоконтейнери поза четвіркою сканера (`.m4v`, `.webm`, `.ts`, `.m2ts`, `.wmv`, `.mpg`, `.mpeg`, `.flv`), де баг `filename[startIndex:endIndex]` у `go-ptn` відтворюється один в один (напр., `"The Death of Robin Hood.m4v"` → `CleanTitle = "The Death of Robin Hood.m4v"`). Натомість `cleanExactContextTitle` (`search.go:748`) та `normalizeCandidatePlaceholder` (`app.go:1253`) досі використовують сирий `filepath.Ext`, помилково відтинаючи `. Smith` від `"Mr. & Mrs. Smith"` або `.2026` від назви папки.
  2. **Критична паніка `go-ptn@v1.0.0/parser.go:136-139` на назвах `"US"` та `"UK"`:**
     ```go
     // github.com/razsteinmetz/go-ptn@v1.0.0/parser.go:136-139
     // countryre = regexp.MustCompile(`\b(US|UK)$`)
     if matches := countryre.FindAllStringSubmatch(cleanName, -1); len(matches) != 0 {
         tor.Country = matches[0][1]
         cleanName = cleanName[0 : len(cleanName)-3] // panics when len(cleanName) == 2 ("US" or "UK")!
     }
     ```
     Коли ім’я файла має дволітерну назву у верхньому регістрі `"US"` або `"UK"` (напр., реліз фільму Джордана Піла `"US.2019.1080p.BluRay.mkv"` або `"UK.2020.WEB-DL.mkv"`), `nameForPTN` стає `"US 2019"`, `go-ptn` відтинає рік `2019`, отримує `cleanName = "US"` (`len == 2`), знаходить збіг `\b(US|UK)$` і виконує `cleanName[0 : -1]`, викликаючи **`panic: runtime error: slice bounds out of range [:-1]`**.
- **Вплив:**
  - Під час `RunScan` горутина-воркер (`recognition_coordinator.go:182`) перехоплює паніку, записує порожній `panic_in_goroutine` (де `logger.go:98` видаляє атрибути `panic` і `stack`) і **завершується без відправки файла в `resultsChan`**, залишаючи файл повністю відсутнім у SQLite навіть як unresolved-плейсхолдер.
  - Під час синхронних викликів Wails (`SearchTMDBVariants`, `UpdateMovie`, `FixIndividual`, `FixSelected`, `auditDuplicateMovieIdentities` на старті!) необроблена паніка аварійно зриває виклик або процес.
- **Мінімальне цільове виправлення (згідно з `AGENTS.md`):**
  - Обгорнути виклик `ptn.Parse(nameForPTN)` у безпечний helper `safePTNParse(nameForPTN)` у `internal/tmdb/parser.go` (із захистом від `countryre`-зрізу на коротких токенах `"US"`/`"UK"` та `defer recover()`, що повертає помилку для штатного переходу в `cleanFallback` на `parser.go:133-137`).
  - Виконувати `strings.TrimSpace` перед `reExt` у `ParseFilename`, розширити `reParserExt` у `parser.go` стандартними відеоконтейнерами (`.m4v|.webm|.wmv|.ts|.m2ts|.mpg|.mpeg|.flv`, не змінюючи `scanner.videoExts`), а в `cleanExactContextTitle` (`search.go:748`) та `normalizeCandidatePlaceholder` (`app.go:1253`) замінити `filepath.Ext` на `reExt`.

---

### High

#### H-1. Кінцеві номери серій без `SxxExx` (напр., `"Скарпетта/Скарпетта 8.WEB-DLRip.mkv"`) класифікуються як `movie`, забруднюють запити й блокують навіть AI-верифікацію для одиночних/несуміжних файлів і ручних потоків

- **Локація / символи:** `internal/tmdb/parser.go:19,84-94,127-131,168` (`reSeason`, `ParseFilename`), `recognition_coordinator.go:146-156,220-233,282-365,506` (`runTMDBScan`, `detectGroupedTV`, `recognizeAIBatch`), `internal/tmdb/file_recognition.go:269-369` (`fileRecognition.recognize`), `internal/tmdb/recognition_rank.go:34-43,83-90` (`matchTitle`, `prove`), `internal/tmdb/recognition_ai.go:178-190,342,405-433` (`VerifyHypothesis`, `verifyProposals`), `app_ai_fix.go:198` (`fixManualRecognition`), `app.go:994,1241-1245,1641`; `go-ptn@v1.0.0/patterns.go:26-28,31,40`.
- **Першопричина (ланцюг із 5 рівнів у коді):**
  1. **Рівень парсера (`ParseFilename` + `go-ptn`):** ні `reSeason` (`parser.go:19`), ні `go-ptn` (`patterns.go:26-27`) не розпізнають номер епізоду без префікса `S`/`E`/`x`/`Season`/`Серія`. Більше того, `go-ptn` (`patterns.go:31`) не знає маркера `WEB-DLRip` (`\bWEB-?DL\b` зривається перед `Rip`), тому `patterns.go:40` відтинає лише `-DLRip` як `Group`, а `cleanResidual` (`parser.go:252`) прибирає залишковий `.WEB`. У результаті для `"Скарпетта/Скарпетта 8.WEB-DLRip.mkv"` парсер повертає `CleanTitle = "Скарпетта 8"`, `MediaType = "movie"`, `StrictTV = false`, `Year = 0`.
  2. **Рівень групового детектора (`detectGroupedTV`):** `detectGroupedTV` (`recognition_coordinator.go:282-337`) вимагає щонайменше **двох сусідніх серій (`n` і `n+1`) або `>= 5` серій** одного шаблону в папці, і викликається **виключно в `runTMDBScan`**. Якщо користувач завантажив лише одну нову серію (`Скарпетта 8.WEB-DLRip.mkv`), дві несуміжні серії (`6` і `8`), або запустив ручне розпізнавання (`FixIndividual` на `app_ai_fix.go:198`, `FixSelected` → `recognizeAIBatch` на `recognition_coordinator.go:506`), `detectGroupedTV` не спрацьовує: `UseParentTitle` лишається `false`, `r.kind` лишається `"movie"`.
  3. **Рівень пошукового каскаду (`file_recognition.go:283-369`):**
     ```go
     // internal/tmdb/file_recognition.go:327, 353-359
     // Parent folder is only searched against r.kind (MediaTypeMovie)!
     if err := r.search(r.kind, titleQuery{parent, folderSource}, 0); err != nil { ... }
     ...
     // Opposite-type fallback (/search/tv) only searches polluted query ("Скарпетта 8"), never parent ("Скарпетта")!
     if !r.parsed.StrictTV && r.parsed.ExplicitType == "" && normalizeForCompare(base) != "" && !r.hasVerifiedExact(r.kind) {
         other := MediaTypeTV
         ...
         if err := r.search(other, titleQuery{query, source}, 0); err != nil { ... }
     }
     ```
     Каскад запитує `/3/search/movie?query=Скарпетта+8`, потім у parent fallback шукає `"Скарпетта"` лише в `/3/search/movie`, а в opposite-type fallback шукає у `/3/search/tv` лише забруднений `"Скарпетта 8"`, **жодного разу не виконавши `GET /3/search/tv?query=Скарпетта`**.
  4. **Рівень доказу назви (`prove` + `matchTitle`):** за `UseParentTitle == false` назва папки додається з `source = "folder_context"` (`file_recognition.go:320`), який `r.prove()` (`recognition_rank.go:86`) примусово пропускає (`if query.source == "folder_context" { continue }`). Під час порівняння кандидата `"Скарпетта"` з `basename = "Скарпетта 8"` у `matchTitle` (`recognition_rank.go:35-38`) умова `containsTitleTokens("скарпетта 8", "скарпетта")` перехоплює керування раніше за `score > 0.95` (хоча Jaro-Winkler дорівнює `0.9636 > 0.95`!) і знижує клас доказу до `titlePartial`, який `choose()` відхиляє з `insufficient_title_evidence`.
  5. **Рівень AI-верифікації (`VerifyHypothesis`):** навіть коли Gemini/Groq пропонує точну назву серіалу (`action: "propose", search_title: "Scarpetta"`), `VerifyHypothesis` (`recognition_ai.go:342, 429-430`) перевіряє `independentAIProof` лише проти `basename` (`"Скарпетта 8"`), отримує `titlePartial`, **відхиляє запис identity** з кодом `filename_title_unverified` і залишає запис нерозпізнаним (`TmdbID = 0`) лише з підказкою `B1` (при тому що редакторський `cleanCandidateFilenameTitle` в `app.go:1243` спеціально видаляє кінцевий номер через `candidateWeakEpisodeRE`).
- **Вплив:** Повна нездатність автоматично розпізнати (навіть за допомогою ШІ!) одиночні чи несуміжні серії вигляду `<Серіал>/<Серіал> <N>.<quality>.mkv`, а також втрата групової TV-ознаки в `FixIndividual` і `FixSelected` навіть за наявності всіх серій на диску.
- **Мінімальне цільове виправлення (згідно з `AGENTS.md`, зберігаючи захист фільмів із числами в назві на кшталт `Superkopy.80.2026.mkv`):**
  - У `fixManualRecognition` (`app_ai_fix.go:197`) та `FixSelected` (`app.go:1423` / `recognition_coordinator.go:506`) збирати основні відеофайли батьківської підпапки (якщо файл не в корені джерела) і застосовувати `detectGroupedTV` ідентично до `runTMDBScan`.
  - Для одиночного файла без року в змістовній папці поза коренем джерела, де `CleanTitle` складається рівно з `<ParentTitle> <1..3 цифри>` і файл містить технічні маркери релізу (`reQuality`/`reCodec`), дозволити opposite-type пошук `/3/search/tv` за `parent` та прийняття точного TV-збігу з обов’язковим `NeedsReview = true` (`ReviewReason = "weak_episode_number"`).

---

#### H-2. Витік релізних токенів стримінгів (`AMZN` тощо) у `CleanTitle`, fallback-запити, зворотну транслітерацію (`"Дом Севиджей АМЗН"`) та контекст ШІ

- **Локація / символи:** `internal/tmdb/search.go:808-825,842-859,884-929` (`reProviderMetadata`, `trimTechnicalReleaseTail`, `generateTitleCandidates`), `internal/tmdb/parser.go:91,104,127,250-264` (`ParseFilename`, `cleanResidual`), `internal/tmdb/recognition_recovery.go:15-23,48-87,108-145` (`recoveryReleaseTag`, `CleanRecoveryTitle`, `recoverTitle`), `internal/tmdb/client.go:458-509` (`transliterationVariantsForFile`, `TransliterationHintFromPath`), `app.go:1058-1071`; `go-ptn@v1.0.0/patterns.go:31,41`.
- **Першопричина (підтверджено кодом):**
  1. У `go-ptn@v1.0.0/patterns.go:41` шаблон `service` містить `NF|ATVP|BBC|...|DSNP|...|HMAX|HULU`, але **не містить `AMZN`** (як і `PCOK`, `PMTP`, `MA`, `STAN`, `CR`, `MAX`).
  2. У MovieList `reProviderMetadata` (`(?i)(?:^|\s)AMZN(?:\s|$)`, `search.go:824`) викликається **в єдиному місці** — усередині `trimTechnicalReleaseTail` (`search.go:842-859`):
     ```go
     // internal/tmdb/search.go:842-859
     func trimTechnicalReleaseTail(filename string) string {
         s := cleanString(filename)
         year := reYear.FindStringIndex(s)
         if year == nil {
             return filename // Returns untouched whenever there is no 4-digit release year!
         }
         if marker := reQuality.FindStringIndex(s[year[1]:]); marker != nil {
             ...
             metadata := reProviderMetadata.ReplaceAllString(s[year[1]:year[1]+marker[0]], " ")
             ...
         }
         return filename
     }
     ```
  3. Через цю вузьку умову `AMZN` **не видаляється** у чотирьох поширених випадках:
     - у файлі немає року (серіали `"Dom.Sevidzhej.S01.AMZN.WEB-DLRip.mkv"` після зняття `S01`, або релізи `"Dom.Sevidzhej.AMZN.WEB-DLRip.AVC.mkv"`);
     - `AMZN` стоїть перед роком (`"Dom.Sevidzhej.AMZN.2026.WEB-DLRip.mkv"`);
     - рік містить OCR-літеру `O` (`"Dom.Sevidzhej.2O26.AMZN.WEB-DLRip.mkv"` — оскільки `trimTechnicalReleaseTail` викликається на `parser.go:91` **до** `normalizeYearLikeTokens` на `parser.go:104`);
     - після `AMZN` іде лише кодек `reCodec` (`x264`, `HEVC`, `AVC`) без маркера з `reQuality`.
  4. Жодна з подальших функцій очищення — `cleanResidual` (`parser.go:258`), `CleanRecoveryTitle` (`recognition_recovery.go:18`), `generateTitleCandidates` (`search.go:884`) — не знімає `AMZN`. Коли `CleanTitle = "Dom Sevidzhej AMZN"` потрапляє в `recoverTitle`, `SearchTMDBVariants` та `TransliterationHintFromPath`, детектор `isLikelySlavicTransliteration` дає `score = 8 >= 4` (`zh`, `ej`, `j`), а `latinToCyrillic` перетворює `AMZN` на кирилицю — виконуючи пошукові запити **`"Dom Sevidzhej AMZN"`** та **`"Дом Севиджей АМЗН"`** і передаючи `"Дом Севиджей АМЗН"` у поле `transliterated_hint` промпту ШІ.
- **Вплив:** Систематичні промахи детермінованого пошуку й recovery-фолбеків на релізах із тегом `AMZN` (особливо серіальних без року), зайві HTTP-запити до TMDB із транслітерованим `"АМЗН"` і викривлення підказки для ШІ.
- **Мінімальне цільове виправлення (збереження інваріанта `TestProviderMetadataCandidates` для справжніх назв `"AMZN"` і `"The AMZN Story"`):**
  - Нормалізувати OCR-рік (`normalizeYearLikeTokens`) перед `trimTechnicalReleaseTail` у `parser.go:91` і дозволити `trimTechnicalReleaseTail` знімати `AMZN` (та інші відомі стримінгові теги поза `go-ptn`, як-от `PCOK`, `PMTP`, `MA`), коли токен безпосередньо передує `reQuality` або `reCodec` і не є першим словом назви без року.
  - Додати `AMZN` до `recoveryReleaseTag` (`internal/tmdb/recognition_recovery.go:15`) для випадків, де `AMZN` є кінцевим токеном перед уже знятим технічним хвостом релізу, а також знімати його в `generateTitleCandidates` за наявності технічних маркерів у вихідному `filename`.

---

#### H-3. Ранній вихід водоспаду `uk-UA → ru-RU → en-US` нейтралізує перевірку `!strings.EqualFold(text, russian)` у `trustedUKDetails`, а `useRootFallback == false` може затерти `TitleUA` порожнім рядком

- **Локація / символи:** `internal/tmdb/details.go:180-263` (`catalogMovieDetails`), `internal/tmdb/details.go:295-375` (`catalogTVDetails`), `internal/tmdb/localization.go:74-118` (`trustedUKDetails`, `selectCatalogLocalization`), `internal/utils/lang.go:23-61` (`LocalizationLanguage`, `AcceptLocalizationText`), `app_localization.go:59-66` (`trustedLocalizationText`).
- **Першопричина (підтверджено кодом):**
  1. **Перевірка `titles["ru-RU"]` до його завантаження під час early-exit на `uk-UA`:**
     ```go
     // internal/tmdb/details.go:248-256 (first iteration: lang == "uk-UA", so titles["ru-RU"] == "" and plots["ru-RU"] == "")
     if (explicitTitle != "" || trustedUKDetails(titles["uk-UA"], finalInfo.TitleEN, originalLanguage, titles["ru-RU"])) &&
         (explicitPlot != "" || trustedUKDetails(plots["uk-UA"], "", originalLanguage, plots["ru-RU"])) {
         ...
         break
     }
     ```
     ```go
     // internal/tmdb/localization.go:74-85
     func trustedUKDetails(text, original, originalLanguage, russian string) bool {
         if !utils.AcceptLocalizationText(text, true) {
             return false
         }
         if utils.LocalizationLanguage(text) == utils.LanguageUkrainian || originalLanguage == "uk" {
             return true
         }
         // The uk-UA root can contain the original, or repeat a Russian fallback.
         return !strings.EqualFold(text, original) &&
             (!strings.EqualFold(text, russian) || (original != "" && len(strings.Fields(text)) == 1))
     }
     ```
     Коли TMDB у відповіді `language=uk-UA` повертає багатослівну російську назву та короткий російський опис, які не містять специфічних літер `ы, э, ъ, ё` та 9 слів із `localizationRussianWordsRE` (`и|или|но|из|как|что|это|бы|вот`) — наприклад, `"Остров проклятых"`, `"Семь жизней"`, `"Время первых"` із коротким синопсисом без сполучника `"и"` — `LocalizationLanguage` класифікує їх як `LanguageAmbiguousCyrillic`. Задум `trustedUKDetails` полягав у тому, щоб відсіяти російський дублікат через `!strings.EqualFold(text, russian)`. Проте на ітерації `lang == "uk-UA"` запит `ru-RU` ще **не виконувався**, тому `titles["ru-RU"] == ""` і `plots["ru-RU"] == ""`. Вираз `!strings.EqualFold(text, "")` обчислюється в **`true`**, цикл робить **`break`**, `ru-RU` ніколи не запитується, `selectCatalogLocalization` позначає обидва поля як `SourceUKLocale` (`"tmdb_uk-UA"`), і запис назавжди оминає українську локалізацію ШІ.
  2. **Затирання `info.TitleUA = ""` при `root == nil` (`useRootFallback == false`):**
     У `selectCatalogLocalization` (`localization.go:97-102`):
     ```go
     case useRootFallback && titles["uk-UA"] != "":
         info.TitleUA, info.TitleSource = titles["uk-UA"], SourceUKFallback
     case useRootFallback && info.TitleEN != "":
         info.TitleUA, info.TitleSource = info.TitleEN, SourceOriginal
     default:
         info.TitleUA = ""
     ```
     Усі прямі завантаження деталей (`GetDetails`, `RefreshDetails`, `FetchByIMDB`, `SearchExactTitle`, `ConfirmTMDBCandidate`, `RepairMetadata`) викликають `catalogMovieDetails(..., nil)` із `root == nil` (`useRootFallback = false`). Якщо `uk-UA` повернув назву, рівну `TitleEN` (тому `trustedUKDetails` дав `false`), а наступні запити `ru-RU` та `en-US` завершилися тимчасовою помилкою мережі або порожнім полем `title`, `selectCatalogLocalization` заходить у `default` і **стирає `info.TitleUA` у `""`**, хоча валідні `titles["uk-UA"]` та `info.TitleEN` вже отримані.
- **Вплив:** Потрапляння неперекладених російських назв і синопсисів у каталог під виглядом `tmdb_uk-UA` з повним пропуском Gemini; поява порожнього `TitleUA` у ручних потоках і `ConfirmTMDBCandidate` за часткового збою локалей TMDB та відсутності ШІ.
- **Мінімальне цільове виправлення:**
  - На ітерації `lang == "uk-UA"` дозволяти ранній `break` лише тоді, коли і назва, і опис мають **однозначне** українське підтвердження (`explicitTitle != ""` або `LocalizationLanguage == LanguageUkrainian` або `originalLanguage == "uk"`, плюс однослівна кирилична назва за однозначно українського опису); якщо хоча б одне поле має `LanguageAmbiguousCyrillic`, виконувати `ru-RU`-запит перед перевіркою `trustedUKDetails`.
  - У `selectCatalogLocalization` (`localization.go:97-100`) дозволити фінальний fallback на `titles["uk-UA"]` та `info.TitleEN` незалежно від `useRootFallback`.

---

#### H-4. Внутрішня суперечність `ReasoningEffort` виключає дефолтний `grok-3-mini` з каталогу Grok, а жорсткий `context.WithTimeout(..., 15*time.Second)` у `recognition.go` обрізає бюджет резерву (Groq/Grok)

- **Локація / символи:** `app_models.go:31-42,166-178` (`configuredGrokModels`, `GetGrokModelCatalog`), `internal/ai/grok.go:18-23,62-71,139-149` (`grokRequest`, `callGrokModel`, `getGrokModels`), `internal/ai/groq.go:64-71` (`callGroq`), `internal/ai/recognition.go:194-203,234-263` (`recognitionAttempts.run`), `internal/ai/budget.go:9-14,44-59`.
- **Першопричина (підтверджено кодом):**
  1. **Суперечність між `GetGrokModelCatalog` (`"none"`) та `callGrokModel` (`"low"` / `""`):**
     ```go
     // app_models.go:166-178 (GetGrokModelCatalog)
     // Preserve the application's reasoning_effort=none contract. Exclude
     // models explicitly advertising only incompatible effort levels.
     if efforts := model.Capabilities.ReasoningEffort; len(efforts) > 0 {
         compatible := false
         for _, effort := range efforts {
             if effort == "none" {
                 compatible = true
             }
         }
         if !compatible {
             continue
         }
     }
     ```
     ```go
     // internal/ai/grok.go:62-71 (callGrokModel)
     reasoning := ""
     if strings.HasPrefix(model, "grok-3-mini") {
         reasoning = "low"
     }
     payload, err := json.Marshal(grokRequest{
         Model:           model,
         Messages:        []grokMessage{{Role: "user", Content: prompt}},
         Temperature:     0.1,
         ReasoningEffort: reasoning, // omitempty: omitted for all non-grok-3-mini models!
     })
     ```
     В API xAI модель `grok-3-mini` підтримує лише `reasoning_effort` зі значеннями `"low"` та `"high"` (і повертає HTTP 400 на `"none"`). Саме тому `grok.go:63-65` передає `"low"` для `grok-3-mini` (що закріплено в `grok_test.go:101-139`). Однак `GetGrokModelCatalog` вимагає наявності `"none"` у `capabilities.reasoning_effort` — і **відфільтровує дефолтну модель `grok-3-mini` з каталогу налаштувань UI**. І навпаки: для іншої моделі Grok, яка оголошує `["none", "low", "high"]`, каталог її пропускає, але `callGrokModel` не виставляє `reasoning = "none"`, залишаючи `""` (`omitempty`) і запускаючи дефолтний режим міркування провайдера.
  2. **Штучне обрізання часу резервного провайдера до 15 с у `recognitionAttempts.run`:**
     ```go
     // internal/ai/recognition.go:234-238
     if len(a.reserve) > 0 {
         var cancel context.CancelFunc
         ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
         defer cancel()
     }
     ```
     Попередній блок (`recognition.go:194-203`) обмежує Gemini дедлайном `batchDeadline - 15s`, щоб залишити резерву *щонайменше* 15 с наприкінці 60-секундної пачки. Але рядок `236` безумовно ставить **верхню межу `15s`** на весь резервний прохід. Навіть коли Gemini взагалі не викликався (`GEMINI_API_KEY == ""` або `quotaLocked == true`) і в бюджеті пачки є повні **60 с** (`ModelTimeout = 30s`), усі моделі Groq (`openai/gpt-oss-120b` з `reasoning_effort="low"`) або Grok (`grok-3-mini` з `reasoning_effort="low"`) разом з очікуванням `grokLimiter` (`2s`) отримують лише 15 с сумарно (вдвічі менше за `ModelTimeout = 30s`, на відміну від `groqTranslateFallback`/`grokTranslateFallback`). До того ж `context.WithTimeout` без `WithTimeoutCause` призводить до втрати точного `BudgetReason` (`"deadline_exceeded"` замість `"provider_timeout"` або `"batch_deadline"`).
- **Вплив:** Зникнення `grok-3-mini` зі списку доступних моделей Grok після запиту каталогу; невимкнений reasoning на інших моделях Grok; передчасні таймаути пакетного розпізнавання на Groq/Grok при заблокованій квоті або відсутності ключа Gemini.
- **Мінімальне цільове виправлення:**
  - У `GetGrokModelCatalog` (`app_models.go:168-178`) вважати сумісними моделі з `"none"` або `"low"` (та порожнім списком для non-reasoning моделей), а в `callGrokModel` (`grok.go:62-65`) передавати `"low"` для `grok-3-mini*` і `"none"` для моделей, у яких каталог зафіксував підтримку `"none"`.
  - У `internal/ai/recognition.go:234-238` видалити `context.WithTimeout(ctx, 15*time.Second)`, залишивши чинний дедлайн пачки (`BatchTimeout = 60s`, де Gemini вже обмежений `deadline.Add(-15*time.Second)`) та штатний `c.withModelBudget(ctx)` (`30s` із `errProviderTimeout`) усередині `callGroq` / `callGrokModel`.

---

### Medium

#### M-1. Вразливість `cleanJSON` до дужок `[`/`{` у преамбулі та тексту після JSON, відсутність заборони markdown-обгорток у `recognitionPrompt` і відсутність fallback на порожньому масиві `[]` у локалізації

- **Локація / символи:** `internal/ai/gemini.go:278-323` (`cleanJSON`), `internal/ai/gemini.go:419-431,479-485` (`translateBulkPrompt`, `translateWithModel`), `internal/ai/recognition.go:38-48` (`recognitionPrompt`), `internal/ai/recognition_response.go:96-118` (`parseRecognizeResponse`), `internal/ai/groq.go:63,126-138` (`callGroq`, `groqTranslateFallback`), `internal/ai/grok.go:40-41,66-71` (`callGrokModel`).
- **Першопричина (підтверджено кодом):**
  1. **Невідповідність `recognitionPrompt` контракту резервних провайдерів:** `grok.go:40-41` зазначає: `The prompt must already instruct the model to respond in JSON without markdown wrapping`. У `localizationRules` (`gemini.go:352`) є `Return only the raw JSON array without explanations.`, але в `recognitionPrompt` (`recognition.go:38-48`) такої інструкції немає — при цьому ні `callGroq`, ні `callGrokModel` не використовують `ResponseSchema` чи `response_format`.
  2. **Дві помилки виділення меж JSON у `cleanJSON` (`gemini.go:284-320`):**
     ```go
     // internal/ai/gemini.go:284-291
     // Fast path: already looks like JSON array or object
     if s[0] == '[' || s[0] == '{' {
         return s // Bug 1: trailing commentary after ']' causes json.Unmarshal syntax error
     }
     // Find first occurrences of array/object starts
     idxArr := strings.IndexByte(s, '[') // Bug 2: matches "[2xUkr,Eng]" inside <think> or preamble before ```json!
     ```
     - Якщо модель починає відповідь із `[...]`, але додає пояснення після закриваючої `]`, fast path повертає рядок без обрізання хвоста, і `json.Unmarshal` падає з `syntax_error`.
     - Якщо модель виводить блок `<think>...</think>` або преамбулу перед ```` ```json ```` і згадує ім’я вхідного файла з квадратними чи фігурними дужками (`[2xUkr,Eng]`, `{tmdb-272}`), `IndexByte` бере початок від дужки в тексті преамбули, руйнуючи валідний JSON у code fence.
  3. **Пропуск fallback на порожній відповіді `[]` у локалізації:** у `translateBulkPrompt` (`gemini.go:420-421`), `groqTranslateFallback` (`groq.go:129-137`) і `grokTranslateFallback` (`gemini.go:521-530`) успішний `json.Unmarshal` порожнього масиву `[]` (або масиву без жодного запитаного `filename`) повертає `err == nil` і негайно завершує каскад без переходу до наступної моделі чи резервного провайдера (тоді як у `RecognizeBulk` відсутні слоти запускають `ai_missing_slots_fallback`). Окремо в `translateWithModel` (`gemini.go:479-483`) не перевіряється `resp.Candidates[0].Content == nil || len(Parts) == 0` (на відміну від `makeRequest:259-261`), тому safety-блок Gemini маскується під `unexpected end of JSON input`.
- **Вплив:** Хибні `invalid_json` на валідних відповідях Groq/Grok із markdown-блоками або коментарями; втрата перекладу пачки за порожнього `[]` від першої моделі каскаду.
- **Мінімальне цільове виправлення:**
  - Додати в `recognitionPrompt` (`recognition.go:41`) явну вимогу: `Return only the raw JSON array without markdown code fences or explanations.`
  - У `cleanJSON`: якщо `!json.Valid([]byte(s))`, спершу відтинати закритий блок `</think>` і шукати вміст останнього ```` ```json ... ``` ```` / ```` ``` ... ``` ````, а на fast path при `!json.Valid` також обмежувати кінець за `LastIndexByte` (`]` / `}`).
  - У `translateWithModel` перевіряти непорожній `Content.Parts`, а в `translateBulkPrompt` / `groqTranslateFallback` / `grokTranslateFallback` продовжувати каскад до наступної моделі, якщо для непорожнього `items` отримано `0` елементів.

---

#### M-2. Асиметрія класифікації помилок квоти та зупинки каскаду за `quotaLocked` між розпізнаванням і локалізацією

- **Локація / символи:** `internal/ai/gemini.go:22-35` (`isQuotaExhaustedError`, `isRecognitionQuotaError`), `internal/ai/gemini.go:251-256` (`makeRequest`), `internal/ai/gemini.go:404-431` (`translateBulkPrompt`), `internal/ai/recognition.go:97,182,187` (`RecognizeBulk`, `recognitionAttempts.run`).
- **Першопричина (підтверджено кодом):**
  1. `makeRequest` (`gemini.go:251`, розпізнавання) вмикає `c.quotaLocked` лише за `isRecognitionQuotaError(err)` (текстові маркери `"resource_exhausted"`, `"quota exceeded"`, `"generate_content_free_tier"`), не перевіряючи типізований `genai.APIError{Code: 429}`, тоді як `translateBulkPrompt` (`gemini.go:424`, локалізація) використовує `isQuotaExhaustedError(err)` із неточним `strings.Contains(err.Error(), "429")`.
  2. У розпізнаванні (`recognition.go:187`) умова циклу `(!a.client.quotaLocked.Load() || len(a.reserve) == 0)` миттєво припиняє опитування інших моделей Gemini після встановлення `quotaLocked`, якщо налаштовано Groq або Grok. Натомість у локалізації (`translateBulkPrompt`, `gemini.go:424-431`) після встановлення `quotaLocked = true` цикл **не переривається**, продовжуючи витрачати по 4 с очікування `limiter` на кожну наступну модель Gemini у списку, перш ніж перейти до `grokTranslateFallback`. (Також `ResetQuotaLock()` викликається лише на старті `RunScan` у `app.go:765`, залишаючи ручні `FixIndividual`/`FixSelected`/`RepairMetadata` заблокованими на весь сеанс — див. Частину 1 `M-2`.)
- **Вплив:** Зайві 429-запити та затримка `4s × (N-1)` моделей на першій пачці перекладу під час вичерпання квоти Gemini; ризик невстановлення `quotaLocked` у розпізнаванні на нестандартному тексті HTTP 429.
- **Мінімальне цільове виправлення:**
  - Перевіряти `var apiErr genai.APIError; errors.As(err, &apiErr) && apiErr.Code == http.StatusTooManyRequests` у спільній функції детекції квоти (замість `strings.Contains(err.Error(), "429")`).
  - У `translateBulkPrompt` (`gemini.go:424-426`) додавати `if c.reserveProvider() != "none" { break }` одразу після `c.quotaLocked.Load()`.

---

#### M-3. Пропуск резервного завантаження `ensureTitleEvidence` для нових кандидатів ШІ (`reused == false`) у `verifyProposals` та пріоритет `containsTitleTokens` над `score > 0.95` у `matchTitle`

- **Локація / символи:** `internal/tmdb/recognition_ai.go:311,341-353` (`verifyProposals`), `internal/tmdb/recognition_rank.go:34-44,260-265,383-403` (`matchTitle`, `verifyCandidates`, `ensureTitleEvidence`).
- **Першопричина (підтверджено кодом):**
  1. **Відсутність standalone-резерву секцій назв для нових кандидатів AI `propose`:**
     ```go
     // internal/tmdb/recognition_ai.go:341-353
     if len(reasons) == 0 {
         p.proof = r.independentAIProof(p)
         if reused && (p.proof.class < titleTransliterated || !hypothesisMatches()) {
             if err := r.ensureTitleEvidence(p, r.independentAIProof); err != nil { ... }
         }
     ```
     Контракт `RECOGNITION.md:15` визначає, що відсутні або невалідні вбудовані секції `alternative_titles`/`translations` у combined Details мають по одному standalone-резерву (`loadTitleSection`). У детермінованому `verifyCandidates` (`recognition_rank.go:261-265`) `r.ensureTitleEvidence` викликається безумовно при `p.proof.class < titleExact` (сам метод безкоштовно пропускає секції зі станом `titleSectionValid` на `:388`). У `verifyProposals` (`recognition_ai.go:343`) умова `if reused && ...` блокує цей резерв для **всіх нових кандидатів** (`reused == false`), знайдених за AI `propose`.
  2. **Затінення `titleStrong` (`JW > 0.95`) гілкою `titlePartial` у `matchTitle`:**
     ```go
     // internal/tmdb/recognition_rank.go:34-43
     switch {
     case containsTitleTokens(a, b) || containsTitleTokens(b, a):
         proof.class = titlePartial
     case score > 0.95:
         proof.class = titleStrong
     ```
     Оскільки `containsTitleTokens` перевіряється першою, довга назва з Jaro-Winkler `0.96–0.99`, у якій одна сторона є токен-префіксом іншої (напр., через однобуквений/короткий залишковий суфікс), примусово отримує клас `titlePartial` (`2`) замість `titleStrong` (`4`), поступаючись кандидатам із `titleNear` (`3`, `JW = 0.91`).
- **Вплив:** Помилкове відхилення валідної AI-гіпотези (`hypothesis_title_unverified` / `filename_title_unverified`), якщо TMDB повернув combined Details без валідної вбудованої секції `alternative_titles`/`translations`; заниження класу доказу для дуже близьких довгих назв.
- **Мінімальне цільове виправлення:**
  - Прибрати префікс `reused &&` у `internal/tmdb/recognition_ai.go:343`.
  - Питання перестановки `score > 0.95` відносно `containsTitleTokens` у `matchTitle` перевіряти виключно через контрольоване офлайн A/B-порівняння за `DEVELOPMENT.md` (зі збереженням перевірки цифр `titleNumbers`, щоб не прийняти сіквел за оригінал).

---

### Low

#### L-1. 16 мертвих констант скорингу в `internal/tmdb/models.go`, недосяжна перевірка `ReviewVerificationThreshold` у `SearchExactTitle` та хибне UI-повідомлення `"пропуск Gemini"` у `updateMovieHint`

- **Локація / символи:** `internal/tmdb/models.go:98-122` (`ScoreExactMatch` .. `SearchThresholdConflictYear`), `internal/tmdb/search.go:593,600-602,656,681,781-789` (`SearchExactTitle`, `deterministicVerificationScore`), `app.go:1524-1526,1617-1625` (`UpdateMovie`, `updateMovieHint`).
- **Першопричина:**
  1. Із 18 експортованих констант у `internal/tmdb/models.go:100-121` **16 констант не мають жодного використання** в кодовій базі після заміни старого адитивного скорингу на `titleEvidence` у Stage 2.6.
  2. Дві константи, що залишилися (`ScoreThreshold = 200`, `ReviewVerificationThreshold = 0.90`), використовуються тільки в `SearchExactTitle` (`search.go:593,600`), де базовий бал кандидата завжди `>= 1000` (`manualCandidateScore:681`, `manualAliasScore:656`). Через це `deterministicVerificationScore(best.score)` **завжди повертає `1.0`**, а гілка `else if info.VerificationScore < ReviewVerificationThreshold` (`search.go:600-602`) є мертвим кодом.
  3. У `updateMovieHint` (`app.go:1617-1624`) для ручного TMDB ID/URL перевірка `if info.TitleUA != "" && utils.HasCyrillic(info.TitleUA)` спрацьовує і на російський fallback (`SourceRULocale`, напр., `"Гениальный план"`), виводячи в UI-лог `"🎯 [TMDB Істина] Знайдено офіційний переклад '...', пропуск Gemini"`, хоча одразу після повернення з `updateMovie` рядок `app.go:1524-1525` (або `FixSelected` на `app.go:1460-1465`) правомірно ставить цей запис у `processTranslationQueue` для перекладу через Gemini.
- **Вплив:** Залишковий технічний борг у контрактах скорингу та суперечливі повідомлення для користувача у фронтенд-консолі під час ручного виправлення за TMDB ID.
- **Мінімальне цільове виправлення:** Видалити невикористовувані константи з `internal/tmdb/models.go` та недосяжну гілку в `search.go:600-602`; у `app.go:1617-1624` виводити повідомлення про пропуск Gemini лише коли `!movieNeedsLocalization(ctx, *existing)` після `applyTMDBToMovie`.

---

#### L-2. Розбіжність вибору при колізії movie/tv у IMDb `/find` між авто- і ручним маршрутами та дрібні прогалини legacy `callGrokModel`

- **Локація / символи:** `internal/tmdb/file_recognition.go:577-600` (`findIMDb`) vs `internal/tmdb/client.go:276-292` (`tryFindByIMDB`), `app.go:1578-1595` (`updateMovieHint`), `internal/ai/grok.go:53-60,80-82,105,123` (`callGrokModel`) vs `internal/ai/groq.go:49-57,80-83,109` (`callGroq`).
- **Першопричина:**
  1. Автоматичний `findIMDb()` (`file_recognition.go:583-598`) враховує `StrictTV` / `ExplicitType` і вимагає однозначності (`len(ids) == 1`). Натомість ручний `FetchByIMDB` → `tryFindByIMDB` (`client.go:285-290`) завжди віддає перевагу `MovieResults[0]` над `TvResults[0]`, ігноруючи `requestedMediaType` у `updateMovieHint` (`app.go:1578`).
  2. У legacy `callGrokModel` (`grok.go:53-60`) очікування `c.grokLimiter.Wait(ctx)` відбувається **перед** перевіркою `c.cfg.GrokAPIKey == ""` (марно блокуючи на 2 с при порожньому ключі), не виставляється `User-Agent: MovieList/<version>` (наявний у `groq.go:82`), а читання тіла відповіді й тексту помилки не обмежене `io.LimitReader` і не маскує повідомлення xAI (див. також Частину 1 `L-2`).
- **Вплив:** Неможливість примусово обрати TV-запис за IMDb-хінтом у рідкісних випадках подвійного запису movie+tv у TMDB `/find`; дрібна неузгодженість клієнтів резервних провайдерів.
- **Мінімальне цільове виправлення:** Передавати опційний `preferredType` у `tryFindByIMDB` для ручного маршруту; перенести перевірку `c.cfg.GrokAPIKey == ""` вище за `grokLimiter.Wait(ctx)` та вирівняти `User-Agent`, `io.LimitReader` і санітизацію помилок у `grok.go` за зразком `groq.go`.
