// Command crawler собирает граф Telegram-каналов: посты, репосты и упоминания.
//
//	crawler login                 — авторизоваться и сохранить сессию
//	crawler seed seeds.txt        — положить стартовые каналы в очередь
//	crawler crawl [flags]         — обходить очередь (можно прерывать Ctrl+C и продолжать)
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"

	"github.com/joho/godotenv"
)

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  crawler login [-code]          (по умолчанию — вход по QR-коду)
  crawler seed <file>
  crawler crawl [-depth 1] [-days 30] [-max-channels 200] [-max-posts 1000] [-pause 3s]
  crawler dedup [-threshold 0.5] [-window 48h] [-min-words 15]
`)
}

func main() {
	log.SetFlags(log.Ltime)
	// .env ищем в текущей папке и в корне проекта.
	_ = godotenv.Load(".env")
	_ = godotenv.Load("../.env")

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	cfg := loadConfig()
	var err error
	switch os.Args[1] {
	case "login":
		err = runLogin(ctx, cfg, os.Args[2:])
	case "seed":
		err = runSeed(ctx, cfg, os.Args[2:])
	case "crawl":
		err = runCrawl(ctx, cfg, os.Args[2:])
	case "dedup":
		err = runDedup(ctx, cfg, os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		log.Fatalf("ошибка: %v", err)
	}
}
