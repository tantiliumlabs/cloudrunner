package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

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

	desiredSearchPath := strings.TrimSpace(os.Getenv("DB_SEARCH_PATH"))
	if desiredSearchPath == "" {
		desiredSearchPath = "auth,public"
	}

	if strings.ContainsAny(desiredSearchPath, ";\n\r") || strings.Contains(desiredSearchPath, "--") {
		log.Fatal("invalid DB_SEARCH_PATH value")
	}

	if !strings.Contains(dsn, "search_path=") {
		separator := "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
		dsn = dsn + separator + "search_path=" + desiredSearchPath
	}

	database, err := sql.Open("pgx", dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer database.Close()

	if err := database.Ping(); err != nil {
		log.Fatalf("ping db: %v", err)
	}

	if _, err := database.Exec("CREATE SCHEMA IF NOT EXISTS auth;"); err != nil {
		log.Fatalf("create schema: %v", err)
	}

	if _, err := database.Exec("SET search_path TO " + desiredSearchPath); err != nil {
		log.Fatalf("set search_path: %v", err)
	}

	// Explicitly schema-qualified so goose's own bookkeeping table can
	// never be resolved against a same-named table sitting in a *later*
	// schema on the search path -- confirmed live as a real bug in
	// billing-service's copy of this exact code: a pre-existing, unrelated
	// public.goose_db_version (stray leftover from another process) was
	// found via search_path fallthrough before <schema>.goose_db_version
	// ever got a chance to be created, silently skipping every migration.
	// Harmless no-op here today (auth.goose_db_version already exists and
	// is found first), but defends against the same failure on any future
	// fresh database.
	goose.SetTableName("auth.goose_db_version")

	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("set dialect: %v", err)
	}

	if err := goose.RunContext(context.Background(), *command, database, *dir, flag.Args()...); err != nil {
		log.Fatalf("goose %s failed: %v", *command, err)
	}

	// Site-specific seeds, if a distribution ships any, live in
	// <dir>/private and are versioned in their own table, so they never
	// collide with the numbering of the main migrations. "up" applies them
	// after the main migrations; other commands leave them alone.
	if *command == "up" {
		private := filepath.Join(*dir, "private")
		if info, err := os.Stat(private); err == nil && info.IsDir() {
			goose.SetTableName("auth.goose_private_version")
			if err := goose.RunContext(context.Background(), "up", database, private); err != nil {
				log.Fatalf("goose up (%s) failed: %v", private, err)
			}
		}
	}

	fmt.Printf("goose %s OK\n", *command)
}
