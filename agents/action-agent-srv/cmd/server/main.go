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

	httpHandler "github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/http/middleware"
	k8sExecutor "github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/messaging/rabbitmq"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/services"
)

const dbSchema = "action"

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

	repo := pgRepo.NewActionRepository(db)

	var executor ports.KubernetesExecutor
	if exec, err := k8sExecutor.NewExecutor(); err != nil {
		slog.Warn("kubernetes executor unavailable, actions will be logged only", "err", err)
	} else {
		executor = exec
	}

	mqURL := os.Getenv("RABBITMQ_URL")

	var outcomePub *rabbitmq.OutcomePublisher
	var decisionConsumer *rabbitmq.DecisionConsumer

	if mqURL != "" {
		var err error
		outcomePub, err = rabbitmq.NewOutcomePublisher(mqURL)
		if err != nil {
			slog.Warn("outcome publisher unavailable", "err", err)
		} else {
			defer outcomePub.Close()
		}

		decisionConsumer, err = rabbitmq.NewDecisionConsumer(mqURL)
		if err != nil {
			slog.Warn("decision consumer unavailable", "err", err)
		} else {
			defer decisionConsumer.Close()
		}
	}

	svc := services.NewActionService(repo, executor, outcomePub)

	if decisionConsumer != nil {
		if err := decisionConsumer.Start(ctx, svc.ProcessDecision); err != nil {
			slog.Error("failed to start decision consumer", "err", err)
			os.Exit(1)
		}
		slog.Info("decision consumer started, listening on analysis.decisions")
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8094"
	}

	// AUTH_JWT_ACCESS_SECRET matches the env var name kubeopera-api uses for
	// the same shared secret (fed from auth-service's shared-jwt-access-secret
	// SealedSecret) — action-agent-srv only validates auth-service-issued
	// tokens, it never issues its own.
	jwtSecret := strings.TrimSpace(os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if jwtSecret == "" {
		slog.Error("AUTH_JWT_ACCESS_SECRET is required")
		os.Exit(1)
	}
	jwtAuth := authMiddleware.NewJWTAuth(jwtSecret)

	metrics := httpmetrics.New()

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", "Authorization"},
	}))
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	httpHandler.RegisterRoutes(r, svc, executor, jwtAuth)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
	}

	go func() {
		slog.Info("action-agent starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down action-agent")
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
