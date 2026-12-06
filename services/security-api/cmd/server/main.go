package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"os/signal"
	"syscall"
	// The runtime image has no zoneinfo; scanner schedules use IANA names.
	_ "time/tzdata"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"google.golang.org/grpc"

	_ "github.com/tantiliumlabs/cloudrunner/services/security-api/docs"
	grpcHandler "github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/grpc/handler"
	httpHandler "github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/messaging/rabbitmq"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/tenancy"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/services"

	httpSwagger "github.com/swaggo/http-swagger/v2"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const dbSchema = "security"

// @title Security API
// @version 1.0
// @description Security posture API for dashboards and external consumers.
// @BasePath /api/v1
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Fail before touching the database if the API would start open.
	authCfg := &httpHandler.AuthConfig{
		JWTSecrets:    httpHandler.JWTSecrets(os.Getenv("JWT_SECRET"), os.Getenv("AUTH_JWT_ACCESS_SECRET")),
		ServiceAPIKey: strings.TrimSpace(os.Getenv("API_KEY")),
		Namespaces: tenancy.NewHTTPResolver(
			requiredEnv("AUTH_SERVICE_BASE_URL"),
			requiredEnv("KUBEOPERA_API_BASE_URL"),
		),
		TenantClusterID: envString("TENANT_CLUSTER_ID", "default"),
	}
	if err := authCfg.Validate(); err != nil {
		log.Fatalf("auth configuration: %v", err)
	}

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	databaseURL = ensureSearchPath(databaseURL, dbSchema)

	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(databaseURL)))
	defer sqlDB.Close()

	// Wait for Postgres to be ready (docker-compose depends_on doesn't guarantee readiness).
	backoff := 500 * time.Millisecond
	for {
		if err := sqlDB.PingContext(ctx); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			log.Fatalf("Shutdown before database became ready")
		case <-time.After(backoff):
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
	}

	if err := ensureSchema(ctx, sqlDB, dbSchema); err != nil {
		log.Fatalf("ensure schema %q failed: %v", dbSchema, err)
	}

	if envBool("RUN_MIGRATIONS", true) {
		migrationsDir := os.Getenv("MIGRATIONS_DIR")
		if strings.TrimSpace(migrationsDir) == "" {
			migrationsDir = "migrations"
		}
		if err := runMigrations(ctx, sqlDB, migrationsDir); err != nil {
			log.Fatalf("db migrations failed: %v", err)
		}
	}

	db := bun.NewDB(sqlDB, pgdialect.New())
	repo := postgres.NewPostureRepository(db)
	service := services.NewSecurityService(repo)

	// Start RabbitMQ consumer with retry to avoid crashing when broker isn't ready yet.
	if rabbitURL := os.Getenv("RABBITMQ_URL"); rabbitURL != "" {
		go func() {
			consumer, err := rabbitmq.NewConsumer(rabbitmq.ConsumerConfig{
				URL:        rabbitURL,
				Exchange:   rabbitmq.EnvString("RABBITMQ_EXCHANGE", "security.posture"),
				Queue:      rabbitmq.EnvString("RABBITMQ_QUEUE", "security-api.posture.snapshots"),
				RoutingKey: rabbitmq.EnvString("RABBITMQ_ROUTING_KEY", "posture.snapshot"),
				Prefetch:   rabbitmq.EnvInt("RABBITMQ_PREFETCH", 10),
				Consumer:   rabbitmq.EnvString("RABBITMQ_CONSUMER", "github.com/tantiliumlabs/cloudrunner/services/security-api"),
			})
			if err != nil {
				slog.Error("RabbitMQ consumer config invalid", "error", err)
				return
			}

			// Start keeps reconnecting by itself until ctx is cancelled.
			_ = consumer.Start(ctx, func(msgCtx context.Context, body []byte) error {
				var report domain.SecurityPostureReport
				if err := json.Unmarshal(body, &report); err != nil {
					return err
				}
				if report.ClusterID == "" {
					return fmt.Errorf("cluster_id is required")
				}
				return repo.UpsertReport(msgCtx, &report)
			})
			slog.Info("RabbitMQ consumer started",
				"exchange", rabbitmq.EnvString("RABBITMQ_EXCHANGE", "security.posture"),
				"queue", rabbitmq.EnvString("RABBITMQ_QUEUE", "security-api.posture.snapshots"),
			)
		}()
	}

	// Scanner schedule: runs the cluster scanners only in their window.
	var routeOpts []httpHandler.RouteOption
	if envBool("SCANNER_CONTROL_ENABLED", false) {
		scanners, err := newScannerService(db)
		if err != nil {
			log.Fatalf("scanner control: %v", err)
		}
		routeOpts = append(routeOpts, httpHandler.WithScanners(scanners))
		interval := 30 * time.Second
		if d, err := time.ParseDuration(os.Getenv("SCANNER_RECONCILE_INTERVAL")); err == nil && d >= 5*time.Second {
			interval = d
		}
		go scanners.Run(ctx, interval)
		slog.Info("scanner control enabled", "interval", interval)
	}

	httpPort := envPort("HTTP_PORT", 8086)
	grpcPort := envPort("GRPC_PORT", 50053)

	// The gRPC API has no authentication and no caller, so it stays off
	// unless explicitly enabled (for a trusted, network-isolated consumer).
	var grpcServer *grpc.Server
	if envBool("GRPC_ENABLED", false) {
		grpcServer = grpc.NewServer()
		grpcHandler.RegisterSecurityService(grpcServer, service)

		grpcListener, err := net.Listen("tcp", ":"+strconv.Itoa(grpcPort))
		if err != nil {
			log.Fatalf("Failed to listen on gRPC port: %v", err)
		}

		go func() {
			slog.Warn("starting unauthenticated gRPC server", "port", grpcPort)
			if err := grpcServer.Serve(grpcListener); err != nil {
				log.Fatalf("Failed to serve gRPC: %v", err)
			}
		}()
	}

	router := chi.NewRouter()
	// Browsers normally reach this API through the dashboard's server-side
	// proxy, so no origin is allowed unless CORS_ALLOWED_ORIGINS lists it.
	router.Use(cors.Handler(cors.Options{
		AllowedOrigins:   splitList(os.Getenv("CORS_ALLOWED_ORIGINS")),
		AllowedMethods:   []string{"GET", "PUT", "POST", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-Cluster-ID"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: false,
		MaxAge:           300,
	}))

	metrics := httpmetrics.New()
	router.Use(httpmetrics.Middleware(metrics))
	router.Handle("/metrics", httpmetrics.Handler())

	httpHandler.RegisterRoutes(router, service, authCfg, routeOpts...)
	router.Get("/swagger/*", httpSwagger.Handler(
		httpSwagger.URL("/swagger/doc.json"),
	))

	httpServer := &http.Server{
		Addr:           ":" + strconv.Itoa(httpPort),
		Handler:        router,
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   15 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20, // 1 MiB
	}

	go func() {
		slog.Info("starting HTTP server", "port", httpPort)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Failed to serve HTTP: %v", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down servers")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if grpcServer != nil {
		grpcServer.GracefulStop()
	}
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		slog.Error("HTTP server shutdown error", "error", err)
	}

	slog.Info("servers stopped")
}

// newScannerService controls the scanner workloads on the cluster this
// runs in, through its ServiceAccount.
func newScannerService(db *bun.DB) (*services.ScannerService, error) {
	targets, err := kubernetes.ParseTargets(envString("SCANNER_TARGETS", kubernetes.DefaultTargets))
	if err != nil {
		return nil, err
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("needs to run in the cluster: %w", err)
	}
	client, err := k8s.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return services.NewScannerService(postgres.NewScannerControlRepository(db), kubernetes.NewScanners(client, targets)), nil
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

func requiredEnv(key string) string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		log.Fatalf("%s is required", key)
	}
	return v
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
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
	parsed, err := url.Parse(dsn)
	if err != nil {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		return dsn + sep + "search_path=" + url.QueryEscape(schema)
	}

	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func ensureSchema(ctx context.Context, db *sql.DB, schema string) error {
	if !regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`).MatchString(schema) {
		return fmt.Errorf("invalid schema name %q", schema)
	}
	// Use a double-quoted identifier to prevent any SQL injection. The name is
	// already validated to be alphanumeric+underscore, so no escaping is needed,
	// but explicit quoting is an additional layer of defence.
	_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE SCHEMA IF NOT EXISTS "%s"`, schema))
	return err
}

func runMigrations(ctx context.Context, db *sql.DB, migrationsDir string) error {
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	// Uses .sql files in migrationsDir; no schema creation, targets public via search_path.
	return goose.UpContext(ctx, db, migrationsDir)
}
