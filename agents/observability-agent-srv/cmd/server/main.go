package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	httpHandler "github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/messaging/rabbitmq"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/tenants"
	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/services"
)

const dbSchema = "observability"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		slog.Error("DATABASE_URL is required")
		os.Exit(1)
	}
	dbURL = ensureSearchPath(dbURL, dbSchema)

	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dbURL)))
	defer sqlDB.Close()

	if err := waitPostgres(ctx, sqlDB); err != nil {
		slog.Error("postgres not ready", "err", err)
		os.Exit(1)
	}

	db := bun.NewDB(sqlDB, pgdialect.New())

	if err := runMigrations(sqlDB, dbSchema); err != nil {
		slog.Error("migrations failed", "err", err)
		os.Exit(1)
	}

	repo := pgRepo.NewTelemetryRepository(db)

	var publisher *rabbitmq.Publisher
	if mqURL := os.Getenv("RABBITMQ_URL"); mqURL != "" {
		var err error
		publisher, err = rabbitmq.NewPublisher(mqURL)
		if err != nil {
			slog.Warn("rabbitmq unavailable, telemetry will not be published", "err", err)
		} else {
			defer publisher.Close()
		}
	}

	discovery := tenants.New(
		strings.TrimSpace(os.Getenv("AUTH_SERVICE_BASE_URL")),
		strings.TrimSpace(os.Getenv("KUBEOPERA_API_BASE_URL")),
		strings.TrimSpace(os.Getenv("AUTH_SERVICE_LOGIN")),
		strings.TrimSpace(os.Getenv("AUTH_SERVICE_PASSWORD")),
		strings.TrimSpace(os.Getenv("AUTH_APP_ID")),
	)
	if !discovery.Configured() {
		slog.Warn("tenant discovery not configured, only the host cluster will be collected")
	}

	svc := services.NewObservabilityService(repo, publisher, discovery)

	// Start collection loop
	interval := envDuration("COLLECTION_INTERVAL", 30*time.Second)
	go collectionLoop(ctx, svc, interval)

	// Refresh the tenant target list on its own, slower cadence -- CloudSpace/
	// vCluster membership changes far less often than telemetry, and each
	// refresh costs a real login + N HTTP calls to auth-service/kubeopera-api.
	targetRefreshInterval := envDuration("TARGET_REFRESH_INTERVAL", 5*time.Minute)
	go targetRefreshLoop(ctx, svc, targetRefreshInterval)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8092"
	}

	metrics := httpmetrics.New()

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", "X-API-Key"},
	}))
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	jwtSecret := strings.TrimSpace(os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if jwtSecret == "" {
		slog.Error("AUTH_JWT_ACCESS_SECRET is required")
		os.Exit(1)
	}
	jwtAuth := authMiddleware.NewJWTAuth(jwtSecret)

	httpHandler.RegisterRoutes(r, svc, jwtAuth)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
	}

	go func() {
		slog.Info("observability-agent starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down observability-agent")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

func collectionLoop(ctx context.Context, svc *services.ObservabilityService, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Collect immediately on startup
	if err := svc.CollectAll(ctx); err != nil {
		slog.Warn("initial collection failed", "err", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := svc.CollectAll(ctx); err != nil {
				slog.Warn("collection cycle failed", "err", err)
			}
		}
	}
}

func targetRefreshLoop(ctx context.Context, svc *services.ObservabilityService, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Refresh immediately on startup so the first collection cycle already
	// has tenant targets, not just the host cluster.
	svc.RefreshTargets(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			svc.RefreshTargets(ctx)
		}
	}
}

func waitPostgres(ctx context.Context, db *sql.DB) error {
	for i := 0; i < 30; i++ {
		if err := db.PingContext(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("postgres not ready after 30s")
}

func runMigrations(db *sql.DB, schema string) error {
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	if _, err := db.Exec(fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", schema)); err != nil {
		return err
	}
	return goose.Up(db, "migrations")
}

func ensureSearchPath(dsn, schema string) string {
	if strings.Contains(dsn, "search_path") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + schema
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}
