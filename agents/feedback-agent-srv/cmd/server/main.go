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

	httpHandler "github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/adapters/messaging/rabbitmq"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/services"
)

const dbSchema = "feedback"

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

	repo := pgRepo.NewOutcomeRepository(db)

	mqURL := os.Getenv("RABBITMQ_URL")

	var feedbackPub *rabbitmq.FeedbackPublisher
	var outcomeConsumer *rabbitmq.OutcomeConsumer

	if mqURL != "" {
		var err error
		feedbackPub, err = rabbitmq.NewFeedbackPublisher(mqURL)
		if err != nil {
			slog.Warn("feedback publisher unavailable", "err", err)
		} else {
			defer feedbackPub.Close()
		}

		outcomeConsumer, err = rabbitmq.NewOutcomeConsumer(mqURL)
		if err != nil {
			slog.Warn("outcome consumer unavailable", "err", err)
		} else {
			defer outcomeConsumer.Close()
		}
	}

	svc := services.NewFeedbackService(repo, feedbackPub)

	if outcomeConsumer != nil {
		if err := outcomeConsumer.Start(ctx, svc.ProcessOutcome); err != nil {
			slog.Error("failed to start outcome consumer", "err", err)
			os.Exit(1)
		}
		slog.Info("outcome consumer started, listening on action.outcomes")
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8095"
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", "X-API-Key"},
	}))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	httpHandler.RegisterRoutes(r, svc)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
	}

	go func() {
		slog.Info("feedback-agent starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down feedback-agent")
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
