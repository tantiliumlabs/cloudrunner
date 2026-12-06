package main

import (
	"context"
	"database/sql"
	"flag"
	"log"
	"os"
	"strings"
	"time"

	_ "github.com/lib/pq"
	"github.com/pressly/goose/v3"
)

func main() {
	var (
		dir     = flag.String("dir", "migrations", "migrations directory")
		command = flag.String("command", "up", "goose command: up|down|status|redo|reset|version|down-to")
	)
	flag.Parse()

	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		log.Fatalf("ping db: %v", err)
	}

	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("set dialect: %v", err)
	}

	// Support "down-to" as a command with an extra arg version, e.g.:
	// -command=down-to 1
	if *command == "down-to" {
		args := flag.Args()
		if len(args) != 1 {
			log.Fatal("down-to requires exactly 1 argument: the target version number")
		}
		if err := goose.DownToContext(ctx, db, *dir, mustAtoi(args[0])); err != nil {
			log.Fatalf("goose down-to failed: %v", err)
		}
		return
	}

	if err := goose.RunContext(ctx, *command, db, *dir, flag.Args()...); err != nil {
		log.Fatalf("goose %s failed: %v", *command, err)
	}
}

func mustAtoi(s string) int64 {
	var n int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			log.Fatalf("invalid int: %q", s)
		}
		n = n*10 + int64(ch-'0')
	}
	return n
}
