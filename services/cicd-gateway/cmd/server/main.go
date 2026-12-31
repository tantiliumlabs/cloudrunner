package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/adapters/buildservice"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/adapters/githubapp"
	httpHandler "github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/adapters/messaging/rabbitmq"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/adapters/slack"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/services"
)

const dbSchema = "cicd"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	databaseURL = ensureSearchPath(databaseURL, dbSchema)

	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(databaseURL)))
	defer sqlDB.Close()

	// Wait for Postgres to be ready.
	backoff := 500 * time.Millisecond
	for {
		if err := sqlDB.PingContext(ctx); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			log.Fatalf("shutdown before database became ready")
		case <-time.After(backoff):
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
	}

	if err := ensureSchema(ctx, sqlDB, dbSchema); err != nil {
		log.Fatalf("ensure schema %q: %v", dbSchema, err)
	}

	if envBool("RUN_MIGRATIONS", true) {
		migrationsDir := strings.TrimSpace(os.Getenv("MIGRATIONS_DIR"))
		if migrationsDir == "" {
			migrationsDir = "migrations"
		}
		if err := runMigrations(ctx, sqlDB, migrationsDir); err != nil {
			log.Fatalf("migrations failed: %v", err)
		}
	}

	db := bun.NewDB(sqlDB, pgdialect.New())
	repo := postgres.NewRepository(db)

	// Optional RabbitMQ publisher.
	// Declared as the interface, not *rabbitmq.Publisher: a nil pointer
	// stored in an interface is non-nil, so the services' "publisher !=
	// nil" guards would have called through to a nil Publisher and
	// panicked on the first event whenever RabbitMQ wasn't configured.
	var publisher ports.EventPublisher
	if rabbitURL := os.Getenv("RABBITMQ_URL"); rabbitURL != "" {
		exchange := rabbitmq.EnvString("RABBITMQ_EXCHANGE", "cicd.events")
		p, err := rabbitmq.NewPublisher(rabbitURL, exchange)
		if err != nil {
			slog.Warn("RabbitMQ publisher unavailable — events will not be published", "error", err)
		} else {
			publisher = p
			defer p.Close()
		}
	}

	githubSecret := os.Getenv("GITHUB_WEBHOOK_SECRET")
	gitlabToken := os.Getenv("GITLAB_WEBHOOK_TOKEN")

	// engine=argo pipelines: per-pipeline webhook secrets are sealed with
	// WEBHOOK_SECRET_KEY (base64, 32 bytes), and runs execute on
	// build-service. Without both, argo pipelines are refused (503) while
	// external-engine pipelines work exactly as before.
	secrets, err := services.NewSecretBox(strings.TrimSpace(os.Getenv("WEBHOOK_SECRET_KEY")))
	if err != nil {
		log.Fatalf("WEBHOOK_SECRET_KEY: %v", err)
	}
	var executor ports.RunExecutor
	if c := buildservice.NewClient(os.Getenv("BUILD_SERVICE_BASE_URL"), os.Getenv("BUILD_SERVICE_API_KEY")); c != nil {
		executor = c
	}

	pipelineSvc := services.NewPipelineService(repo, publisher, secrets)
	// The platform GitHub App: pull request files for PR checks, and
	// commit statuses for platform runs. Optional; without it PR checks
	// run every opted-in pipeline and nothing is reported to GitHub.
	if appID := strings.TrimSpace(os.Getenv("PLATFORM_GITHUB_APP_ID")); appID != "" {
		apiURL := getenvDefault("GITHUB_API_URL", "https://api.github.com")
		// A bad key disables the feature rather than the service: tenant
		// pipelines don't depend on it.
		if app, err := githubapp.New(appID, os.Getenv("PLATFORM_GITHUB_APP_PRIVATE_KEY"), apiURL); err != nil {
			slog.Error("platform GitHub App disabled", "app_id", appID, "error", err)
		} else {
			// PLATFORM_CI_RUN_URL: run page linked from GitHub, with {run_id}.
			pipelineSvc.WithGitHost(app, os.Getenv("PLATFORM_CI_RUN_URL"))
			// Platform pipelines whose environments name no gitops
			// repository (public repositories' pipelines.yaml) deploy here.
			pipelineSvc.WithDefaultGitopsRepository(os.Getenv("PLATFORM_GITOPS_REPOSITORY"))
			slog.Info("platform GitHub App enabled", "app_id", appID)
		}
	}
	// Platform run status changes go to a Slack channel. Optional; a bad
	// URL disables the messages rather than the service.
	if hook := strings.TrimSpace(os.Getenv("PLATFORM_CI_SLACK_WEBHOOK_URL")); hook != "" {
		// PLATFORM_CI_PAGE_URL: the Platform CI/CD page linked from messages.
		if n, err := slack.New(hook, strings.TrimSpace(os.Getenv("PLATFORM_CI_PAGE_URL"))); err != nil {
			slog.Error("slack run notices disabled", "error", err)
		} else {
			pipelineSvc.WithNotifier(n)
			go n.Run(ctx)
			slog.Info("slack run notices enabled")
		}
	}
	runSvc := services.NewRunService(pipelineSvc, repo, executor)
	// PLATFORM_WEBHOOK_SECRET: the platform GitHub App's webhook secret,
	// shared by the platform tenant's per-service pipelines.
	webhookSvc := services.NewWebhookService(githubSecret, gitlabToken, pipelineSvc, runSvc, repo).
		WithPlatformSecret(strings.TrimSpace(os.Getenv("PLATFORM_WEBHOOK_SECRET")))
	go runSvc.RunExpiryLoop(ctx, 5*time.Minute)

	router := chi.NewRouter()
	router.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-Api-Key"},
		AllowCredentials: false,
		MaxAge:           300,
	}))

	// Prometheus HTTP metrics (KUB-39). Registered at the top level, before
	// RegisterRoutes applies APIKeyAuth to the /api/v1 group, so /metrics
	// itself stays unauthenticated for the Prometheus scraper.
	metrics := httpmetrics.New()
	router.Use(httpmetrics.Middleware(metrics))
	router.Handle("/metrics", httpmetrics.Handler())

	httpHandler.RegisterRoutes(router, pipelineSvc, webhookSvc, runSvc)

	httpPort := envPort("HTTP_PORT", 8087)
	srv := &http.Server{
		Addr:           ":" + strconv.Itoa(httpPort),
		Handler:        router,
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   15 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	go func() {
		slog.Info("starting cicd-gateway", "port", httpPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down cicd-gateway")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
	}
}

func getenvDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envPort(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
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
	q := parsed.Query()
	q.Set("search_path", schema)
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func ensureSchema(ctx context.Context, db *sql.DB, schema string) error {
	if !regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`).MatchString(schema) {
		return fmt.Errorf("invalid schema name %q", schema)
	}
	_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE SCHEMA IF NOT EXISTS "%s"`, schema))
	return err
}

func runMigrations(ctx context.Context, db *sql.DB, dir string) error {
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.UpContext(ctx, db, dir)
}
