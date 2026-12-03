# Відтворення Stage 2.4.1

Команди виконуються з кореня MovieList. Потрібні Python 3.10+ і локальний Go toolchain із залежностями репозиторію. Контрольний HEAD і SHA-256 вибірки зафіксовані в [manifest.json](manifest.json) та [attempts.json](attempts.json).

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

## Live opt-in

Поточний журнал має термінальний статус `three_consecutive_transport_failures`. Команди нижче описують початок або відновлення після звичайного переривання за відсутності термінального статусу. Рішення щодо нового live-збору після термінальної зупинки потребує окремого погодження.

```powershell
python -B docs/reports/testdata/tmdb-language-impact/collect.py --pilot
python -B docs/reports/testdata/tmdb-language-impact/analyze.py
# Лише після перевірки трьох успішних відповідей пілота.
python -B docs/reports/testdata/tmdb-language-impact/collect.py --collect
python -B docs/reports/testdata/tmdb-language-impact/analyze.py
```

Live-збір використовує `TMDB_API_KEY` із середовища або відповідний запис локального dev `.env` у корені. Він виконує тільки GET для двох search endpoint, використовує системну політику проксі, робить паузу щонайменше секунду перед кожною спробою і блокує HTTP redirect. Перша спроба кожної основної комбінації використовує основний бюджет, повтори й контрольні повторні триплети витрачають резерв. Відповіді зберігаються повністю як JSON усередині [attempts.json](attempts.json). Запис із незавершеним статусом витрачає один слот. [budget.json](budget.json) можна відновити з журналу.

Для продовження після переривання повторіть ту саму команду в тому самому checkout. Поки діє часове вікно, збір продовжиться з відсутніх локалей. Прострочений набір зі збереженими відповідями залишається неповним. Якщо відповідей ще немає, можлива нова серія з обліком попередніх спроб. Аналізатор перевіряє, що від початку першої успішної до завершення останньої успішної спроби триплета минуло не більше 300 секунд. Бюджет і manifest слід зберігати разом із журналом.
