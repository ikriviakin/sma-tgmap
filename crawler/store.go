package main

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ pool *pgxpool.Pool }

func openStore(ctx context.Context, cfg Config) (*Store, error) {
	if err := cfg.checkDB(); err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

type Channel struct {
	ID           int64
	Username     string // нижний регистр, может быть пустым
	Title        string
	About        *string
	Participants *int
	AccessHash   *int64
	Depth        *int
	Crawled      bool
}

// UpsertChannel добавляет канал или дополняет известные поля (пустые не затирают).
func (s *Store) UpsertChannel(ctx context.Context, c Channel) error {
	var crawledAt *time.Time
	if c.Crawled {
		now := time.Now()
		crawledAt = &now
	}
	_, err := s.pool.Exec(ctx, `
		insert into channels (id, username, title, about, participants, access_hash, depth, crawled_at)
		values ($1, nullif($2, ''), $3, $4, $5, $6, $7, $8)
		on conflict (id) do update set
			username     = coalesce(excluded.username, channels.username),
			title        = coalesce(excluded.title, channels.title),
			about        = coalesce(excluded.about, channels.about),
			participants = coalesce(excluded.participants, channels.participants),
			access_hash  = coalesce(excluded.access_hash, channels.access_hash),
			depth        = least(excluded.depth, channels.depth),
			crawled_at   = coalesce(excluded.crawled_at, channels.crawled_at)`,
		c.ID, c.Username, c.Title, c.About, c.Participants, c.AccessHash, c.Depth, crawledAt)
	if err != nil && isUniqueViolation(err) && c.Username != "" {
		// username переехал на другой канал — снимаем его со старого и повторяем.
		if _, err2 := s.pool.Exec(ctx, `update channels set username = null where username = $1 and id <> $2`, c.Username, c.ID); err2 != nil {
			return err2
		}
		return s.UpsertChannel(ctx, c)
	}
	return err
}

type Post struct {
	ChannelID    int64
	ID           int
	Date         time.Time
	Text         string
	Views        *int
	Forwards     *int
	FwdChannelID *int64
	FwdPostID    *int
	FwdDate      *time.Time
	Refs         []Ref
}

type Ref struct {
	Username string
	Kind     string // mention | link
}

func (s *Store) SavePosts(ctx context.Context, posts []Post) error {
	if len(posts) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, p := range posts {
		b.Queue(`
			insert into posts (channel_id, id, date, text, views, forwards, fwd_channel_id, fwd_post_id, fwd_date)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			on conflict (channel_id, id) do update set
				text = excluded.text, views = excluded.views, forwards = excluded.forwards`,
			p.ChannelID, p.ID, p.Date, p.Text, p.Views, p.Forwards, p.FwdChannelID, p.FwdPostID, p.FwdDate)
		for _, r := range p.Refs {
			b.Queue(`insert into mentions (channel_id, post_id, username, kind) values ($1, $2, $3, $4)
				on conflict do nothing`, p.ChannelID, p.ID, r.Username, r.Kind)
		}
	}
	return s.pool.SendBatch(ctx, b).Close()
}

type QueueItem struct {
	Username string
	Depth    int
}

func (s *Store) EnqueueSeeds(ctx context.Context, usernames []string) (int, error) {
	n := 0
	for _, u := range usernames {
		tag, err := s.pool.Exec(ctx, `
			insert into crawl_queue (username, depth) values ($1, 0)
			on conflict (username) do update set depth = 0 where crawl_queue.status = 'pending'`, u)
		if err != nil {
			return n, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// Enqueue кладёт найденный канал в очередь; повторное упоминание повышает приоритет.
func (s *Store) Enqueue(ctx context.Context, usernames map[string]int, depth int) error {
	b := &pgx.Batch{}
	for u, cnt := range usernames {
		b.Queue(`
			insert into crawl_queue (username, depth, refs) values ($1, $2, $3)
			on conflict (username) do update set
				refs = crawl_queue.refs + excluded.refs,
				depth = least(crawl_queue.depth, excluded.depth),
				updated_at = now()`, u, depth, cnt)
	}
	return s.pool.SendBatch(ctx, b).Close()
}

// NextPending — следующий канал: сначала мелкая глубина, затем самые упоминаемые.
func (s *Store) NextPending(ctx context.Context, maxDepth int) (QueueItem, bool, error) {
	var it QueueItem
	err := s.pool.QueryRow(ctx, `
		select username, depth from crawl_queue
		where status = 'pending' and depth <= $1
		order by depth, refs desc, username
		limit 1`, maxDepth).Scan(&it.Username, &it.Depth)
	if errors.Is(err, pgx.ErrNoRows) {
		return it, false, nil
	}
	return it, err == nil, err
}

func (s *Store) MarkQueue(ctx context.Context, username, status string, channelID int64, errText string) error {
	_, err := s.pool.Exec(ctx, `
		update crawl_queue set status = $2, channel_id = nullif($3::bigint, 0), error = nullif($4, ''), updated_at = now()
		where username = $1`, username, status, channelID, errText)
	return err
}

func (s *Store) CountDone(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select count(*) from crawl_queue where status = 'done'`).Scan(&n)
	return n, err
}

type postKey struct {
	ChannelID int64
	PostID    int
}

// LoadPostsForDedup — собственные посты (не репосты) с текстом.
func (s *Store) LoadPostsForDedup(ctx context.Context) ([]Post, error) {
	rows, err := s.pool.Query(ctx, `
		select channel_id, id, date, text from posts
		where fwd_channel_id is null and length(text) >= 60
		order by channel_id, date`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Post, error) {
		var p Post
		err := r.Scan(&p.ChannelID, &p.ID, &p.Date, &p.Text)
		return p, err
	})
}

// LoadUsernameMap — username (включая псевдонимы) -> id канала.
func (s *Store) LoadUsernameMap(ctx context.Context) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `
		select username, channel_id from crawl_queue where channel_id is not null
		union all
		select username, id from channels where username is not null`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var u string
		var id int64
		if err := rows.Scan(&u, &id); err != nil {
			return nil, err
		}
		out[u] = id
	}
	return out, rows.Err()
}

func (s *Store) LoadTitles(ctx context.Context) (map[int64]string, error) {
	rows, err := s.pool.Query(ctx, `select id, title from channels where title is not null`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var t string
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

func (s *Store) LoadMentions(ctx context.Context) (map[postKey][]string, error) {
	rows, err := s.pool.Query(ctx, `select channel_id, post_id, username from mentions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[postKey][]string{}
	for rows.Next() {
		var k postKey
		var u string
		if err := rows.Scan(&k.ChannelID, &k.PostID, &u); err != nil {
			return nil, err
		}
		out[k] = append(out[k], u)
	}
	return out, rows.Err()
}

// ReplaceCopies полностью пересчитывает таблицу copies.
func (s *Store) ReplaceCopies(ctx context.Context, copies []Copy) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from copies`); err != nil {
		return err
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"copies"},
		[]string{"dst_channel_id", "dst_post_id", "src_channel_id", "src_post_id", "similarity", "lag_seconds", "credited"},
		pgx.CopyFromSlice(len(copies), func(i int) ([]any, error) {
			c := copies[i]
			return []any{c.DstChannelID, c.DstPostID, c.SrcChannelID, c.SrcPostID, float32(c.Similarity), c.LagSeconds, c.Credited}, nil
		}))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) IsCrawled(ctx context.Context, id int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `select exists(select 1 from channels where id = $1 and crawled_at is not null)`, id).Scan(&ok)
	return ok, err
}

// CrawledChannelID — уже обойдённый канал с таким username (чтобы не тратить resolve).
func (s *Store) CrawledChannelID(ctx context.Context, username string) (int64, bool, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `select id from channels where username = $1 and crawled_at is not null`, username).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}
