// Command api — веб-интерфейс карты каналов: JSON API + статика.
//
//	go run .            # http://localhost:8787
//	go run . -addr :9000
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
)

//go:embed static
var staticFiles embed.FS

func main() {
	// .env ищем рядом с текущей папкой и рядом с exe (корень проекта — на уровень выше api/).
	_ = godotenv.Load(".env")
	_ = godotenv.Load("../.env")
	if exe, err := os.Executable(); err == nil {
		_ = godotenv.Load(filepath.Join(filepath.Dir(exe), "..", ".env"))
	}
	addr := flag.String("addr", ":8787", "адрес сервера")
	flag.Parse()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("не задан DATABASE_URL (см. .env.example)")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	s := &server{db: pool}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stats", s.stats)
	mux.HandleFunc("GET /api/graph", s.graph)
	mux.HandleFunc("GET /api/channels/{id}", s.channel)
	mux.HandleFunc("GET /api/channels/{id}/copies", s.copies)
	static, _ := fs.Sub(staticFiles, "static")
	mux.Handle("GET /", http.FileServerFS(static))

	log.Printf("Карта каналов: http://localhost%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, logRequests(mux)))
}

type server struct{ db *pgxpool.Pool }

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	log.Printf("ошибка: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func pathID(r *http.Request) (int64, error) {
	return strconv.ParseInt(r.PathValue("id"), 10, 64)
}
