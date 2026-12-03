# Відтворення Stage 2.4.2

Запустіть із кореня MovieList у PowerShell. Потрібні Python 3.10+, локальний Go toolchain, залежності та assets, які вже використовує штатний replay. Нові HTTP-звернення до TMDB, AI inference та доступ до робочої SQLite відсутні. Go використовує локальні модулі. Автоматичний recorder працює з тимчасовою БД. [Основний звіт](../../UNICODE_AND_ALTERNATIVE_TITLES_RESEARCH.md)

```powershell
$research = 'docs/reports/testdata/unicode-and-alternative-titles'
$output = Join-Path ([System.IO.Path]::GetTempPath()) 'movielist-stage242-results.json'
python -B "$research/replay.py" --output $output
Get-FileHash -Algorithm SHA256 -LiteralPath $output,"$research/results.json"
```

Стенд читає [H1](../tmdb-language-impact/README.md), [Reverse Transliteration](../reverse-transliteration-live-ab/replay.py) та [Stage 2.1](../manual-candidate-recovery/stage21.py) за наявними шляхами. H1-сторінки використовують явні defaults `page=1` і `include_adult=false`. Reverse-архів зіставляється за шляхом і параметрами того самого запиту. Stage 2.1 касета не містить нових записаних HTTP-тіл. Її ручний стенд має власне покриття з історичного архіву та синтетичних контролів. Скрипт не переписує вхідні файли. Без `--output` він записує локальний [results.json](results.json).

- [fixtures.json](fixtures.json) задає синтетичні пари та сценарії. Позитивна мітка в recorded-парі означає той самий typed ID за oracle. Вона не засвідчує буквальної взаємозамінності назв.
- `pairs` у результаті містить raw/normalized byte/rune JW, зворотний порядок аргументів, strict та inclusive перетини порогів і чинний title/fuzzy score. Для alias-пар використовуйте `FuzzyScore` і `RuneFuzzyScore`.
- `typed` містить спостереження конкретної сторінки. `RankComplete` означає, що всі потрібні для ранжування відповіді відомі. `AttemptCovered` означає, що всі потрібні відповіді однієї typed спроби відомі, зокрема записані помилки endpoint. `Decision=""` означає відсутність identity тільки в покритій спробі. `OracleOnPage` фіксує присутність у видачі, що передує ручному обмеженню до п’яти.
- `automatic` містить результат і записану HTTP-послідовність TMDB до AI-черги на 26 архівних файлах. Рядок із `Missing` не бере участі в порівнянні рішень. Poster-запити обслуговує чинний recorder окремо.
- `alias_contribution` містить зміни title score та окремий контрфактичний запуск `WithoutAlias` для lookup, який покращив бал. У цьому запуску видалено вміст однієї перевіреної успішної відповіді. Транспортний слот збережено. HTTP-вартість вимірюється окремим A/B/C.
- `comparisons` використовує перетин покриття всіх порівнюваних варіантів. `missing` перелічує точні GET без ключа API, зі сценаріями та варіантами, які їх потребували. Після отримання відповіді може відкритись наступна гілка з новими відсутніми ключами.

Перелік ключів для майбутнього окремого збору можна вивести без викликів API.

```powershell
(Get-Content -Raw -Encoding UTF8 "$research/results.json" | ConvertFrom-Json).missing |
    Where-Object source -ne 'synthetic' |
    Select-Object source,GET
```

Штатні контрольні запуски мають власні очікування для поточного дерева.

```powershell
python -B docs/reports/testdata/reverse-transliteration-live-ab/replay.py --compare-current
python -B docs/reports/testdata/manual-candidate-recovery/stage21.py
```
