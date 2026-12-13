package main

import (
	"errors"
	"regexp"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// @username, но не часть e-mail (перед @ не буква/цифра).
	mentionRe = regexp.MustCompile(`(?:^|[^\w@])@([A-Za-z][A-Za-z0-9_]{3,31})`)
	// t.me/username, telegram.me/username, t.me/s/username
	linkRe = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.)?(?:t|telegram)\.me/(?:s/)?([A-Za-z][A-Za-z0-9_]{3,31})`)

	// Служебные пути t.me, которые не являются каналами.
	reservedPaths = map[string]bool{
		"joinchat": true, "addstickers": true, "addemoji": true, "addlist": true, "addtheme": true,
		"share": true, "proxy": true, "socks": true, "iv": true, "boost": true, "contact": true,
		"login": true, "setlanguage": true, "invoice": true, "confirmphone": true, "giftcode": true,
		"bg": true, "m": true, "c": true, "s": true,
	}
)

// channelUsernames — все активные username канала в нижнем регистре; первый — основной.
// У каналов с несколькими username (например, mash / breakingmash) поле Username пустое.
func channelUsernames(ch *tg.Channel) []string {
	var out []string
	if ch.Username != "" {
		out = append(out, strings.ToLower(ch.Username))
	}
	for _, u := range ch.Usernames {
		name := strings.ToLower(u.Username)
		if u.Active && (len(out) == 0 || out[0] != name) {
			out = append(out, name)
		}
	}
	return out
}

func primaryUsername(ch *tg.Channel) string {
	if names := channelUsernames(ch); len(names) > 0 {
		return names[0]
	}
	return ""
}

// extractRefs находит упоминания других каналов в тексте и в скрытых ссылках.
// self — username текущего канала, ссылки на себя пропускаем.
func extractRefs(text string, urls []string, self map[string]bool) []Ref {
	seen := map[Ref]bool{}
	var out []Ref
	add := func(name, kind string) {
		name = strings.ToLower(name)
		if self[name] || reservedPaths[name] || strings.HasSuffix(name, "bot") {
			return // боты — это пользователи, не каналы; не тратим на них resolve
		}
		r := Ref{Username: name, Kind: kind}
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for _, m := range mentionRe.FindAllStringSubmatch(text, -1) {
		add(m[1], "mention")
	}
	for _, src := range append([]string{text}, urls...) {
		for _, m := range linkRe.FindAllStringSubmatch(src, -1) {
			add(m[1], "link")
		}
	}
	return out
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
