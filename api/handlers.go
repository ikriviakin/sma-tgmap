package main

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// --- /api/stats ---

type Stats struct {
	Channels         int `json:"channels"`
	Posts            int `json:"posts"`
	Edges            int `json:"edges"`
	Copies           int `json:"copies"`
	CopiesUncredited int `json:"copies_uncredited"`
	Communities      int `json:"communities"`
}

func (s *server) stats(w http.ResponseWriter, r *http.Request) {
	var st Stats
	err := s.db.QueryRow(r.Context(), `
		select
			(select count(*) from channels where crawled_at is not null),
			(select count(*) from posts),
			(select count(*) from edges),
			(select count(*) from copies),
			(select count(*) from copies where not credited),
			(select count(distinct community) from metrics)`).
		Scan(&st.Channels, &st.Posts, &st.Edges, &st.Copies, &st.CopiesUncredited, &st.Communities)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, st)
}

// --- /api/graph ---

type Node struct {
	ID           int64   `json:"id,string"`
	Label        string  `json:"label"`
	Username     string  `json:"username"`
	Participants int     `json:"participants"`
	PageRank     float64 `json:"pagerank"`
	Community    int     `json:"community"`
	X            float64 `json:"x"`
	Y            float64 `json:"y"`
	Seed         bool    `json:"seed"`
}

type Edge struct {
	Src    int64  `json:"src,string"`
	Dst    int64  `json:"dst,string"`
	Kind   string `json:"kind"`
	Weight int    `json:"weight"`
}

func (s *server) graph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.db.Query(ctx, `
		select c.id, coalesce(c.title, c.username, c.id::text), coalesce(c.username, ''),
		       coalesce(c.participants, 0), coalesce(m.pagerank, 0), coalesce(m.community, -1),
		       coalesce(m.x, 0), coalesce(m.y, 0), coalesce(c.depth, 1) = 0
		from channels c left join metrics m on m.channel_id = c.id
		where c.crawled_at is not null`)
	if err != nil {
		fail(w, err)
		return
	}
	nodes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Node, error) {
		var n Node
		err := row.Scan(&n.ID, &n.Label, &n.Username, &n.Participants, &n.PageRank, &n.Community, &n.X, &n.Y, &n.Seed)
		return n, err
	})
	if err != nil {
		fail(w, err)
		return
	}

	rows, err = s.db.Query(ctx, `
		select e.src, e.dst, e.kind, e.weight
		from edges e
		join channels s on s.id = e.src and s.crawled_at is not null
		join channels d on d.id = e.dst and d.crawled_at is not null`)
	if err != nil {
		fail(w, err)
		return
	}
	edges, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Edge, error) {
		var e Edge
		err := row.Scan(&e.Src, &e.Dst, &e.Kind, &e.Weight)
		return e, err
	})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, map[string]any{"nodes": nodes, "edges": edges})
}

// --- /api/channels/{id} ---

type ChannelInfo struct {
	ID               int64    `json:"id,string"`
	Title            string   `json:"title"`
	Username         string   `json:"username"`
	About            string   `json:"about"`
	Participants     int      `json:"participants"`
	Seed             bool     `json:"seed"`
	PageRank         *float64 `json:"pagerank"`
	Community        *int     `json:"community"`
	Posts            int      `json:"posts"`
	Forwards         int      `json:"forwards"`
	Copied           int      `json:"copied"`            // его посты — копии чужих
	CopiedUncredited int      `json:"copied_uncredited"` // ... без указания источника
	CopiedFrom       int      `json:"copied_from"`       // сколько раз копировали его
	Sources          []Neighbor `json:"sources"`   // у кого он берёт
	Consumers        []Neighbor `json:"consumers"` // кто берёт у него
}

type Neighbor struct {
	ID       int64  `json:"id,string"`
	Title    string `json:"title"`
	Username string `json:"username"`
	Crawled  bool   `json:"crawled"`
	Forward  int    `json:"forward"`
	Mention  int    `json:"mention"`
	Link     int    `json:"link"`
	Copy     int    `json:"copy"`
	Total    int    `json:"total"`
}

func (s *server) channel(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	var c ChannelInfo
	err = s.db.QueryRow(ctx, `
		select c.id, coalesce(c.title, ''), coalesce(c.username, ''), coalesce(c.about, ''),
		       coalesce(c.participants, 0), coalesce(c.depth, 1) = 0, m.pagerank, m.community,
		       (select count(*) from posts where channel_id = c.id),
		       (select count(*) from posts where channel_id = c.id and fwd_channel_id is not null),
		       (select count(*) from copies where dst_channel_id = c.id),
		       (select count(*) from copies where dst_channel_id = c.id and not credited),
		       (select count(*) from copies where src_channel_id = c.id)
		from channels c left join metrics m on m.channel_id = c.id
		where c.id = $1`, id).
		Scan(&c.ID, &c.Title, &c.Username, &c.About, &c.Participants, &c.Seed, &c.PageRank, &c.Community,
			&c.Posts, &c.Forwards, &c.Copied, &c.CopiedUncredited, &c.CopiedFrom)
	if err != nil {
		fail(w, err)
		return
	}
	if c.Sources, err = s.neighbors(r, id, true); err != nil {
		fail(w, err)
		return
	}
	if c.Consumers, err = s.neighbors(r, id, false); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, c)
}

// neighbors: sources=true — у кого канал берёт (рёбра в него), иначе — кто берёт у него.
func (s *server) neighbors(r *http.Request, id int64, sources bool) ([]Neighbor, error) {
	self, other := "dst", "src"
	if !sources {
		self, other = "src", "dst"
	}
	// self/other — константы выше, не пользовательский ввод.
	rows, err := s.db.Query(r.Context(), `
		select e.`+other+`, coalesce(c.title, c.username, e.`+other+`::text), coalesce(c.username, ''),
		       coalesce(c.crawled_at is not null, false),
		       coalesce(sum(weight) filter (where kind = 'forward'), 0)::int,
		       coalesce(sum(weight) filter (where kind = 'mention'), 0)::int,
		       coalesce(sum(weight) filter (where kind = 'link'), 0)::int,
		       coalesce(sum(weight) filter (where kind = 'copy'), 0)::int,
		       sum(weight)::int
		from edges e left join channels c on c.id = e.`+other+`
		where e.`+self+` = $1
		group by 1, 2, 3, 4
		order by sum(weight) desc
		limit 15`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Neighbor, error) {
		var n Neighbor
		err := row.Scan(&n.ID, &n.Title, &n.Username, &n.Crawled, &n.Forward, &n.Mention, &n.Link, &n.Copy, &n.Total)
		return n, err
	})
}

// --- /api/channels/{id}/copies?dir=in|out ---

type CopyPost struct {
	ChannelID int64     `json:"channel_id,string"`
	Title     string    `json:"title"`
	Username  string    `json:"username"`
	PostID    int       `json:"post_id"`
	Date      time.Time `json:"date"`
	Text      string    `json:"text"`
}

type CopyPair struct {
	Src        CopyPost `json:"src"`
	Dst        CopyPost `json:"dst"`
	Similarity float64  `json:"similarity"`
	LagSeconds int      `json:"lag_seconds"`
	Credited   bool     `json:"credited"`
}

func (s *server) copies(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	col := "c.dst_channel_id" // in: что этот канал скопировал
	if r.URL.Query().Get("dir") == "out" {
		col = "c.src_channel_id" // out: что скопировали у него
	}
	rows, err := s.db.Query(r.Context(), `
		select c.src_channel_id, coalesce(sc.title, ''), coalesce(sc.username, ''), c.src_post_id, ps.date, ps.text,
		       c.dst_channel_id, coalesce(dc.title, ''), coalesce(dc.username, ''), c.dst_post_id, pd.date, pd.text,
		       c.similarity, c.lag_seconds, c.credited
		from copies c
		join posts ps on ps.channel_id = c.src_channel_id and ps.id = c.src_post_id
		join posts pd on pd.channel_id = c.dst_channel_id and pd.id = c.dst_post_id
		left join channels sc on sc.id = c.src_channel_id
		left join channels dc on dc.id = c.dst_channel_id
		where `+col+` = $1
		order by pd.date desc
		limit 50`, id)
	if err != nil {
		fail(w, err)
		return
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CopyPair, error) {
		var p CopyPair
		var sim float32
		err := row.Scan(&p.Src.ChannelID, &p.Src.Title, &p.Src.Username, &p.Src.PostID, &p.Src.Date, &p.Src.Text,
			&p.Dst.ChannelID, &p.Dst.Title, &p.Dst.Username, &p.Dst.PostID, &p.Dst.Date, &p.Dst.Text,
			&sim, &p.LagSeconds, &p.Credited)
		p.Similarity = float64(sim)
		return p, err
	})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, pairs)
}
