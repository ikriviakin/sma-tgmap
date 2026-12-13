package main

import (
	"reflect"
	"testing"

	"github.com/gotd/td/tg"
)

func TestExtractRefs(t *testing.T) {
	text := "Пишет @Rian_ru, подробнее t.me/tass_agency/12345 и https://t.me/s/meduzalive.\n" +
		"Почта news@mail.ru, бот @SomeNewsBot, инвайт t.me/joinchat/AAAA, сам себе @mychan"
	got := extractRefs(text, []string{"https://t.me/rbc_news/1"}, map[string]bool{"mychan": true})
	want := []Ref{
		{"rian_ru", "mention"},
		{"tass_agency", "link"},
		{"meduzalive", "link"},
		{"rbc_news", "link"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestChannelUsernames(t *testing.T) {
	ch := &tg.Channel{Usernames: []tg.Username{
		{Username: "Mash", Active: true},
		{Username: "breakingmash", Active: true},
		{Username: "oldname", Active: false},
	}}
	if got, want := channelUsernames(ch), []string{"mash", "breakingmash"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if got := primaryUsername(&tg.Channel{Username: "TASS_agency"}); got != "tass_agency" {
		t.Fatalf("got %q", got)
	}
}
