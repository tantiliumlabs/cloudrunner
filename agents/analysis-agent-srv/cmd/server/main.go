package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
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

	httpHandler "github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/adapters/messaging/rabbitmq"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/services"
)

const dbSchema = "analysis"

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

	repo := pgRepo.NewAnalysisRepository(db)

	mqURL := os.Getenv("RABBITMQ_URL")

	var decisionPub *rabbitmq.DecisionPublisher
	var insightPub *rabbitmq.InsightPublisher
	var telemetryConsumer *rabbitmq.TelemetryConsumer

	if mqURL != "" {
		var err error
		decisionPub, err = rabbitmq.NewDecisionPublisher(mqURL)
		if err != nil {
			slog.Warn("decision publisher unavailable", "err", err)
		} else {
			defer decisionPub.Close()
		}

		insightPub, err = rabbitmq.NewInsightPublisher(mqURL)
		if err != nil {
			slog.Warn("insight publisher unavailable", "err", err)
		} else {
			defer insightPub.Close()
		}

		telemetryConsumer, err = rabbitmq.NewTelemetryConsumer(mqURL)
		if err != nil {
			slog.Warn("telemetry consumer unavailable", "err", err)
		} else {
			defer telemetryConsumer.Close()
		}
	}

	minPublishRiskScore := 0.0
	if v := strings.TrimSpace(os.Getenv("INSIGHT_PUBLISH_MIN_RISK_SCORE")); v != "" {
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			minPublishRiskScore = parsed
		} else {
			slog.Warn("invalid INSIGHT_PUBLISH_MIN_RISK_SCORE, using default", "value", v, "err", err)
		}
	}
	svc := services.NewAnalysisService(repo, decisionPub, insightPub, minPublishRiskScore)

	if telemetryConsumer != nil {
		analyzeHandler := func(ctx context.Context, clusterID string, metrics map[string]float64) error {
			_, err := svc.Analyze(ctx, clusterID, metrics)
			return err
		}
		if err := telemetryConsumer.Start(ctx, analyzeHandler); err != nil {
			slog.Error("failed to start telemetry consumer", "err", err)
			os.Exit(1)
		}
		slog.Info("telemetry consumer started, listening on observability.telemetry")
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8093"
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
		slog.Info("analysis-agent starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down analysis-agent")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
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
