# Відтворення Stage 2.4.1

Команди виконуються з кореня MovieList. Для колектора та перевірки пілота потрібен Python 3.10+. Аналіз scoring додатково потребує локального Go toolchain із залежностями репозиторію. Базову ревізію вибірки й SHA-256 зафіксовано у файлах стенда. [Manifest](manifest.json) · [Журнал](attempts.json)

## Офлайн

```powershell
python -B docs/reports/testdata/tmdb-language-impact/analyze.py
```

Аналізатор перевіряє журнал, читає архіви Stage 2.1 і Reverse Transliteration A/B, запускає один адресний Go test через overlay та записує [results.json](results.json). Go test використовує чинні `matchScore`, `rankResults` і `searchAndFetchInLocales` з fake transport. Відсутній ключ зупиняє цей replay і зберігається в `Missing`. Для нових search-відповідей історичні alias і details не підставляються.

`ThresholdPassed` відображає наявність переможця після штатного порога. Для відсутнього переможця `Winner=0`. `null` у порівнянні означає невідоме значення. У `live_metrics` частка має чисельник `count`, знаменник `n` і `rate`. За `n=0` поле `rate` дорівнює `null`. `historical_triplet_metrics` має окремий, ретроспективний знаменник.

Для окремої перевірки незміненого автоматичного маршруту використовується архівний стенд.

```powershell
python -B docs/reports/testdata/reverse-transliteration-live-ab/replay.py --compare-current
```

## Ручне поновлення live-збору

Виконайте у звичайному PowerShell поза середовищем Codex. Перша команда колектора поновлює збір лише зі статусу `three_consecutive_transport_failures`. Журнал зберігає попередні спроби й додає подію `transport_resumes` із часом, попереднім статусом, номером останньої спроби та номером нової серії пілота. Три нові послідовні транспортні помилки знову зупиняють збір.

```powershell
Set-Location 'D:\movielist2\movielist-app'
$bench = 'docs/reports/testdata/tmdb-language-impact'
python -B "$bench/collect.py" --pilot --resume-transport
```

Перевірте пілот за журналом офлайн. Для успіху очікуйте `pilot_ready: true`, три локалі у `successful_locales`, `stop: null` і код виходу 0. Код 1 означає, що повний збір заблоковано. Команда також показує актуальний бюджет навіть після переривання між записами журналу й `budget.json`.

```powershell
python -B "$bench/collect.py" --check-pilot
(python -B "$bench/collect.py" --check-pilot | ConvertFrom-Json).budget | ConvertTo-Json
```

Перші три історичні спроби вже враховано в основному бюджеті. Перед поновленням залишок становить 177 із 180, з них 147 основних і 30 резервних. Три нові успішні фізичні спроби пілота без додаткових повторів залишать 174. Кожен запуск повного збору перевіряє готовність пілота.

```powershell
$pilot = python -B "$bench/collect.py" --check-pilot | ConvertFrom-Json
if ($LASTEXITCODE -eq 0 -and $pilot.pilot_ready) {
    python -B "$bench/collect.py" --collect
}
(python -B "$bench/collect.py" --check-pilot | ConvertFrom-Json).budget | ConvertTo-Json
python -B "$bench/analyze.py"
```

Live-збір використовує `TMDB_API_KEY` із середовища або відповідний запис локального dev `.env` у корені. Він виконує тільки GET для двох search endpoint, використовує системну політику проксі, робить паузу щонайменше секунду перед кожною спробою і блокує HTTP redirect. Перша спроба кожної основної комбінації використовує основний бюджет, повтори й контрольні повторні триплети витрачають резерв. Відповіді зберігаються повністю як JSON усередині [attempts.json](attempts.json). Запис із незавершеним статусом витрачає один слот. [budget.json](budget.json) можна відновити з журналу.

Після звичайного переривання спершу виконайте `--check-pilot`. Якщо `stop` дорівнює `null`, у тому самому checkout виконайте лише команду для перерваного етапу.

```powershell
python -B "$bench/collect.py" --pilot
python -B "$bench/collect.py" --collect
```

У межах чинного часового вікна збір продовжиться з відсутніх локалей. Прострочений набір зі збереженими відповідями залишається неповним. Якщо відповідей ще немає, можлива нова серія з обліком попередніх спроб. Аналізатор перевіряє, що від початку першої успішної до завершення останньої успішної спроби триплета минуло не більше 300 секунд. Інші термінальні статуси, зокрема `pilot_incomplete`, 401/403 і стійкий 429, залишаються блокуваннями. Бюджет і manifest слід зберігати разом із журналом.

Адресні тести поновлення використовують копії в тимчасових каталогах і fake HTTP transport.

```powershell
python -B -m unittest discover -s "$bench" -p test_collect.py -v
```
