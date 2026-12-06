package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"regexp"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

const dbSchema = "security"

func main() {
	var (
		dir     = flag.String("dir", "migrations", "migrations directory")
		command = flag.String("command", "up", "goose command: up|down|status|redo|reset|version")
	)
	flag.Parse()

	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}
	dsn = ensureSearchPath(dsn, dbSchema)

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		log.Fatalf("ping db: %v", err)
	}

	if err := ensureSchema(context.Background(), db, dbSchema); err != nil {
		log.Fatalf("ensure schema %q failed: %v", dbSchema, err)
	}

	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("set dialect: %v", err)
	}

	if err := goose.RunContext(context.Background(), *command, db, *dir, flag.Args()...); err != nil {
		log.Fatalf("goose %s failed: %v", *command, err)
	}

	fmt.Printf("goose %s OK\n", *command)
}

func ensureSearchPath(dsn, schema string) string {
	parsed, err := url.Parse(dsn)
	if err != nil {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		return dsn + sep + "search_path=" + url.QueryEscape(schema)
	}

	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func ensureSchema(ctx context.Context, db *sql.DB, schema string) error {
	if !regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`).MatchString(schema) {
		return fmt.Errorf("invalid schema name %q", schema)
	}
	_, err := db.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", schema))
	return err
}
