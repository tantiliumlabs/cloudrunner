package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"

	_ "github.com/lib/pq"
	"github.com/pressly/goose/v3"
)

func main() {
	var (
		dir     = flag.String("dir", "migrations", "migrations directory")
		command = flag.String("command", "up", "goose command: up|down|status|redo|reset|version")
	)
	flag.Parse()

	host := mustEnv("DB_HOST")
	port := envOr("DB_PORT", "5432")
	user := mustEnv("DB_USER")
	password := os.Getenv("DB_PASSWORD")
	dbname := envOr("DB_NAME", "kubeopera")
	sslmode := envOr("DB_SSLMODE", "disable")
	searchPath := envOr("DB_SEARCH_PATH", "kubeopera_api,public")

	// lib/pq's key=value DSN has no native search_path param -- libpq's
	// mechanism for it is the "options" startup param, same as the main
	// service's own initPostgreSQL. Kept consistent between the two so a
	// schema-qualification bug can't diverge between "what migrated" and
	// "what the app queries".
	dsn := fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=%s options='-c search_path=%s'",
		host, port, user, password, dbname, sslmode, searchPath,
	)

	database, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer database.Close()

	if err := database.Ping(); err != nil {
		log.Fatalf("ping db: %v", err)
	}

	// schema is the first, unqualified element of DBSearchPath -- created
	// here (not assumed pre-existing) since, like billing-service's
	// "billing" schema, nothing else in the platform bootstraps
	// "kubeopera_api" as a setup step.
	schema := firstSearchPathElement(searchPath)
	if _, err := database.Exec(fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s;", schema)); err != nil {
		log.Fatalf("create schema %s: %v", schema, err)
	}

	if _, err := database.Exec("SET search_path TO " + searchPath); err != nil {
		log.Fatalf("set search_path: %v", err)
	}

	// Explicitly schema-qualified so goose's own bookkeeping table can
	// never be resolved against a same-named table sitting in a *later*
	// schema on the search path -- confirmed live as a real bug in
	// billing-service's copy of this exact code: a pre-existing, unrelated
	// public.goose_db_version was found via search_path fallthrough before
	// <schema>.goose_db_version ever got a chance to be created, silently
	// skipping every migration. Applied here from the start rather than
	// waiting to hit the same failure mode live a third time.
	goose.SetTableName(schema + ".goose_db_version")

	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("set dialect: %v", err)
	}

	if err := goose.RunContext(context.Background(), *command, database, *dir, flag.Args()...); err != nil {
		log.Fatalf("goose %s failed: %v", *command, err)
	}

	fmt.Printf("goose %s OK\n", *command)
}

// firstSearchPathElement returns "kubeopera_api" from "kubeopera_api,public".
func firstSearchPathElement(searchPath string) string {
	for i, r := range searchPath {
		if r == ',' {
			return searchPath[:i]
		}
	}
	return searchPath
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("required env var %s is not set", key)
	}
	return v
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
