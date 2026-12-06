package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	httphandler "github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/http/handler"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/http/middleware"
	pgrepo "github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/adapters/upstream"
	"github.com/tantiliumlabs/cloudrunner/services/rca-engine/internal/core/services"
)

func main() {
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	port := os.Getenv("PORT")
	if port == "" {
		port = "8103"
	}

	urls := upstream.NewServiceURLs()

	var repo *pgrepo.Repository
	if dbURL != "" {
		sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dbURL)))
		if err := sqlDB.Ping(); err != nil {
			log.Printf("WARNING: database ping failed, RCA storage will be unavailable: %v", err)
		}
		if err := goose.SetDialect("postgres"); err != nil {
			log.Printf("WARNING: goose.SetDialect failed: %v", err)
		}
		// goose's own version table is unqualified (no schema prefix), so
		// every service sharing this database's default search_path would
		// otherwise track migrations in the exact same table -- whichever
		// service's migrations ran first sets a "current version" that has
		// nothing to do with this service's own migration file, and its
		// real migration gets silently skipped as "already applied".
		goose.SetTableName("goose_db_version_rca_engine")
		if err := goose.Up(sqlDB, "migrations"); err != nil {
			log.Printf("WARNING: database migration failed, RCA storage will be unavailable: %v", err)
		}
		db := bun.NewDB(sqlDB, pgdialect.New())
		repo = pgrepo.New(db)
	}

	jwtSecret := strings.TrimSpace(os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if jwtSecret == "" {
		log.Fatal("AUTH_JWT_ACCESS_SECRET is required")
	}
	jwtAuth := authMiddleware.NewJWTAuth(jwtSecret)

	// RCA_INCIDENT_SCOPE=on: analyse an incident from its own app, events
	// and logs, with structured evidence, and keep tenants to their own.
	svc := services.NewRCAService(repo, urls).WithIncidentScope(os.Getenv("RCA_INCIDENT_SCOPE") == "on")
	router := httphandler.NewRouter(svc, jwtAuth)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}
