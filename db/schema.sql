-- Каналы: и обойденные краулером, и просто встреченные (как источник репоста).
create table if not exists channels (
    id            bigint primary key,          -- Telegram channel id
    username      text unique,                 -- в нижнем регистре, без @
    title         text,
    about         text,
    participants  integer,
    access_hash   bigint,                      -- только из resolveUsername (не min)
    depth         integer,                     -- глубина обхода (0 = seed)
    crawled_at    timestamptz                  -- null = канал встречен, но не обойдён
);

-- Посты обойденных каналов.
create table if not exists posts (
    channel_id      bigint  not null references channels(id),
    id              integer not null,
    date            timestamptz not null,
    text            text not null default '',
    views           integer,
    forwards        integer,
    fwd_channel_id  bigint,                    -- репост из канала
    fwd_post_id     integer,
    fwd_date        timestamptz,               -- когда вышел оригинал (для каскадов)
    primary key (channel_id, id)
);
create index if not exists posts_fwd_idx on posts (fwd_channel_id) where fwd_channel_id is not null;
create index if not exists posts_date_idx on posts (date);

-- Упоминания других каналов в постах: @username и ссылки t.me/username.
create table if not exists mentions (
    channel_id  bigint  not null,
    post_id     integer not null,
    username    text    not null,              -- нижний регистр
    kind        text    not null,              -- 'mention' | 'link'
    primary key (channel_id, post_id, username, kind),
    foreign key (channel_id, post_id) references posts (channel_id, id)
);
create index if not exists mentions_username_idx on mentions (username);

-- Очередь обхода (BFS по username). Переживает перезапуск краулера.
create table if not exists crawl_queue (
    username     text primary key,             -- нижний регистр
    depth        integer not null,
    refs         integer not null default 1,   -- сколько раз на него сослались (приоритет)
    status       text not null default 'pending',  -- pending | done | skipped | error
    error        text,
    channel_id   bigint,
    updated_at   timestamptz not null default now()
);
create index if not exists crawl_queue_pick_idx on crawl_queue (status, depth, refs desc);

-- Копипаста: пост dst — почти дословная копия более раннего поста src из другого канала.
-- Заполняется командой `crawler dedup` (полный пересчёт).
create table if not exists copies (
    dst_channel_id  bigint  not null,
    dst_post_id     integer not null,
    src_channel_id  bigint  not null,
    src_post_id     integer not null,
    similarity      real    not null,   -- Жаккар по шинглам из 3 слов
    lag_seconds     integer not null,   -- через сколько после оригинала вышла копия
    credited        boolean not null,   -- копия упоминает/ссылается на источник
    primary key (dst_channel_id, dst_post_id)
);
create index if not exists copies_src_idx on copies (src_channel_id, src_post_id);

-- Метрики и раскладка графа для веб-интерфейса. Пишет analytics/metrics.py.
create table if not exists metrics (
    channel_id    bigint primary key references channels(id),
    pagerank      double precision not null,
    community     integer not null,           -- 0 = самое большое сообщество
    in_strength   double precision not null,  -- сколько канал берёт у других
    out_strength  double precision not null,  -- сколько берут у него
    x             double precision not null,
    y             double precision not null,
    computed_at   timestamptz not null default now()
);

-- Рёбра графа. Направление = поток информации: src (источник) -> dst (кто берёт).
-- 'copy' — только копии БЕЗ указания источника (с указанием уже попали в mention/link).
create or replace view edges as
with fwd as (
    select p.fwd_channel_id as src, p.channel_id as dst, 'forward'::text as kind, count(*) as weight
    from posts p
    where p.fwd_channel_id is not null and p.fwd_channel_id <> p.channel_id
    group by 1, 2
), ref as (
    -- username -> канал: основной username из channels или любой псевдоним, разрешённый краулером
    select coalesce(c.id, q.channel_id) as src, m.channel_id as dst, m.kind, count(distinct m.post_id) as weight
    from mentions m
    left join channels c on c.username = m.username
    left join crawl_queue q on q.username = m.username and q.channel_id is not null
    where coalesce(c.id, q.channel_id) is not null
      and coalesce(c.id, q.channel_id) <> m.channel_id
    group by 1, 2, 3
), cp as (
    select src_channel_id as src, dst_channel_id as dst, 'copy'::text as kind, count(*) as weight
    from copies
    where not credited
    group by 1, 2
)
select * from fwd
union all
select * from ref
union all
select * from cp;
