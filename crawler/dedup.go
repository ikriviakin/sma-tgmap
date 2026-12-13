package main

// Поиск копипасты между каналами: MinHash + LSH по шинглам из слов.
//
//  1. Текст поста нормализуется (без ссылок, @упоминаний, эмодзи, пунктуации),
//     из него выкидываются строки-подписи канала («Подписаться на ...»).
//  2. Пост превращается во множество шинглов — тройки подряд идущих слов.
//  3. Для каждого поста считается MinHash-сигнатура; LSH раскладывает сигнатуры
//     по корзинам так, что похожие посты почти наверняка встречаются в одной.
//  4. Кандидаты из одной корзины проверяются точным коэффициентом Жаккара.
//  5. Для каждой копии источником считается самый ранний похожий пост из другого канала.

import (
	"context"
	"flag"
	"hash/fnv"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	numHashes = 128
	lshBands  = 32
	lshRows   = numHashes / lshBands // 4 строки в полосе -> порог срабатывания LSH ~0.42
	shingleK  = 3
	maxBucket = 300 // корзины больше — шаблонный мусор, пропускаем
)

type DedupOptions struct {
	Threshold float64
	Window    time.Duration
	MinTokens int
}

type dedupDoc struct {
	ChannelID int64
	PostID    int
	Date      time.Time
	Shingles  []uint64 // отсортированы, без повторов
	Sig       [numHashes]uint64
}

type Copy struct {
	DstChannelID int64
	DstPostID    int
	SrcChannelID int64
	SrcPostID    int
	Similarity   float64
	LagSeconds   int
	Credited     bool
}

func runDedup(ctx context.Context, cfg Config, args []string) error {
	fs := flag.NewFlagSet("dedup", flag.ExitOnError)
	var o DedupOptions
	fs.Float64Var(&o.Threshold, "threshold", 0.5, "минимальное сходство (Жаккар) для копии")
	fs.DurationVar(&o.Window, "window", 48*time.Hour, "максимальная задержка копии относительно оригинала")
	fs.IntVar(&o.MinTokens, "min-words", 15, "посты короче (в словах) не сравниваем")
	_ = fs.Parse(args)

	db, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()

	posts, err := db.LoadPostsForDedup(ctx)
	if err != nil {
		return err
	}
	docs := buildDocs(posts, o.MinTokens)
	log.Printf("Постов: %d, достаточно длинных для сравнения: %d", len(posts), len(docs))

	copies := findCopies(docs, o)

	aliases, err := db.LoadUsernameMap(ctx)
	if err != nil {
		return err
	}
	mentions, err := db.LoadMentions(ctx)
	if err != nil {
		return err
	}
	titles, err := db.LoadTitles(ctx)
	if err != nil {
		return err
	}
	texts := make(map[postKey]string, len(posts))
	for _, p := range posts {
		texts[postKey{p.ChannelID, p.ID}] = p.Text
	}

	credited := 0
	for i := range copies {
		c := &copies[i]
		key := postKey{c.DstChannelID, c.DstPostID}
		for _, u := range mentions[key] {
			if aliases[u] == c.SrcChannelID {
				c.Credited = true
				break
			}
		}
		// «сообщает ТАСС», «Минобороны России: ...» — источник назван словами.
		if !c.Credited && mentionsTitle(texts[key], titles[c.SrcChannelID]) {
			c.Credited = true
		}
		if c.Credited {
			credited++
		}
	}

	if err := db.ReplaceCopies(ctx, copies); err != nil {
		return err
	}
	log.Printf("Найдено копий: %d, из них с указанием источника: %d, без: %d",
		len(copies), credited, len(copies)-credited)
	return nil
}

var (
	titleSplitRe = regexp.MustCompile(`[.|•—–\-:«»"()]+`)
	// Части названий, которые ничего не говорят об источнике.
	genericTitleParts = map[string]bool{
		"новости": true, "главное": true, "важное": true, "live": true, "news": true,
		"все новости": true, "срочно": true, "эксклюзив": true, "канал": true, "online": true,
	}
)

// mentionsTitle — назван ли канал в тексте по имени (части названия от 3 символов).
func mentionsTitle(text, title string) bool {
	if title == "" {
		return false
	}
	norm := " " + normalizeText(text) + " "
	for _, part := range titleSplitRe.Split(title, -1) {
		p := normalizeText(part)
		if len([]rune(p)) < 3 || genericTitleParts[p] {
			continue
		}
		if strings.Contains(norm, " "+p+" ") {
			return true
		}
	}
	return false
}

// --- подготовка текста ---

var noiseRe = regexp.MustCompile(`(?i)https?://\S+|(?:www\.)?(?:t|telegram)\.me/\S+|@\w+`)

func normalizeText(s string) string {
	s = noiseRe.ReplaceAllString(s, " ")
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r == 'ё':
			b.WriteRune('е')
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// boilerplateLines — строки, которые канал повторяет во многих постах (подписи, призывы подписаться).
func boilerplateLines(texts []string) map[string]bool {
	counts := map[string]int{}
	for _, t := range texts {
		seen := map[string]bool{}
		for _, line := range strings.Split(t, "\n") {
			n := normalizeText(line)
			if n != "" && !seen[n] {
				seen[n] = true
				counts[n]++
			}
		}
	}
	minCount := max(3, len(texts)*3/100)
	out := map[string]bool{}
	for line, c := range counts {
		if c >= minCount {
			out[line] = true
		}
	}
	return out
}

func cleanTokens(text string, boiler map[string]bool) []string {
	var parts []string
	for _, line := range strings.Split(text, "\n") {
		n := normalizeText(line)
		if n != "" && !boiler[n] {
			parts = append(parts, n)
		}
	}
	return strings.Fields(strings.Join(parts, " "))
}

func shingleSet(tokens []string) []uint64 {
	set := make(map[uint64]struct{}, len(tokens))
	for i := 0; i+shingleK <= len(tokens); i++ {
		h := fnv.New64a()
		for _, t := range tokens[i : i+shingleK] {
			h.Write([]byte(t))
			h.Write([]byte{0})
		}
		set[h.Sum64()] = struct{}{}
	}
	out := make([]uint64, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// --- MinHash / LSH ---

func mix64(x uint64) uint64 { // splitmix64
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

var minhashSeeds = func() (s [numHashes]uint64) {
	for i := range s {
		s[i] = mix64(uint64(i) + 0x5eed)
	}
	return
}()

func minhash(shingles []uint64) (sig [numHashes]uint64) {
	for i := range sig {
		sig[i] = ^uint64(0)
	}
	for _, sh := range shingles {
		for i, seed := range minhashSeeds {
			if h := mix64(sh ^ seed); h < sig[i] {
				sig[i] = h
			}
		}
	}
	return
}

func jaccard(a, b []uint64) float64 {
	i, j, inter := 0, 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			inter++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func buildDocs(posts []Post, minTokens int) []dedupDoc {
	byChannel := map[int64][]string{}
	for _, p := range posts {
		byChannel[p.ChannelID] = append(byChannel[p.ChannelID], p.Text)
	}
	boiler := map[int64]map[string]bool{}
	for ch, texts := range byChannel {
		boiler[ch] = boilerplateLines(texts)
	}

	var docs []dedupDoc
	for _, p := range posts {
		tokens := cleanTokens(p.Text, boiler[p.ChannelID])
		if len(tokens) < minTokens {
			continue
		}
		sh := shingleSet(tokens)
		docs = append(docs, dedupDoc{ChannelID: p.ChannelID, PostID: p.ID, Date: p.Date, Shingles: sh, Sig: minhash(sh)})
	}
	return docs
}

func findCopies(docs []dedupDoc, o DedupOptions) []Copy {
	buckets := map[uint64][]int32{}
	for di := range docs {
		for b := 0; b < lshBands; b++ {
			h := mix64(uint64(b) + 1)
			for r := 0; r < lshRows; r++ {
				h = mix64(h ^ docs[di].Sig[b*lshRows+r])
			}
			buckets[h] = append(buckets[h], int32(di))
		}
	}

	type match struct {
		src int32
		sim float64
	}
	best := map[int32]match{} // копия -> её самый ранний источник
	checked := map[uint64]bool{}
	compared := 0

	for _, idx := range buckets {
		if len(idx) < 2 || len(idx) > maxBucket {
			continue
		}
		for x := 0; x < len(idx); x++ {
			for y := x + 1; y < len(idx); y++ {
				a, b := idx[x], idx[y]
				da, db := &docs[a], &docs[b]
				if da.ChannelID == db.ChannelID {
					continue
				}
				if a > b {
					a, b = b, a
				}
				key := uint64(a)<<32 | uint64(b)
				if checked[key] {
					continue
				}
				checked[key] = true

				early, late := a, b
				if docs[late].Date.Before(docs[early].Date) {
					early, late = late, early
				}
				lag := docs[late].Date.Sub(docs[early].Date)
				if lag <= 0 || lag > o.Window {
					continue // одновременно — непонятно, кто первый; слишком поздно — другая новость
				}
				compared++
				sim := jaccard(docs[early].Shingles, docs[late].Shingles)
				if sim < o.Threshold {
					continue
				}
				cur, ok := best[late]
				if !ok || docs[early].Date.Before(docs[cur.src].Date) ||
					(docs[early].Date.Equal(docs[cur.src].Date) && sim > cur.sim) {
					best[late] = match{src: early, sim: sim}
				}
			}
		}
	}
	log.Printf("LSH: корзин %d, точных сравнений %d", len(buckets), compared)

	out := make([]Copy, 0, len(best))
	for late, m := range best {
		d, s := docs[late], docs[m.src]
		out = append(out, Copy{
			DstChannelID: d.ChannelID, DstPostID: d.PostID,
			SrcChannelID: s.ChannelID, SrcPostID: s.PostID,
			Similarity: m.sim, LagSeconds: int(d.Date.Sub(s.Date).Seconds()),
		})
	}
	return out
}
