# tgmap — полная техническая документация

Документ для того, кто хочет разобраться в проекте целиком: откуда берутся данные, что с ними происходит на каждом шаге, какие есть модули, функции, таблицы и эндпоинты, и почему всё сделано именно так.

Обзор для преподавателя (задача, методы, результаты) — в [../README.md](../README.md).

---

## Содержание

1. [Общая картина: полный цикл данных](#1-общая-картина-полный-цикл-данных)
2. [Настройки и окружение](#2-настройки-и-окружение)
3. [База данных](#3-база-данных)
4. [Краулер (`crawler/`, Go)](#4-краулер-crawler-go)
   - 4.1 [Команды и флаги](#41-команды-и-флаги)
   - 4.2 [main.go, config.go](#42-maingo-configgo)
   - 4.3 [telegram.go — подключение и вход](#43-telegramgo--подключение-и-вход)
   - 4.4 [crawl.go — обход каналов](#44-crawlgo--обход-каналов)
   - 4.5 [refs.go — упоминания и username](#45-refsgo--упоминания-и-username)
   - 4.6 [store.go — работа с БД](#46-storego--работа-с-бд)
   - 4.7 [dedup.go — поиск копипасты](#47-dedupgo--поиск-копипасты)
   - 4.8 [Тесты](#48-тесты)
5. [Аналитика (`analytics/`, Python)](#5-аналитика-analytics-python)
6. [Веб-сервер (`api/`, Go)](#6-веб-сервер-api-go)
7. [Фронтенд (`api/static/`)](#7-фронтенд-apistatic)
8. [Сквозной пример: путь одного поста](#8-сквозной-пример-путь-одного-поста)
9. [Решения и компромиссы](#9-решения-и-компромиссы)
10. [Проблемы, которые встретились, и как они решены](#10-проблемы-которые-встретились-и-как-они-решены)
11. [Полезные SQL-запросы](#11-полезные-sql-запросы)
12. [Как расширять проект](#12-как-расширять-проект)

---

## 1. Общая картина: полный цикл данных

```
 ┌───────────────┐
 │ seeds/news.txt│  22 стартовых username
 └──────┬────────┘
        │ crawler seed
        ▼
 ┌───────────────────────── PostgreSQL ──────────────────────────────┐
 │ crawl_queue ──► (crawler crawl) ──► channels, posts, mentions     │
 │                        ▲   │ новые username из репостов/упоминаний│
 │                        └───┘ (в очередь с depth+1)                 │
 │                                                                    │
 │ posts + mentions + channels ──► (crawler dedup) ──► copies         │
 │                                                                    │
 │ view edges = forward ∪ mention ∪ link ∪ copy                       │
 │                                                                    │
 │ edges + channels ──► (metrics.py) ──► metrics (PageRank, x, y...)  │
 └────────────┬──────────────────────────────┬────────────────────────┘
              │ export_gexf.py               │ api.exe (SQL → JSON)
              ▼                              ▼
       out/graph.gexf → Gephi         браузер: index.html + app.js (sigma.js)
```

**Порядок запуска (конвейер):**

| Шаг | Команда | Читает | Пишет |
|---|---|---|---|
| 0 | `docker compose up -d` | `db/schema.sql` (при первом старте) | пустые таблицы |
| 1 | `crawler login` | `.env` | `.session/session.json` |
| 2 | `crawler seed ../seeds/news.txt` | файл со списком | `crawl_queue` |
| 3 | `crawler crawl ...` | `crawl_queue`, Telegram API | `channels`, `posts`, `mentions`, `crawl_queue` |
| 4 | `crawler dedup` | `posts`, `mentions`, `channels`, `crawl_queue` | `copies` |
| 5 | `python metrics.py` | `channels`, `edges` | `metrics` |
| 6 | `python export_gexf.py` | `channels`, `edges` | `out/graph.gexf` |
| 7 | `api.exe` | всё перечисленное | HTTP-ответы |

Каждый шаг **идемпотентен**: `crawl` продолжает с места остановки, `dedup` и `metrics.py` полностью пересчитывают свои таблицы. После нового `crawl` нужно заново прогнать шаги 4–6 и перезапустить `api.exe` (или просто обновить страницу — API читает БД на каждый запрос, перезапуск нужен только если менялся код фронтенда, т.к. он встроен в бинарник).

---

## 2. Настройки и окружение

Все настройки — в файле `.env` в корне проекта (шаблон — `.env.example`). Его читают краулер, API и Python-скрипты.

| Переменная | Кто использует | Значение |
|---|---|---|
| `TG_APP_ID` | crawler | `api_id` с my.telegram.org |
| `TG_APP_HASH` | crawler | `api_hash` с my.telegram.org |
| `TG_PHONE` | crawler (`login -code`) | Номер в формате `+7...`; при QR-входе не нужен |
| `TG_SESSION` | crawler | Путь к файлу сессии, по умолчанию `.session/session.json` (относительно папки запуска) |
| `TG_PROXY` | crawler | `socks5://host:port`, если Telegram заблокирован; пусто — прямое подключение |
| `DATABASE_URL` | все | `postgres://tgmap:tgmap@localhost:55432/tgmap?sslmode=disable` |

**Где ищется `.env`:**
- краулер: `./.env`, затем `../.env` (запускается из `crawler/`);
- API: `./.env`, `../.env` и `<папка exe>/../.env` — поэтому `api.exe` работает из любой текущей папки;
- Python: `<корень проекта>/.env` (путь вычисляется от расположения скрипта).

**Docker Compose** ([../docker-compose.yml](../docker-compose.yml)) поднимает `postgres:16-alpine` с пользователем/паролем/БД `tgmap`, порт контейнера 5432 проброшен на **55432** хоста. Данные лежат в томе `pgdata`. При самом первом старте контейнер выполняет `db/schema.sql`. Полный сброс: `docker compose down -v`.

**Секреты:** `.env`, `.session/`, `*.session` в `.gitignore`. Файл сессии даёт полный доступ к аккаунту Telegram.

---

## 3. База данных

Схема — [../db/schema.sql](../db/schema.sql). Все `create` написаны с `if not exists` / `create or replace`, поэтому файл можно применять повторно к существующей БД:

```powershell
Get-Content db\schema.sql | docker compose exec -T db psql -U tgmap -d tgmap
```

### 3.1. `channels` — каналы

Содержит **и обойдённые** каналы, **и просто встреченные** (например, источник репоста, который сам не обходили).

| Колонка | Тип | Смысл |
|---|---|---|
| `id` | bigint PK | ID канала в Telegram (может быть больше 2³¹!) |
| `username` | text unique | Основной username в нижнем регистре, без `@`; может быть null |
| `title` | text | Название |
| `about` | text | Описание (только у обойдённых) |
| `participants` | integer | Число подписчиков |
| `access_hash` | bigint | Ключ доступа к каналу из `resolveUsername` (нужен для запросов к API) |
| `depth` | integer | Глубина обхода: 0 — стартовый |
| `crawled_at` | timestamptz | Когда обойдён; **null = канал встречен, но не обойдён** |

### 3.2. `posts` — посты обойдённых каналов

| Колонка | Тип | Смысл |
|---|---|---|
| `channel_id`, `id` | PK | Канал и номер поста в нём (ссылка: `t.me/<username>/<id>`) |
| `date` | timestamptz | Время публикации |
| `text` | text | Текст (подпись к медиа тоже сюда) |
| `views`, `forwards` | integer | Просмотры и пересылки |
| `fwd_channel_id` | bigint | Если пост — репост: из какого канала |
| `fwd_post_id` | integer | Номер оригинального поста |
| `fwd_date` | timestamptz | Время оригинала |

Индексы: по `fwd_channel_id` (частичный) и по `date`.

### 3.3. `mentions` — упоминания каналов в постах

| Колонка | Смысл |
|---|---|
| `channel_id`, `post_id` | Какой пост (FK на `posts`) |
| `username` | Кого упомянули (нижний регистр) |
| `kind` | `mention` (`@name`) или `link` (`t.me/name`) |

Хранится **username, а не ID**: упомянутый канал может быть ещё не известен. Сопоставление с ID делается в представлении `edges`.

### 3.4. `crawl_queue` — очередь обхода

| Колонка | Смысл |
|---|---|
| `username` PK | Что обходить |
| `depth` | Глубина (минимальная из всех путей, которыми его нашли) |
| `refs` | Сколько раз на него сослались — приоритет в очереди |
| `status` | `pending` / `done` / `skipped` (не канал) / `error` |
| `error` | Текст ошибки или причина пропуска |
| `channel_id` | В какой канал разрешился username — **так запоминаются псевдонимы** (`breakingmash` → Mash) |
| `updated_at` | Время последнего изменения |

### 3.5. `copies` — найденная копипаста

Пересчитывается целиком командой `crawler dedup`.

| Колонка | Смысл |
|---|---|
| `dst_channel_id`, `dst_post_id` | PK. Пост-копия (у каждого поста не больше одного источника) |
| `src_channel_id`, `src_post_id` | Пост-оригинал (самый ранний похожий) |
| `similarity` | Коэффициент Жаккара по шинглам, 0.5…1 |
| `lag_seconds` | Через сколько секунд после оригинала вышла копия |
| `credited` | Указан ли источник (`@`, ссылка или название в тексте) |

### 3.6. `metrics` — метрики и раскладка

Пересчитывается целиком скриптом `analytics/metrics.py`.

| Колонка | Смысл |
|---|---|
| `channel_id` PK | Канал (только обойдённые) |
| `pagerank` | PageRank по графу «цитирования» |
| `community` | Номер сообщества Louvain, 0 — самое большое (в интерфейсе показывается +1) |
| `in_strength` | Сумма весов входящих рёбер — сколько канал берёт |
| `out_strength` | Сумма весов исходящих рёбер — сколько берут у него |
| `x`, `y` | Координаты узла на карте (ForceAtlas2) |
| `computed_at` | Время расчёта |

### 3.7. Представление `edges` — рёбра графа

Главная точка сборки: **все типы связей в одном формате** `(src, dst, kind, weight)`, где `src` — источник, `dst` — кто берёт.

```sql
fwd:  posts с fwd_channel_id           → (fwd_channel_id, channel_id, 'forward', число репостов)
ref:  mentions, username → id канала   → (id упомянутого, channel_id, 'mention'|'link', число постов)
cp:   copies where not credited        → (src_channel_id, dst_channel_id, 'copy', число копий)
```

Сопоставление username → ID в `ref`: сначала `channels.username`, иначе `crawl_queue.channel_id` (псевдонимы). Петли (канал сам на себя) отбрасываются.

Копии **с** указанием источника в `copy` не попадают: если источник указан через `@`/ссылку, связь уже учтена как `mention`/`link`.

---

## 4. Краулер (`crawler/`, Go)

Один бинарник `crawler.exe` с подкомандами. Модуль `tgmap/crawler`.

| Файл | Ответственность |
|---|---|
| `main.go` | Разбор подкоманды, загрузка `.env`, Ctrl+C |
| `config.go` | Чтение переменных окружения |
| `telegram.go` | Подключение к Telegram, прокси, FloodWait, вход по QR/коду |
| `crawl.go` | Команды `seed` и `crawl`: обход каналов |
| `refs.go` | Извлечение `@упоминаний` и ссылок, работа с username |
| `store.go` | Все SQL-запросы |
| `dedup.go` | Команда `dedup`: поиск копипасты |
| `*_test.go` | Автотесты |

Зависимости: `gotd/td` (MTProto-клиент), `gotd/contrib` (middleware FloodWait и rate limit), `jackc/pgx/v5` (PostgreSQL), `joho/godotenv`, `golang.org/x/net/proxy` (SOCKS5), `golang.org/x/term` (скрытый ввод пароля), `golang.org/x/time/rate`, `skip2/go-qrcode`.

### 4.1. Команды и флаги

```
crawler login [-code]
crawler seed <file>
crawler crawl [-depth 1] [-days 30] [-max-channels 200] [-max-posts 1000] [-pause 3s]
crawler dedup [-threshold 0.5] [-window 48h] [-min-words 15]
```

| Команда | Флаг | По умолчанию | Смысл |
|---|---|---|---|
| `login` | `-code` | false | Входить по коду из Telegram вместо QR |
| `crawl` | `-depth` | 1 | Максимальная глубина от стартовых каналов |
| | `-days` | 30 | Брать посты за последние N дней |
| | `-max-channels` | 200 | Остановиться, когда в очереди станет N со статусом `done` |
| | `-max-posts` | 1000 | Не больше N постов с одного канала |
| | `-pause` | 3s | Пауза между каналами |
| `dedup` | `-threshold` | 0.5 | Минимальный Жаккар для копии |
| | `-window` | 48h | Максимальная задержка копии |
| | `-min-words` | 15 | Более короткие посты не сравниваются |

Для итогового датасета использовалось: `crawl -depth 1 -days 7 -max-posts 5000 -max-channels 80`.

### 4.2. `main.go`, `config.go`

**`main()`** — включает формат логов `ЧЧ:ММ:СС`, загружает `.env`, создаёт контекст, который отменяется по Ctrl+C (`signal.NotifyContext`), и вызывает `runLogin` / `runSeed` / `runCrawl` / `runDedup`. Любая ошибка → `log.Fatalf`.

**`Config`** — `AppID`, `AppHash`, `Phone`, `SessionPath`, `DatabaseURL`, `Proxy`.
- `loadConfig()` — читает переменные окружения (§2), подставляет путь сессии по умолчанию.
- `checkTelegram()` — ошибка, если нет `TG_APP_ID`/`TG_APP_HASH`.
- `checkDB()` — ошибка, если нет `DATABASE_URL`.

### 4.3. `telegram.go` — подключение и вход

**Константа `requestInterval = 700ms`** — не чаще одного запроса к API за этот интервал (~1,4 запроса/с).

**`loginMode`**: `requireSession` (для `crawl` — сессия обязана быть), `loginQR`, `loginCode`.

**`withTelegram(ctx, cfg, mode, fn)`** — обёртка, через которую идёт вся работа с Telegram:
1. Проверяет настройки, создаёт папку сессии.
2. Создаёт **FloodWait-waiter**: если Telegram отвечает `FLOOD_WAIT_N`, запрос автоматически повторяется через N секунд, в лог пишется предупреждение.
3. Создаёт **диспетчер обновлений** `tg.NewUpdateDispatcher()` и подписку `qrlogin.OnLoginToken` — нужно для QR-входа (Telegram присылает `UpdateLoginToken`, когда QR отсканирован).
4. Собирает `telegram.Options`: файловое хранилище сессии, middleware `[waiter, ratelimit]`.
5. Если задан `TG_PROXY` — парсит URL, создаёт SOCKS5-dialer (`proxy.FromURL`) и подставляет его в `dcs.Plain(...)` как способ соединения с дата-центрами Telegram.
6. `waiter.Run` → `client.Run` → `ensureAuth` → `fn(ctx, client.API())`.

**`ensureAuth`** — спрашивает `Auth().Status`. Если уже авторизован — ничего не делает. Иначе: QR → `qrAuth`, код → стандартный `auth.Flow` с `termAuth`, `requireSession` → ошибка «сначала выполни crawler login».

**`qrAuth`** — вызывает `client.QR().Auth(ctx, loggedIn, show)`:
- `show` получает токен, рисует QR в терминале (`ToSmallString`) и сохраняет PNG в `.session/login-qr.png` (удаляется после входа). Токен живёт ~30 с, библиотека сама вызывает `show` с новым токеном.
- Если у аккаунта двухфакторка, Telegram отвечает `SESSION_PASSWORD_NEEDED` → спрашивается пароль → `Auth().Password`.

**`termAuth`** — реализация интерфейса `auth.UserAuthenticator` для входа по коду:
- `Phone` — из `TG_PHONE` или с клавиатуры;
- `Code` — **печатает, куда отправлен код** (приложение / SMS / звонок / почта / Fragment / требуется почта) и следующий способ, затем читает код;
- `Password` — скрытый ввод через `term.ReadPassword` (если stdin не терминал — обычный ввод);
- `AcceptTermsOfService`, `SignUp` — регистрация новых аккаунтов не поддерживается.

**`runLogin`** — разбирает `-code`, вызывает `withTelegram` и печатает имя вошедшего пользователя (`users.getUsers(self)`).

### 4.4. `crawl.go` — обход каналов

**`runSeed(file)`** — читает файл построчно: убирает комментарии `#`, пустые строки, принимает формы `name`, `@name`, `https://t.me/name`. Все username → нижний регистр → `Store.EnqueueSeeds` (глубина 0).

**`runCrawl(args)`** — разбирает флаги в `CrawlOptions`, открывает БД, внутри `withTelegram(requireSession)` создаёт `Crawler` и вызывает `Run`.

**`Crawler.Run`** — основной цикл:
```
пока true:
    done := CountDone();  если done >= MaxChannels → стоп
    item := NextPending(MaxDepth); если нет → «очередь пуста», стоп
    id, n, err := crawlOne(item)
    если Ctrl+C → выйти (элемент остаётся pending — продолжим в следующий раз)
    errSkip → status=skipped;  другая ошибка → status=error;  иначе → status=done
    MarkQueue(...);  пауза Pause
```

**`Crawler.crawlOne(item)`** — обработка одного канала:
1. `CrawledChannelID(username)` — если канал с таким username уже обойдён, вернуть его ID (не тратим `resolveUsername`).
2. `resolve(username)` → `*tg.Channel`.
3. Заполняет `Channel` (ID, основной username, название, access_hash, глубина, подписчики).
4. `IsCrawled(id)` — если **тот же канал** уже обойдён под другим username (`mash`/`breakingmash`), только обновляет его данные и выходит.
5. `channels.getFullChannel` → описание и точное число подписчиков → `UpsertChannel`.
6. `fetchHistory` → посты и каналы-источники репостов.
7. Сохраняет источники репостов (`UpsertChannel` для каждого) и посты (`SavePosts`).
8. Ставит `crawled_at` (только **после** сохранения постов — чтобы сбой посередине не оставил «обойдённый» канал без постов).
9. Если `depth < MaxDepth` — собирает username всех источников репостов и всех упоминаний, считает, сколько раз встретился каждый, и вызывает `Enqueue(..., depth+1)`.

**`Crawler.resolve(username)`** — `contacts.resolveUsername`:
- `USERNAME_NOT_OCCUPIED` / `USERNAME_INVALID` → `errSkip` («username не существует»);
- результат не канал (пользователь/бот) → `errSkip`;
- канал — группа (`Megagroup`) → `errSkip`;
- иначе возвращает `*tg.Channel` с `access_hash`.

**`Crawler.fetchHistory(ch)`** — листает историю от новых к старым:
- `messages.getHistory(peer, offset_id, limit=100)`;
- для каждого `*tg.Message`: если дата раньше окна `Days` — стоп;
- заполняет `Post` (текст, просмотры, пересылки);
- если есть `fwd_from` с `PeerChannel` другого канала — записывает `fwd_channel_id`, `fwd_post_id`, `fwd_date`, а метаданные канала-источника берёт из `chats` того же ответа (Telegram присылает их вместе с сообщениями — дополнительный запрос не нужен);
- собирает URL из скрытых ссылок (`MessageEntityTextURL`) и вызывает `extractRefs(text, urls, self)`, где `self` — все username текущего канала;
- останавливается на `MaxPosts` или когда страница неполная (история кончилась).

### 4.5. `refs.go` — упоминания и username

**Регулярные выражения:**
- `mentionRe`: `@username` (5–32 символа, начинается с буквы), перед `@` не должно быть буквы/цифры — иначе это e-mail (`news@mail.ru`);
- `linkRe`: `t.me/name`, `telegram.me/name`, `t.me/s/name`, с `http(s)://` и без.

**`reservedPaths`** — служебные пути `t.me`, которые не являются каналами: `joinchat`, `addstickers`, `share`, `proxy`, `c`, `s`, …

**`extractRefs(text, urls, self)`** → `[]Ref{Username, Kind}`: находит упоминания и ссылки, приводит к нижнему регистру, отбрасывает сам канал, служебные пути и **username на `bot`** (это боты-пользователи; экономим запросы `resolveUsername`), убирает дубли.

**`channelUsernames(ch)`** — все активные username канала. Важно: у каналов с несколькими username (коллекционные/доп. имена) поле `Username` **пустое**, а имена лежат в `Usernames`. **`primaryUsername(ch)`** — первый из них.

**`isUniqueViolation(err)`** — проверка кода PostgreSQL `23505`.

### 4.6. `store.go` — работа с БД

`Store` — обёртка над пулом соединений `pgxpool`. `openStore` подключается и делает `Ping`.

| Метод | Что делает |
|---|---|
| `UpsertChannel(c)` | `insert ... on conflict (id) do update` с `coalesce` — пустые поля **не затирают** известные; `depth = least(...)`. Если username уже занят другим каналом (каналы меняют имена) — снимает его со старого и повторяет |
| `SavePosts(posts)` | Пакетом (`pgx.Batch`): посты (`on conflict` обновляет текст/просмотры) и их упоминания |
| `EnqueueSeeds(names)` | В очередь с глубиной 0; существующий pending-элемент получает глубину 0 |
| `Enqueue(map[name]count, depth)` | Новые — вставляются; существующие — `refs += count`, `depth = least(...)` |
| `NextPending(maxDepth)` | `status='pending' and depth<=maxDepth order by depth, refs desc, username limit 1` |
| `MarkQueue(name, status, id, err)` | Обновляет статус, `channel_id` (`$3::bigint` — см. §10), ошибку |
| `CountDone()` | Число `done` в очереди |
| `IsCrawled(id)` | Обойдён ли канал с таким ID |
| `CrawledChannelID(name)` | ID обойдённого канала с таким основным username |
| `LoadPostsForDedup()` | Собственные посты (не репосты) длиной ≥ 60 символов |
| `LoadUsernameMap()` | username → ID: из `crawl_queue.channel_id` (псевдонимы) и `channels.username` |
| `LoadTitles()` | ID → название |
| `LoadMentions()` | (канал, пост) → список упомянутых username |
| `ReplaceCopies(copies)` | В одной транзакции: `delete from copies` + быстрая вставка `COPY FROM` |

### 4.7. `dedup.go` — поиск копипасты

**Константы:** `numHashes=128`, `lshBands=32`, `lshRows=4`, `shingleK=3`, `maxBucket=300`.

**Конвейер `runDedup`:**
```
LoadPostsForDedup ─► buildDocs ─► findCopies ─► атрибуция (mentions + titles) ─► ReplaceCopies
```

**Подготовка текста:**
- `normalizeText(s)` — удаляет URL, `t.me/...`, `@...` (регулярка `noiseRe`), переводит в нижний регистр, `ё→е`, всё кроме букв/цифр → пробел, схлопывает пробелы.
- `boilerplateLines(texts)` — для **одного канала** считает, в скольких постах встречается каждая нормализованная строка. Строки, которые встречаются в ≥ max(3, 3% постов), — подписи («подписывайтесь на…», «наш канал в MAX»).
- `cleanTokens(text, boiler)` — разбивает текст по строкам, выкидывает подписи, возвращает слова.
- `shingleSet(tokens)` — все тройки подряд идущих слов → 64-битный хеш FNV-1a (между словами байт `0`, чтобы «аб в» ≠ «а бв») → отсортированный массив без повторов.

**MinHash:**
- `mix64(x)` — хеш-функция splitmix64 (быстрая, хорошо перемешивает биты).
- `minhashSeeds` — 128 разных «солей». i-я хеш-функция: `h_i(x) = mix64(x XOR seed_i)`.
- `minhash(shingles)` — для каждой из 128 функций минимум по всем шинглам. Свойство: `P(sig_a[i] == sig_b[i]) = Jaccard(a, b)`.
- `jaccard(a, b)` — точный Жаккар слиянием двух отсортированных массивов за O(|a|+|b|).

**`buildDocs(posts, minTokens)`** — группирует тексты по каналам, считает подписи для каждого канала, затем для каждого поста: токены → если меньше `minTokens` — пропуск → шинглы → MinHash → `dedupDoc`.

**`findCopies(docs, opts)`:**
1. **LSH:** для каждого документа и каждой из 32 полос считается ключ корзины — хеш от номера полосы и 4 значений подписи. Документ кладётся в 32 корзины.
2. Для каждой корзины размером от 2 до `maxBucket` перебираются пары:
   - один канал → пропуск;
   - пара уже проверялась (`checked`) → пропуск;
   - определяется ранний и поздний пост; задержка `≤ 0` (одновременно — непонятно, кто первый) или `> Window` → пропуск;
   - точный Жаккар `< Threshold` → пропуск;
   - для позднего поста запоминается **самый ранний** найденный источник (при равенстве времени — с большим сходством).
3. Результат — по одному `Copy` на каждый пост-копию.

**Атрибуция** (в `runDedup`): копия `credited`, если
- среди упоминаний поста-копии есть username, который (через `LoadUsernameMap`) указывает на канал-источник, **или**
- `mentionsTitle(text, title)` — в нормализованном тексте копии встречается часть названия канала-источника. Название режется по `. | • — – - : « » " ( )`; части короче 3 символов и общие слова (`новости`, `главное`, `live`, …) игнорируются; совпадение ищется по границам слов (поэтому «Тассовать» не совпадёт с «ТАСС»).

**Сложность:** подготовка O(N·L·128); сравнения — только внутри корзин (на наших данных 397 вместо ~49 млн).

### 4.8. Тесты

```powershell
cd crawler; go test ./...
```

| Тест | Проверяет |
|---|---|
| `TestExtractRefs` | `@` и `t.me`-ссылки находятся; e-mail, боты, `joinchat`, ссылки на себя — нет |
| `TestChannelUsernames` | Каналы с несколькими username, неактивные имена не учитываются |
| `TestNormalizeText` | Эмодзи, ссылки, `@`, `ё` |
| `TestMentionsTitle` | Атрибуция по названию: «Минобороны России:», «сообщает ТАСС», «РЕН ТВ|Новости»; «Тассовать» и общие слова — не атрибуция |
| `TestMinhashApproximatesJaccard` | Оценка MinHash близка к точному Жаккару |
| `TestFindCopies` | Копия с другой подписью находится; источником берётся **самый ранний** пост; рерайт и копия внутри одного канала — не копии; задержка считается верно |

---

## 5. Аналитика (`analytics/`, Python)

Виртуальное окружение — `analytics/.venv`. Зависимости (`requirements.txt`): `networkx`, `psycopg[binary]`, `python-dotenv`, `numpy`, `scipy` (последние два нужны networkx для PageRank).

### 5.1. `export_gexf.py`

```powershell
.venv\Scripts\python export_gexf.py [--all] [-o путь]
```

**`load_graph(conn, include_all)`** → `nx.DiGraph`:
- узлы — каналы с `crawled_at is not null` (с `--all` — все известные). Атрибуты: `label`, `username`, `participants`, `crawled`, `depth`;
- рёбра — из `edges`, только между узлами графа. Веса разных типов одной пары **суммируются** в `weight`, по отдельности сохраняются в атрибутах `forward`, `mention`, `link`, `copy`.

**`add_metrics(g)`** — добавляет узлам:
- `pagerank` — `nx.pagerank(g.reverse(), weight="weight")`. Граф развёрнут, чтобы «голосовал» потребитель за источник;
- `community` — `nx.community.louvain_communities(g.to_undirected(), weight="weight", seed=42)`;
- `in_strength`, `out_strength` — взвешенные степени.

**`main()`** — считает, пишет `out/graph.gexf`, печатает число узлов/рёбер/сообществ и топ-15 по PageRank.

**В Gephi:** Appearance → Nodes → Color → Partition → `community`; Size → Ranking → `pagerank`; Layout → ForceAtlas 2. Фильтр копипасты: Filters → Attributes → Range → `copy` > 0.

### 5.2. `metrics.py`

```powershell
.venv\Scripts\python metrics.py
```

Импортирует `load_graph` и `add_metrics` из `export_gexf.py`, затем:

**`renumber_communities(g)`** — Louvain нумерует сообщества произвольно; перенумерация по убыванию размера даёт **стабильные цвета** в интерфейсе (0 — самое большое).

**`layout(g)`** — координаты для карты:
1. Строит неориентированный граф; веса пар A→B и B→A складываются.
2. Вес для раскладки — `1 + ln(1 + weight)`: без логарифма толстые внутрихолдинговые связи стягивают всё в точку.
3. `nx.forceatlas2_layout(linlog=True, scaling_ratio=4, seed=42, max_iter=600)` — только для узлов со связями. Режим LinLog лучше разделяет кластеры.
4. Изолированные узлы ставятся **кольцом** вокруг графа на расстоянии 1,15 × (95-й перцентиль расстояния от центра) — иначе они улетают на край и сжимают карту.

**`main()`** — `delete from metrics` + вставка всех строк в одной транзакции.

---

## 6. Веб-сервер (`api/`, Go)

Модуль `tgmap/api`. Зависимости: только `pgx` и `godotenv` (тяжёлый gotd не нужен — сборка за секунды).

```powershell
cd api; go build -o api.exe .; .\api.exe [-addr :8787]
```

### 6.1. `main.go`

- Загружает `.env` (см. §2), создаёт пул `pgxpool`.
- Маршрутизация — стандартный `http.ServeMux` с шаблонами Go 1.22 (`GET /api/channels/{id}`).
- Статика (`static/`) **встроена в бинарник** через `//go:embed static` и отдаётся `http.FileServerFS`. Поэтому после правки HTML/CSS/JS нужно пересобрать `api.exe`.
- `logRequests` — middleware, пишет в лог метод, путь, время ответа.
- `writeJSON(w, v)`, `fail(w, err)` (`pgx.ErrNoRows` → 404, иначе 500 + лог), `pathID(r)`.

### 6.2. Эндпоинты (`handlers.go`)

ID каналов в JSON передаются **строками** (`json:",string"`): в JS большие целые теряют точность, а graphology использует строки как ключи узлов.

#### `GET /api/stats`

```json
{ "channels": 80, "posts": 14967, "edges": 476, "copies": 180,
  "copies_uncredited": 149, "communities": 13 }
```
`edges` — все строки представления `edges` (включая связи с необойдёнными каналами).

#### `GET /api/graph`

```json
{
  "nodes": [ { "id": "1003698528", "label": "IZ.RU", "username": "izvestia",
               "participants": 133623, "pagerank": 0.0528, "community": 6,
               "x": -612.3, "y": 140.8, "seed": true } ],
  "edges": [ { "src": "1310155678", "dst": "1003698528", "kind": "copy", "weight": 34 } ]
}
```
Только обойдённые каналы и рёбра между ними. Рёбра **не агрегированы** по типам — фильтрацию и сложение делает фронтенд.

#### `GET /api/channels/{id}`

```json
{
  "id": "1003698528", "title": "IZ.RU", "username": "izvestia", "about": "...",
  "participants": 133623, "seed": true, "pagerank": 0.0528, "community": 6,
  "posts": 437, "forwards": 26,
  "copied": 36, "copied_uncredited": 35, "copied_from": 49,
  "sources":   [ { "id": "...", "title": "РЕН ТВ|Новости", "username": "rentv_news", "crawled": true,
                   "forward": 2, "mention": 0, "link": 5, "copy": 34, "total": 41 } ],
  "consumers": [ ... ]
}
```
- `copied` — сколько постов канала оказались копиями чужих; `copied_from` — сколько раз скопировали его.
- `sources` / `consumers` — `neighbors(r, id, sources bool)`: группировка `edges` по соседу с суммами по каждому типу, топ-15 по сумме. Направление выбирается подстановкой имён колонок (`src`/`dst`) из констант — пользовательский ввод в SQL не попадает, ID передаётся параметром `$1`.

#### `GET /api/channels/{id}/copies?dir=in|out`

- `in` (по умолчанию) — что этот канал скопировал (`dst_channel_id = id`);
- `out` — что скопировали у него (`src_channel_id = id`).

```json
[ { "src": { "channel_id": "...", "title": "РЕН ТВ|Новости", "username": "rentv_news",
             "post_id": 12345, "date": "2026-11-30T12:19:00Z", "text": "..." },
    "dst": { ... },
    "similarity": 0.95, "lag_seconds": 60, "credited": false } ]
```
До 50 последних пар, сортировка по дате копии.

---

## 7. Фронтенд (`api/static/`)

Без сборщиков и фреймворков: `index.html`, `style.css`, `app.js`. Библиотеки с CDN cdnjs: **graphology 0.25.4** (структура графа) и **sigma.js 2.4.0** (отрисовка в WebGL). Для работы нужен интернет.

### 7.1. Разметка (`index.html`)

- `header.topbar` — название, блок статистики `#stats`, поиск `#search` с подсказками `<datalist id="channel-list">`;
- `section.map` — контейнер графа `#graph`, легенда с фильтрами `#kind-filters`, всплывающая подсказка `#tooltip`;
- `aside.panel` — пустое состояние (`#panel-empty` с топом источников `#top-list`) и карточка канала `#panel-content`.

### 7.2. Стили (`style.css`)

Цвета заданы переменными в `:root` (`--copy` красный, `--forward` синий, `--ok` зелёный и т.д.). Раскладка — flex: карта + панель 440 px справа. На ширине ≤ 900 px панель уходит под карту, статистика скрывается, легенда сжимается.

### 7.3. Логика (`app.js`)

**Константы:**
- `KINDS` — подписи и цвета типов связей; `KIND_ORDER = [copy, forward, link, mention]` — порядок приоритета (если между парой есть копипаста, ребро красное);
- `PALETTE` — 12 цветов сообществ; `communityColor(c)` — цвет или серый для «хвоста»;
- `state` — `nodes` (Map id → узел из API), `edges` (сырые рёбра), `enabled` (включённые типы), `selected`, `hovered`, `copiesDir`.

**Загрузка:**
- `api(path)` — `fetch` + проверка статуса + JSON.
- `init()` — параллельно грузит `/api/stats` и `/api/graph`; добавляет узлы в `graphology.DirectedGraph` (размер `3 + √pagerank × 55`, цвет по сообществу, координаты из `metrics`); создаёт `Sigma` с редьюсерами и обработчиками событий (`clickNode`, `clickStage`, `enterNode`, `leaveNode`); строит фильтры, рёбра, топ и поиск; если в адресе есть `#id` — сразу выбирает канал.
- `renderStats(s)` — блок цифр в шапке.

**Рёбра и фильтры:**
- `rebuildEdges()` — удаляет все рёбра графа, складывает веса включённых типов по парам (src, dst), добавляет **одно ребро на пару**: цвет — по первому типу из `KIND_ORDER`, который есть у пары; толщина `0.6 + 0.7·log₂(1 + weight)`.
- `renderFilters()` — чекбоксы с суммарными весами каждого типа; изменение → `rebuildEdges()`.

**Подсветка (механизм sigma «reducers» — функции, которые меняют вид узла/ребра при каждой отрисовке, не трогая данные):**
- `focusSet()` — выбранный/наведённый узел и его соседи;
- `nodeReducer` — узлы вне фокуса серые и без подписи, в фокусе — с подписью поверх;
- `edgeReducer` — рёбра, не касающиеся центра, скрыты; касающиеся — толще.
- `showTooltip(node)` — название, username, подписчики рядом с узлом (`graphToViewport`).

**Карточка канала:**
- `select(id)` — запоминает выбор, пишет `#id` в адрес, плавно наводит камеру (`camera.animate`), грузит `/api/channels/{id}`, рисует карточку и подгружает копии. Защита от гонок: если пока шёл запрос, выбрали другой канал, ответ игнорируется.
- `renderChannel(c)` — шапка (цвет сообщества, ссылка на t.me, бейджи), сетка из 6 показателей, **полоса структуры ленты** (своё / репосты / копии с источником / без), таблицы соседей, вкладки копий.
- `roleBadge(c)` — первоисточник / агрегатор / ретранслятор по соотношению сумм весов `consumers` и `sources` (порог ×2, минимум 5 связей).
- `renderNeighbors(list)` — таблица: название, мини-полоса по типам связей, сумма. Строка кликабельна, если канал есть на карте.
- `bindChannelPanel(box, c)` — обработчики кликов по строкам и вкладкам.
- `loadCopies(id)`, `renderCopy(p)`, `postLink(p)`, `lagText(sec)` — карточки «оригинал / копия» с процентом совпадения, задержкой («через 4 мин»), меткой источника и ссылками на посты.

**Список и поиск:**
- `renderTopList()` — 12 каналов с наибольшим PageRank.
- `setupSearch()` — подсказки «Название (@username)»; поиск по точному совпадению, по username или по подстроке.

Все строки из данных вставляются в HTML через `esc()` (экранирование), так что текст поста не может внедрить разметку.

---

## 8. Сквозной пример: путь одного поста

Возьмём реальную пару из данных: новость РЕН ТВ, которая через 24 секунды дословно появилась у Известий.

1. **`crawler seed`** кладёт `izvestia` в `crawl_queue` (depth 0, pending).
2. **`crawler crawl`** берёт `izvestia` → `resolveUsername` → `getFullChannel` → `UpsertChannel` (IZ.RU, 133 тыс. подписчиков).
3. `fetchHistory` листает 437 постов за неделю. Нужный пост — обычный (не репост), без упоминаний, в конце подпись «😎 Больше новостей IZ RU в MAX».
4. За неделю Известия 2 раза репостнули РЕН ТВ и 5 раз дали ссылку `t.me/rentv_news/...` → `rentv_news` попадает в очередь с depth 1, а каждое новое упоминание увеличивает его `refs` (итого 6). Высокий `refs` поднимает его в очереди.
5. Позже `crawl` обходит `rentv_news` — оригинал того же текста попадает в `posts`, только с подписью «💪 РЕН ТВ ждет вас в MAX».
6. **`crawler dedup`**:
   - обе подписи встречаются в ≥3% постов своих каналов → `boilerplateLines` их вырезает;
   - остальной текст совпадает → шинглы почти одинаковы → подписи MinHash совпадают в большинстве позиций → хотя бы одна из 32 полос одинакова → пара в одной корзине LSH;
   - точный Жаккар 1,0 ≥ 0,5 (после удаления подписей тексты совпадают полностью), разные каналы, РЕН ТВ раньше на 24 с → копия;
   - в тексте Известий нет ни `@rentv_news`, ни «РЕН ТВ» → `credited = false`;
   - строка в `copies`: `(dst=IZ.RU/пост, src=РЕН ТВ/пост, 1.0, 24, false)`.
7. **Представление `edges`** теперь содержит `(РЕН ТВ → IZ.RU, copy, 34)` — 34 копии без источника за неделю (ещё одна, 35-я, была с указанием источника и в `copy` не входит). Рядом лежат `(РЕН ТВ → IZ.RU, link, 5)` и `(…, forward, 2)`.
8. **`metrics.py`** учитывает это ребро в PageRank (РЕН ТВ получает «голос» от Известий), в Louvain (РЕН ТВ и Известия оказываются в одном сообществе) и в раскладке (узлы рядом).
9. **Браузер:** `/api/graph` отдаёт ребро с `kind: "copy"` → `rebuildEdges` рисует красную стрелку РЕН ТВ → IZ.RU. Клик по IZ.RU → `/api/channels/...` → в «У кого берёт» РЕН ТВ на первом месте (сумма 41, полоса почти целиком красная) → вкладка «Что он скопировал» → `/copies?dir=in` → карточка «100% совпадение · через 1 мин · без источника» с обоими текстами и ссылками на посты.

---

## 9. Решения и компромиссы

| Решение | Почему | Цена |
|---|---|---|
| MTProto от имени пользователя, а не Bot API | Бот не может читать произвольные публичные каналы | Нужен аккаунт, бережный режим запросов |
| Go для краулера | Надёжная параллельность и обработка ошибок, один бинарник, быстрый MinHash | Тяжёлая первая сборка `gotd` (~3–4 ГБ RAM) |
| Python для метрик | PageRank, Louvain, ForceAtlas2 есть готовые и проверенные | Второй язык в проекте |
| PostgreSQL вместо файлов | Очередь переживает перезапуск, связи удобно собирать SQL-представлением | Нужен Docker |
| BFS с приоритетом по `refs` | При ограничении в 80 каналов обходятся самые значимые соседи | Выборка зависит от стартовых каналов |
| Хранить username в `mentions` | Упомянутый канал может быть ещё неизвестен; ID появится позже | Сопоставление в `edges` через два источника |
| Шинглы из слов (k=3), а не символов | Устойчиво к мелким правкам, мало ложных совпадений на русском | Не ловит рерайт |
| Порог 0,5 | По ручной проверке пары ≥ 0,5 — настоящие копии; ниже начинаются «одна тема своими словами» | Пограничные копии теряются |
| Источник = самый ранний пост | Иначе цепочка ТАСС → Коммерсант → Соловьёв дала бы ложное ребро Коммерсант → Соловьёв | Не видно реальных цепочек перепечатки |
| В `copy` только копии без источника | Копии с источником уже видны как `mention`/`link` | — |
| Фронтенд без сборки | Не нужен Node.js, всё в одном `api.exe` | CDN → нужен интернет |
| Раскладка считается заранее в Python | Детерминированная, одинаковая у всех, страница не «прыгает» | После нового обхода надо пересчитать |

---

## 10. Проблемы, которые встретились, и как они решены

| Симптом | Причина | Решение |
|---|---|---|
| `fatal error: out of memory` при `go build` | Пакет `gotd/td/tg` — сотни тысяч строк сгенерированного кода; на машине 3,8 ГБ RAM, Docker забирает ещё ~2 ГБ | `$env:GOGC=10; go build -p 1 ...` (один поток, агрессивная сборка мусора). Повторные сборки быстрые — пакет в кеше |
| `password authentication failed` на порту 5433 | Порт 5433 занят другим PostgreSQL внутри WSL (`wslrelay`) | Порт базы перенесён на **55432** |
| `crawler login` молча висит | Серверы Telegram недоступны напрямую | Поддержка `TG_PROXY=socks5://127.0.0.1:10808` |
| Код входа «отправлен в приложение», но не приходит | Telegram не доставляет коды для некоторых входов (новый `api_id`, прокси) | Вход по **QR-коду** (по умолчанию) |
| `crawler.exe` не перезаписывается при сборке | Файл запущен | Windows разрешает переименовать запущенный exe: `mv crawler.exe crawler.old.exe` |
| У Mash пустой username, канал обходится повторно | Каналы с несколькими username хранят их в `Usernames`, а не `Username` | `channelUsernames` / `primaryUsername`, проверка `IsCrawled(id)`, псевдонимы в `crawl_queue.channel_id` |
| `unable to encode 2856137433 into binary format for int4` | В `nullif($3, 0)` PostgreSQL вывел тип параметра из литерала `0` как int4 | Явный тип: `nullif($3::bigint, 0)` |
| `ModuleNotFoundError: numpy` | networkx использует scipy-реализацию PageRank | Добавлены `numpy`, `scipy` в requirements |
| Изолированные узлы растягивают карту | ForceAtlas2 отталкивает их без притяжения | Раскладка только связных узлов, изоляты — кольцом |
| `listen tcp :8080: bind` | Порт 8080 занят | Сервер по умолчанию на **8787** |

---

## 11. Полезные SQL-запросы

Подключение: `docker compose exec db psql -U tgmap -d tgmap`

```sql
-- Прогресс обхода
select status, depth, count(*) from crawl_queue group by 1, 2 order by 2, 1;

-- Ошибки и пропуски
select username, status, error from crawl_queue where status in ('error', 'skipped');

-- Самые сильные связи с названиями
select s.title src, d.title dst, e.kind, e.weight
from edges e join channels s on s.id = e.src join channels d on d.id = e.dst
order by e.weight desc limit 30;

-- Кто у кого копирует
select s.title src, d.title dst, count(*) n, sum(credited::int) credited,
       round(avg(lag_seconds) / 60) avg_lag_min
from copies c join channels s on s.id = c.src_channel_id join channels d on d.id = c.dst_channel_id
group by 1, 2 order by n desc limit 20;

-- Доля копий в ленте каждого стартового канала
select d.title,
       count(c.*) copied, count(*) own_posts,
       round(100.0 * count(c.*) / count(*), 1) pct
from posts p join channels d on d.id = p.channel_id
left join copies c on c.dst_channel_id = p.channel_id and c.dst_post_id = p.id
where p.fwd_channel_id is null and d.depth = 0
group by 1 order by pct desc;

-- Состав сообществ
select m.community + 1 as community, count(*), string_agg(c.title, ', ' order by m.pagerank desc)
from metrics m join channels c on c.id = m.channel_id group by 1 order by 1;

-- Каналы, которые часто упоминают, но не обошли (кандидаты на следующий обход)
select username, refs from crawl_queue where status = 'pending' order by refs desc limit 20;
```

---

## 12. Как расширять проект

**Добрать каналы.** Просто запустить `crawl` с большим `-max-channels` — продолжит с очереди. Для глубины 2: `-depth 2`. Затем `dedup` → `metrics.py` → обновить страницу.

**Новый тип связи.** Добавить источник данных (таблицу) → добавить CTE в представление `edges` с `kind = 'новый'` → добавить тип в `KINDS`/`KIND_ORDER` в `app.js` и атрибут в `export_gexf.py`. Всё остальное (API, метрики, фильтры) подхватит автоматически.

**Новая метрика узла.** Посчитать в `add_metrics` (`export_gexf.py`) → добавить колонку в `metrics` (`schema.sql`) и в `insert` в `metrics.py` → отдать в `Node`/`ChannelInfo` (`handlers.go`) → показать в `renderChannel` (`app.js`).

**Каскады.** Для каждого исходного поста все его копии и репосты уже есть: `copies` (`src_post_id`, `lag_seconds`) и `posts` (`fwd_post_id`, `fwd_date`). Новый эндпоинт `/api/posts/{channel}/{id}/cascade` + временная шкала на фронтенде.

**Рерайт (семантическая копипаста).** Эмбеддинги текстов (например, `sentence-transformers` в Python) → ближайшие соседи по косинусному сходству внутри окна 48 ч → отдельный `kind = 'rewrite'`.

**Реклама.** Пометка постов с `erid`/«реклама» в тексте → исключение их упоминаний из `edges` (условие в CTE `ref`).
