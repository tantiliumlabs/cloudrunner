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

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/adapters/authservice"
	httpHandler "github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/adapters/http/handler"
	provisionerk8s "github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/adapters/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/services"
)

// dbSchema mirrors build-service/cicd-gateway's convention: each service on
// the shared Postgres instance gets its own schema + its own goose
// version-tracking table (via search_path), so migrations never collide
// across services sharing one physical database.
const dbSchema = "cluster_provisioner"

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

	runner, err := provisionerk8s.NewTerraformJobRunner()
	if err != nil {
		log.Fatalf("terraform job runner: %v", err)
	}

	authServiceBaseURL := strings.TrimSpace(os.Getenv("AUTH_SERVICE_BASE_URL"))
	if authServiceBaseURL == "" {
		log.Fatal("AUTH_SERVICE_BASE_URL is required")
	}
	credentialResolver := authservice.NewClient(authServiceBaseURL, os.Getenv("AUTH_SERVICE_API_KEY"))

	provisionSvc := services.NewProvisionService(repo, runner, credentialResolver)

	router := chi.NewRouter()
	router.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-Api-Key"},
		AllowCredentials: false,
		MaxAge:           300,
	}))

	httpHandler.RegisterRoutes(router, provisionSvc)

	httpPort := envPort("HTTP_PORT", 8099)
	srv := &http.Server{
		Addr:           ":" + strconv.Itoa(httpPort),
		Handler:        router,
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   15 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	go func() {
		slog.Info("starting cluster-provisioner", "port", httpPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down cluster-provisioner")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
	}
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
