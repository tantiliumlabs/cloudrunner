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
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/argo"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/cicdgateway"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/githubapp"
	httpHandler "github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/kubeopera"
	buildk8s "github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/services"
)

// dbSchema mirrors cicd-gateway/kubeopera-api's convention: each service
// on the shared Postgres instance gets its own schema + its own goose
// version-tracking table (via search_path), so migrations never collide
// across services sharing one physical database.
const dbSchema = "build_service"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The self-hosted registry tenant images are pushed to (must equal
	// kubeopera-api's CLUSTER_REGISTRY_HOST).
	if os.Getenv("CLUSTER_REGISTRY_HOST") == "" {
		log.Printf("CLUSTER_REGISTRY_HOST is not set; images are pushed to the placeholder %s", services.DefaultImageRegistry)
	}
	services.SetImageRegistry(os.Getenv("CLUSTER_REGISTRY_HOST"))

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

	runner, err := buildk8s.NewKanikoRunner()
	if err != nil {
		log.Fatalf("kaniko runner: %v", err)
	}

	// cicdClient is nil when CICD_GATEWAY_BASE_URL/API_KEY aren't
	// configured (e.g. local dev) -- BuildService silently skips pipeline
	// progress reporting in that case, matching every build created before
	// this feature existed.
	cicdClient := cicdgateway.NewClient(os.Getenv("CICD_GATEWAY_BASE_URL"), os.Getenv("CICD_GATEWAY_API_KEY"))

	buildSvc := services.NewBuildService(repo, repo, runner, cicdClient)
	// Closes pipeline runs left "running" by a watcher that died with an
	// earlier process, and resumes watching builds still in flight.
	go buildSvc.RunPipelineReconcileLoop(ctx)

	// engine=argo pipeline runs (Argo Workflows). Off -- routes answer 503
	// -- unless ARGO_ENABLED; KUBEOPERA_API_* is the deploy step's path
	// into kubeopera-api, CALLBACK_BASE_URL how workflow pods reach us.
	var pipelineRuns *services.PipelineRunService
	if envBool("ARGO_ENABLED", false) {
		kcfg, err := buildk8s.LoadConfig()
		if err != nil {
			log.Fatalf("argo: %v", err)
		}
		engine, err := argo.NewEngine(kcfg, os.Getenv("ARGO_SERVER_URL"))
		if err != nil {
			log.Fatalf("argo engine: %v", err)
		}
		clientset, err := kubernetes.NewForConfig(kcfg)
		if err != nil {
			log.Fatalf("argo clientset: %v", err)
		}
		var deployer ports.AppDeployer
		if c := kubeopera.NewClient(os.Getenv("KUBEOPERA_API_BASE_URL"), os.Getenv("KUBEOPERA_API_INTERNAL_KEY")); c != nil {
			deployer = c
		} else {
			slog.Warn("KUBEOPERA_API_BASE_URL/KUBEOPERA_API_INTERNAL_KEY not set -- pipeline deploy steps will fail")
		}
		var reporter interface {
			ReportRun(context.Context, string, cicdgateway.RunReport) error
		}
		if cicdClient != nil {
			reporter = cicdClient
		}
		pipelineRuns = services.NewPipelineRunService(repo, engine, buildk8s.NewCISecrets(clientset), deployer, reporter,
			envString("CALLBACK_BASE_URL", "http://build-service.kubeopera-core.svc.cluster.local:8098"))
		// Platform pipelines (the platform's own services): need the
		// platform GitHub App. A bad key disables them, not the service.
		if appID := strings.TrimSpace(os.Getenv("PLATFORM_GITHUB_APP_ID")); appID != "" {
			app, err := githubapp.New(appID, os.Getenv("PLATFORM_GITHUB_APP_PRIVATE_KEY"), envString("GITHUB_API_URL", "https://api.github.com"))
			if err != nil {
				slog.Error("platform pipelines disabled", "error", err)
			} else {
				pipelineRuns.WithPlatform(services.PlatformConfig{
					ImagePrefix: envString("PLATFORM_IMAGE_PREFIX", "ghcr.io/tantiliumlabs/"),
					PushSecret:  envString("PLATFORM_PUSH_SECRET", "platform-registry-push"),
				}, app, buildk8s.NewDeployments(clientset))
				go pipelineRuns.RunPlatformTokenRefresh(ctx)
				slog.Info("platform pipelines enabled", "app_id", appID)
			}
		}
		go pipelineRuns.Watch(ctx)
	}
	webhookSvc := services.NewWebhookService(os.Getenv("GITHUB_WEBHOOK_SECRET"), os.Getenv("GITLAB_WEBHOOK_TOKEN"), buildSvc)

	router := chi.NewRouter()
	router.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-Api-Key"},
		AllowCredentials: false,
		MaxAge:           300,
	}))

	httpHandler.RegisterRoutes(router, buildSvc, webhookSvc, pipelineRuns)

	httpPort := envPort("HTTP_PORT", 8098)
	srv := &http.Server{
		Addr:           ":" + strconv.Itoa(httpPort),
		Handler:        router,
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   15 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	go func() {
		slog.Info("starting build-service", "port", httpPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down build-service")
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

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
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
