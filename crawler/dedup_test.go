package main

import (
	"math"
	"testing"
	"time"
)

const original = `Центробанк сохранил ключевую ставку на уровне 16,5% годовых, сообщил регулятор по итогам заседания совета директоров. Аналитики ожидали снижения ставки на один процентный пункт.`

func TestNormalizeText(t *testing.T) {
	got := normalizeText("🔥Ёлка в Москве!! Подробнее: https://t.me/rbc_news/1 @tass_agency")
	if want := "елка в москве подробнее"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestMentionsTitle(t *testing.T) {
	cases := []struct {
		text, title string
		want        bool
	}{
		{"Минобороны России: поражены подстанции", "Минобороны России", true},
		{"Об этом сообщает ТАСС со ссылкой на источник", "ТАСС", true},
		{"Подробности у РЕН ТВ", "РЕН ТВ|Новости", true},
		{"Главное за день: новости", "РБК. Новости. Главное", false},
		{"Тассовать колоду", "ТАСС", false},
		{"что угодно", "IZ.RU", false},
	}
	for _, c := range cases {
		if got := mentionsTitle(c.text, c.title); got != c.want {
			t.Errorf("mentionsTitle(%q, %q) = %v, want %v", c.text, c.title, got, c.want)
		}
	}
}

func TestMinhashApproximatesJaccard(t *testing.T) {
	a := shingleSet(cleanTokens(original, nil))
	b := shingleSet(cleanTokens(original+" Следующее заседание пройдёт в декабре.", nil))
	exact := jaccard(a, b)
	sa, sb := minhash(a), minhash(b)
	same := 0
	for i := range sa {
		if sa[i] == sb[i] {
			same++
		}
	}
	est := float64(same) / numHashes
	if math.Abs(est-exact) > 0.15 {
		t.Fatalf("minhash estimate %.2f too far from jaccard %.2f", est, exact)
	}
}

func TestFindCopies(t *testing.T) {
	t0 := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	posts := []Post{
		{ChannelID: 1, ID: 10, Date: t0, Text: original + "\nПодписаться на РБК"},
		// почти дословная копия через 5 минут с другой подписью
		{ChannelID: 2, ID: 20, Date: t0.Add(5 * time.Minute), Text: "⚡️" + original + "\nНаш канал: @mash"},
		// ещё одна копия позже — источником должен быть самый ранний пост
		{ChannelID: 3, ID: 30, Date: t0.Add(time.Hour), Text: original},
		// та же тема, но своими словами — не копия
		{ChannelID: 4, ID: 40, Date: t0.Add(10 * time.Minute), Text: "Банк России оставил ставку без изменений вопреки прогнозам экспертов, которые рассчитывали на смягчение денежно-кредитной политики уже в этом месяце."},
		// копия того же канала — не считается
		{ChannelID: 1, ID: 11, Date: t0.Add(2 * time.Minute), Text: original},
	}
	copies := findCopies(buildDocs(posts, 15), DedupOptions{Threshold: 0.5, Window: 48 * time.Hour})

	got := map[int64]Copy{}
	for _, c := range copies {
		got[c.DstChannelID] = c
	}
	if len(got) != 2 {
		t.Fatalf("want copies in channels 2 and 3, got %+v", copies)
	}
	for _, ch := range []int64{2, 3} {
		c, ok := got[ch]
		if !ok || c.SrcChannelID != 1 || c.SrcPostID != 10 {
			t.Fatalf("channel %d: want source 1/10, got %+v", ch, c)
		}
	}
	if got[2].LagSeconds != 300 {
		t.Fatalf("lag: %d", got[2].LagSeconds)
	}
}
