package main

import (
	"context"
	"database/sql"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"os/signal"
	"syscall"

	"github.com/go-chi/chi/v5"
	"github.com/pressly/goose/v3"
	"google.golang.org/grpc"

	_ "github.com/tantiliumlabs/cloudrunner/services/security-collector/docs"
	grpcHandler "github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/adapters/grpc/handler"
	httpHandler "github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/adapters/messaging/rabbitmq"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/services"

	httpSwagger "github.com/swaggo/http-swagger/v2"
)

// @title Security Collector API
// @version 1.0
// @description API for ingesting security signals and serving posture insights.
// @BasePath /
func main() {
	appCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	databaseURL = ensureSearchPath(databaseURL, "public")

	// Wait for Postgres to be ready.
	var repo *postgres.PostgresRepository
	var err error
	backoff := 500 * time.Millisecond
	for {
		repo, err = postgres.NewPostgresRepository(databaseURL)
		if err == nil {
			break
		}
		slog.Warn("repository init failed", "error", err, "retry_in", backoff)
		select {
		case <-appCtx.Done():
			log.Fatalf("Shutdown before database became ready")
		case <-time.After(backoff):
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
	}
	defer repo.Close()

	if envBool("RUN_MIGRATIONS", true) {
		migrationsDir := os.Getenv("MIGRATIONS_DIR")
		if strings.TrimSpace(migrationsDir) == "" {
			migrationsDir = "migrations"
		}
		if err := runMigrations(appCtx, repo.DB(), migrationsDir); err != nil {
			log.Fatalf("db migrations failed: %v", err)
		}
	}

	var publisher *rabbitmq.PosturePublisher
	rabbitURL := os.Getenv("RABBITMQ_URL")
	if rabbitURL != "" {
		retry := 500 * time.Millisecond
		for {
			publisher, err = rabbitmq.NewPosturePublisher(rabbitmq.PublisherConfig{
				URL:        rabbitURL,
				Exchange:   rabbitmq.EnvString("RABBITMQ_EXCHANGE", "security.posture"),
				RoutingKey: rabbitmq.EnvString("RABBITMQ_ROUTING_KEY", "posture.snapshot"),
			})
			if err == nil {
				defer publisher.Close()
				break
			}
			slog.Warn("RabbitMQ publisher init failed", "error", err, "retry_in", retry)
			select {
			case <-appCtx.Done():
				log.Fatalf("Shutdown before RabbitMQ became ready")
			case <-time.After(retry):
				if retry < 5*time.Second {
					retry *= 2
				}
			}
		}
	}

	collectorService := services.NewCollectorServiceWithPublisher(repo, publisher)

	// The gRPC ingest API has no authentication (anyone who reaches it could
	// write findings), and nothing calls it, so it stays off unless enabled.
	var grpcServer *grpc.Server
	if envBool("GRPC_ENABLED", false) {
		grpcServer = grpc.NewServer()
		grpcHandler.RegisterCollectorServer(grpcServer, collectorService)

		grpcListener, err := net.Listen("tcp", ":50051")
		if err != nil {
			log.Fatalf("Failed to listen on gRPC port: %v", err)
		}

		go func() {
			slog.Warn("starting unauthenticated gRPC server", "port", 50051)
			if err := grpcServer.Serve(grpcListener); err != nil {
				log.Fatalf("Failed to serve gRPC: %v", err)
			}
		}()
	}

	router := chi.NewRouter()

	metrics := httpmetrics.New()
	router.Use(httpmetrics.Middleware(metrics))
	router.Handle("/metrics", httpmetrics.Handler())

	httpHandler.RegisterRoutes(router, collectorService)
	router.Get("/swagger/*", httpSwagger.Handler(
		httpSwagger.URL("/swagger/doc.json"),
	))

	httpPort := envPort("HTTP_PORT", 8084)
	httpAddr := ":" + strconv.Itoa(httpPort)

	httpServer := &http.Server{
		Addr:           httpAddr,
		Handler:        router,
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   15 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20, // 1 MiB
	}

	go func() {
		slog.Info("starting HTTP server", "addr", httpAddr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Failed to serve HTTP: %v", err)
		}
	}()

	<-appCtx.Done()
	slog.Info("shutting down servers")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if grpcServer != nil {
		grpcServer.GracefulStop()
	}
	if err := httpServer.Shutdown(ctx); err != nil {
		slog.Error("HTTP server shutdown error", "error", err)
	}

	slog.Info("servers stopped")
}

func envPort(key string, fallback int) int {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	switch v {
	case "1", "true", "t", "yes", "y", "on":
		return true
	case "0", "false", "f", "no", "n", "off":
		return false
	default:
		return fallback
	}
}

func ensureSearchPath(dsn, schema string) string {
	if strings.Contains(dsn, "search_path=") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + url.QueryEscape(schema)
}

func runMigrations(ctx context.Context, db *sql.DB, migrationsDir string) error {
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	// Uses .sql files in migrationsDir; no schema creation, targets public via search_path.
	return goose.UpContext(ctx, db, migrationsDir)
}
