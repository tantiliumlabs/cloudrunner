package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/collector"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/http/handler"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/http/middleware"
	k8sscaler "github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/services"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

const dbSchema = "predictor"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	databaseURL := mustEnv("DATABASE_URL")
	databaseURL = ensureSearchPath(databaseURL, dbSchema)
	port := envOr("PORT", "8089")
	horizonMins := envIntOr("FORECAST_HORIZON_MINS", 60)

	// ─── Database ───────────────────────────────────────────────────────────────
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(databaseURL)))
	defer sqldb.Close()

	waitForDB(ctx, sqldb)

	if err := ensureSchema(ctx, sqldb, dbSchema); err != nil {
		log.Fatalf("ensure schema: %v", err)
	}

	migrationsDir := envOr("MIGRATIONS_DIR", "migrations")
	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("goose dialect: %v", err)
	}
	if err := goose.Up(sqldb, migrationsDir); err != nil {
		log.Fatalf("goose up: %v", err)
	}

	db := bun.NewDB(sqldb, pgdialect.New())
	repo := postgres.New(db)

	// ─── Optional Kubernetes scaler ──────────────────────────────────────────────
	var scaler ports.Scaler
	if k8sScaler, err := k8sscaler.NewScaler(); err != nil {
		log.Printf("[warn] Kubernetes scaler unavailable: %v — scaling actions will be skipped", err)
	} else {
		scaler = k8sScaler
	}

	// ─── Services ────────────────────────────────────────────────────────────────
	forecastSvc := services.NewForecastingService(repo, horizonMins)
	scalingSvc := services.NewScalingService(repo, scaler)

	// ─── Optional Prometheus metrics collector ───────────────────────────────────
	// Opt-in via PROMETHEUS_URL: polls per-workload CPU/memory usage and feeds
	// it into forecastSvc, so metric_series fills automatically instead of
	// relying solely on the manual POST /metrics ingestion endpoint.
	if promURL := os.Getenv("PROMETHEUS_URL"); promURL != "" {
		clusterID := envOr("CLUSTER_ID", defaultClusterID())
		interval := time.Duration(envIntOr("METRIC_COLLECTION_INTERVAL_SECS", 60)) * time.Second
		coll := collector.New(promURL, clusterID, interval, forecastSvc)
		go coll.Run(ctx)
		log.Printf("[collector] polling Prometheus at %s every %s (cluster=%s)", promURL, interval, clusterID)
	} else {
		log.Printf("[collector] PROMETHEUS_URL not set — automatic metric collection disabled, only manual POST /metrics will populate data")
	}

	// ─── HTTP Server ──────────────────────────────────────────────────────────────
	jwtAuth := authMiddleware.NewJWTAuth(mustEnv("AUTH_JWT_ACCESS_SECRET"))
	h := handler.New(forecastSvc, scalingSvc)
	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      h.Router(jwtAuth),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("[server] predictive-scaler listening on :%s (horizon=%dm)", port, horizonMins)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("[server] shutting down...")
	stop()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("[server] shutdown error: %v", err)
	}
	log.Println("[server] stopped")
}

func waitForDB(ctx context.Context, db *sql.DB) {
	backoff := 500 * time.Millisecond
	for {
		if err := db.PingContext(ctx); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			log.Fatal("shutdown before database became ready")
		case <-time.After(backoff):
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
	}
}

func ensureSchema(ctx context.Context, db *sql.DB, schema string) error {
	_, err := db.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", schema))
	return err
}

func ensureSearchPath(dsn, schema string) string {
	if strings.Contains(dsn, "search_path") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%ssearch_path=%s", dsn, sep, schema)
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

func defaultClusterID() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "default"
}

func envIntOr(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n := 0
	for _, c := range v {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	return n
}
