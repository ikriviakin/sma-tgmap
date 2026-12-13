package main

import (
	"errors"
	"os"
	"strconv"
)

type Config struct {
	AppID       int
	AppHash     string
	Phone       string
	SessionPath string
	DatabaseURL string
	Proxy       string // socks5://host:port, если Telegram напрямую недоступен
}

func loadConfig() Config {
	appID, _ := strconv.Atoi(os.Getenv("TG_APP_ID"))
	cfg := Config{
		AppID:       appID,
		AppHash:     os.Getenv("TG_APP_HASH"),
		Phone:       os.Getenv("TG_PHONE"),
		SessionPath: os.Getenv("TG_SESSION"),
		DatabaseURL: os.Getenv("DATABASE_URL"),
		Proxy:       os.Getenv("TG_PROXY"),
	}
	if cfg.SessionPath == "" {
		cfg.SessionPath = ".session/session.json"
	}
	return cfg
}

func (c Config) checkTelegram() error {
	if c.AppID == 0 || c.AppHash == "" {
		return errors.New("не заданы TG_APP_ID / TG_APP_HASH (см. .env.example)")
	}
	return nil
}

func (c Config) checkDB() error {
	if c.DatabaseURL == "" {
		return errors.New("не задан DATABASE_URL (см. .env.example)")
	}
	return nil
}
