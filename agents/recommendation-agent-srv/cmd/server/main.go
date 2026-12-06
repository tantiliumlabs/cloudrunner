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

	claudeAdvisor "github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/ai"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/aicredential"
	httpHandler "github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/messaging/rabbitmq"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/llm"
)

const dbSchema = "recommendation"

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

	repo := pgRepo.NewRecommendationRepository(db)

	var advisor ports.AIAdvisor
	aiCred := aicredential.New(
		strings.TrimSpace(os.Getenv("AUTH_SERVICE_BASE_URL")),
		strings.TrimSpace(os.Getenv("AI_CREDENTIAL_INTERNAL_API_KEY")),
	)
	gateway, gwErr := llm.NewRouterFromEnv()
	switch {
	case gwErr != nil:
		slog.Error("model gateway misconfigured — recommendations will not be generated", "err", gwErr)
	case aiCred.Configured():
		advisor = claudeAdvisor.NewClaudeAdvisor(gateway, aiCred)
		slog.Info("advisor initialized", "models", gateway.Candidates(&llm.Request{Tier: llm.TierStandard}))
	default:
		slog.Warn("AUTH_SERVICE_BASE_URL/AI_CREDENTIAL_INTERNAL_API_KEY not set — recommendations will not be generated")
	}

	svc := services.NewRecommendationService(repo, advisor)

	mqURL := os.Getenv("RABBITMQ_URL")
	var insightConsumer *rabbitmq.InsightConsumer
	if mqURL != "" {
		var err error
		insightConsumer, err = rabbitmq.NewInsightConsumer(mqURL)
		if err != nil {
			slog.Warn("insight consumer unavailable", "err", err)
		} else {
			defer insightConsumer.Close()
		}
	}

	if insightConsumer != nil {
		if err := insightConsumer.Start(ctx, svc.ProcessInsight); err != nil {
			slog.Error("failed to start insight consumer", "err", err)
			os.Exit(1)
		}
		slog.Info("insight consumer started, listening on analysis.insights")
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8096"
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
		slog.Info("recommendation-agent starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down recommendation-agent")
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
