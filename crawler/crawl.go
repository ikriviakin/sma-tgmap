package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type CrawlOptions struct {
	MaxDepth    int
	Days        int
	MaxChannels int
	MaxPosts    int
	Pause       time.Duration
}

var errSkip = errors.New("не публичный канал")

func runSeed(ctx context.Context, cfg Config, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: crawler seed <file>")
	}
	f, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer f.Close()

	var names []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.Index(line, "#"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		// Принимаем @name, name и https://t.me/name.
		if m := linkRe.FindStringSubmatch(line); m != nil {
			line = m[1]
		}
		names = append(names, strings.ToLower(strings.TrimPrefix(line, "@")))
	}
	if err := sc.Err(); err != nil {
		return err
	}

	db, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	n, err := db.EnqueueSeeds(ctx, names)
	if err != nil {
		return err
	}
	log.Printf("В очереди %d стартовых каналов (из %d в файле)", n, len(names))
	return nil
}

func runCrawl(ctx context.Context, cfg Config, args []string) error {
	fs := flag.NewFlagSet("crawl", flag.ExitOnError)
	var o CrawlOptions
	fs.IntVar(&o.MaxDepth, "depth", 1, "глубина обхода от стартовых каналов")
	fs.IntVar(&o.Days, "days", 30, "за сколько последних дней брать посты")
	fs.IntVar(&o.MaxChannels, "max-channels", 200, "остановиться после N обойдённых каналов")
	fs.IntVar(&o.MaxPosts, "max-posts", 1000, "максимум постов с одного канала")
	fs.DurationVar(&o.Pause, "pause", 3*time.Second, "пауза между каналами")
	_ = fs.Parse(args)

	db, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()

	return withTelegram(ctx, cfg, requireSession, func(ctx context.Context, api *tg.Client) error {
		c := &Crawler{api: api, db: db, opts: o}
		return c.Run(ctx)
	})
}

type Crawler struct {
	api  *tg.Client
	db   *Store
	opts CrawlOptions
}

func (c *Crawler) Run(ctx context.Context) error {
	for {
		done, err := c.db.CountDone(ctx)
		if err != nil {
			return err
		}
		if done >= c.opts.MaxChannels {
			log.Printf("Достигнут лимит: %d каналов обойдено", done)
			return nil
		}
		item, ok, err := c.db.NextPending(ctx, c.opts.MaxDepth)
		if err != nil {
			return err
		}
		if !ok {
			log.Printf("Очередь пуста, обойдено %d каналов", done)
			return nil
		}

		log.Printf("[%d/%d] @%s (глубина %d)", done+1, c.opts.MaxChannels, item.Username, item.Depth)
		id, nPosts, err := c.crawlOne(ctx, item)
		switch {
		case ctx.Err() != nil:
			return nil // Ctrl+C: элемент остался pending, продолжим в следующий раз
		case errors.Is(err, errSkip):
			log.Printf("  пропуск: %v", err)
			err = c.db.MarkQueue(ctx, item.Username, "skipped", id, err.Error())
		case err != nil:
			log.Printf("  ошибка: %v", err)
			err = c.db.MarkQueue(ctx, item.Username, "error", id, err.Error())
		default:
			log.Printf("  ок: %d постов", nPosts)
			err = c.db.MarkQueue(ctx, item.Username, "done", id, "")
		}
		if err != nil {
			return err
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(c.opts.Pause):
		}
	}
}

func (c *Crawler) crawlOne(ctx context.Context, item QueueItem) (int64, int, error) {
	// Канал уже обойдён под этим username (например, повтор после ошибки) — не тратим resolve.
	if id, ok, err := c.db.CrawledChannelID(ctx, item.Username); err != nil {
		return 0, 0, err
	} else if ok {
		return id, 0, nil
	}

	ch, err := c.resolve(ctx, item.Username)
	if err != nil {
		return 0, 0, err
	}
	input := &tg.InputChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}

	info := Channel{
		ID:         ch.ID,
		Username:   primaryUsername(ch),
		Title:      ch.Title,
		AccessHash: &ch.AccessHash,
		Depth:      &item.Depth,
	}

	// Тот же канал под другим username (mash / breakingmash) — уже обойдён, только обновляем данные.
	if crawled, err := c.db.IsCrawled(ctx, ch.ID); err != nil {
		return ch.ID, 0, err
	} else if crawled {
		log.Printf("  уже обойдён под другим username (@%s)", info.Username)
		return ch.ID, 0, c.db.UpsertChannel(ctx, info)
	}
	if ch.ParticipantsCount > 0 {
		info.Participants = &ch.ParticipantsCount
	}
	full, err := c.api.ChannelsGetFullChannel(ctx, input)
	if err != nil {
		return ch.ID, 0, fmt.Errorf("getFullChannel: %w", err)
	}
	if cf, ok := full.FullChat.(*tg.ChannelFull); ok {
		info.About = &cf.About
		info.Participants = &cf.ParticipantsCount
	}
	if err := c.db.UpsertChannel(ctx, info); err != nil {
		return ch.ID, 0, err
	}

	posts, sources, err := c.fetchHistory(ctx, ch)
	if err != nil {
		return ch.ID, 0, err
	}

	// Источники репостов известны сразу (Telegram отдаёт их вместе с сообщениями).
	for _, src := range sources {
		if err := c.db.UpsertChannel(ctx, src); err != nil {
			return ch.ID, 0, err
		}
	}
	if err := c.db.SavePosts(ctx, posts); err != nil {
		return ch.ID, 0, err
	}

	// Помечаем как обойдённый только после сохранения постов.
	info.Crawled = true
	if err := c.db.UpsertChannel(ctx, info); err != nil {
		return ch.ID, 0, err
	}

	if item.Depth < c.opts.MaxDepth {
		next := map[string]int{}
		for _, src := range sources {
			if src.Username != "" {
				next[src.Username]++
			}
		}
		for _, p := range posts {
			for _, r := range p.Refs {
				next[r.Username]++
			}
		}
		if err := c.db.Enqueue(ctx, next, item.Depth+1); err != nil {
			return ch.ID, len(posts), err
		}
	}
	return ch.ID, len(posts), nil
}

func (c *Crawler) resolve(ctx context.Context, username string) (*tg.Channel, error) {
	res, err := c.api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	if err != nil {
		if tgerr.Is(err, "USERNAME_NOT_OCCUPIED", "USERNAME_INVALID") {
			return nil, fmt.Errorf("%w: username не существует", errSkip)
		}
		return nil, fmt.Errorf("resolveUsername: %w", err)
	}
	peer, ok := res.Peer.(*tg.PeerChannel)
	if !ok {
		return nil, fmt.Errorf("%w: это пользователь или бот", errSkip)
	}
	for _, chat := range res.Chats {
		ch, ok := chat.(*tg.Channel)
		if !ok || ch.ID != peer.ChannelID {
			continue
		}
		if ch.Megagroup {
			return nil, fmt.Errorf("%w: это групповой чат", errSkip)
		}
		return ch, nil
	}
	return nil, fmt.Errorf("%w: канал не вернулся в ответе", errSkip)
}

// fetchHistory листает историю канала от новых к старым, пока не выйдет за окно в Days дней.
func (c *Crawler) fetchHistory(ctx context.Context, ch *tg.Channel) ([]Post, map[int64]Channel, error) {
	since := time.Now().AddDate(0, 0, -c.opts.Days)
	self := map[string]bool{}
	for _, u := range channelUsernames(ch) {
		self[u] = true
	}
	peer := &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}

	var posts []Post
	sources := map[int64]Channel{}
	offsetID := 0

	for len(posts) < c.opts.MaxPosts {
		res, err := c.api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:     peer,
			OffsetID: offsetID,
			Limit:    100,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("getHistory: %w", err)
		}
		page, ok := res.AsModified()
		if !ok || len(page.GetMessages()) == 0 {
			break
		}

		chats := map[int64]*tg.Channel{}
		for _, chat := range page.GetChats() {
			if cc, ok := chat.(*tg.Channel); ok {
				chats[cc.ID] = cc
			}
		}

		reachedEnd := false
		for _, m := range page.GetMessages() {
			msg, ok := m.(*tg.Message)
			if !ok {
				continue // служебные сообщения
			}
			offsetID = msg.ID
			date := time.Unix(int64(msg.Date), 0)
			if date.Before(since) {
				reachedEnd = true
				break
			}

			p := Post{ChannelID: ch.ID, ID: msg.ID, Date: date, Text: msg.Message}
			if v, ok := msg.GetViews(); ok {
				p.Views = &v
			}
			if f, ok := msg.GetForwards(); ok {
				p.Forwards = &f
			}
			if fwd, ok := msg.GetFwdFrom(); ok {
				if pc, ok := fwd.FromID.(*tg.PeerChannel); ok && pc.ChannelID != ch.ID {
					srcID := pc.ChannelID
					p.FwdChannelID = &srcID
					if fwd.ChannelPost != 0 {
						postID := fwd.ChannelPost
						p.FwdPostID = &postID
					}
					fd := time.Unix(int64(fwd.Date), 0)
					p.FwdDate = &fd
					if src, ok := chats[srcID]; ok && !src.Megagroup {
						sources[srcID] = Channel{ID: srcID, Username: primaryUsername(src), Title: src.Title}
					} else if _, known := sources[srcID]; !known {
						sources[srcID] = Channel{ID: srcID} // хотя бы id, чтобы не сломать связь
					}
				}
			}

			var urls []string
			for _, e := range msg.Entities {
				if tu, ok := e.(*tg.MessageEntityTextURL); ok {
					urls = append(urls, tu.URL)
				}
			}
			p.Refs = extractRefs(msg.Message, urls, self)
			posts = append(posts, p)
			if len(posts) >= c.opts.MaxPosts {
				break
			}
		}
		if reachedEnd || len(page.GetMessages()) < 100 {
			break
		}
	}
	return posts, sources, nil
}
