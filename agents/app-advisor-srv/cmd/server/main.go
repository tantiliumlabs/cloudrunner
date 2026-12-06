package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	metricsv1beta1 "k8s.io/metrics/pkg/client/clientset/versioned"

	claudeai "github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/ai"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/aicredential"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/discovery"
	httphandler "github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/http/handler"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/live"
	pgrepo "github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/agents/app-advisor-srv/internal/llm"
)

// streamingAIAdvisor wrapper removed: use the ClaudeAdvisor directly

func main() {
	tenantID := envOrDefault("TENANT_ID", "default")
	port := envOrDefault("PORT", "8105")
	dbURL := os.Getenv("DATABASE_URL")
	kubeconfig := os.Getenv("KUBECONFIG")
	discoveryInterval := parseDuration(envOrDefault("DISCOVERY_INTERVAL", "10m"))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// ─── Database ─────────────────────────────────────────────────────────────
	var db *bun.DB
	if dbURL != "" {
		schema := fmt.Sprintf("advisor_%s", tenantID)
		sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dbURL)))
		defer sqlDB.Close()

		// Create tenant schema and set search_path.
		if _, err := sqlDB.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", schema)); err != nil {
			slog.Warn("could not create schema", "schema", schema, "err", err)
		}
		if _, err := sqlDB.ExecContext(ctx, fmt.Sprintf("SET search_path TO %s", schema)); err != nil {
			slog.Warn("could not set search_path", "err", err)
		}

		_ = goose.SetDialect("postgres")
		if err := goose.Up(sqlDB, "migrations"); err != nil {
			slog.Warn("migrations failed", "err", err)
		}

		db = bun.NewDB(sqlDB, pgdialect.New())
		slog.Info("database ready", "schema", schema)
	} else {
		slog.Warn("DATABASE_URL not set — running without persistence")
	}

	// ─── K8s clients (in-cluster, fallback to kubeconfig) ────────────────────
	var k8sClient kubernetes.Interface
	var metricsClient metricsv1beta1.Interface

	cfg, err := rest.InClusterConfig()
	if err != nil {
		cfg, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
		if err != nil {
			slog.Warn("K8s client unavailable — discovery and live metrics disabled", "err", err)
		}
	}
	if cfg != nil && err == nil {
		k8sClient, _ = kubernetes.NewForConfig(cfg)
		metricsClient, _ = metricsv1beta1.NewForConfig(cfg)
		slog.Info("K8s client connected")
	}

	// ─── Adapters ─────────────────────────────────────────────────────────────
	var repo *pgrepo.Repository
	if db != nil {
		repo = pgrepo.New(db)
	}

	aiCred := aicredential.New(
		envOrDefault("AUTH_SERVICE_BASE_URL", ""),
		os.Getenv("AI_CREDENTIAL_INTERNAL_API_KEY"),
		tenantID,
	)
	if !aiCred.Configured() {
		slog.Warn("AUTH_SERVICE_BASE_URL/AI_CREDENTIAL_INTERNAL_API_KEY not set — AI features will fail if invoked")
	}
	gateway, err := llm.NewRouterFromEnv()
	if err != nil {
		slog.Error("init model gateway", "err", err)
		os.Exit(1)
	}
	advisor := claudeai.NewClaudeAdvisor(gateway, aiCred)
	liveFetcher := live.New(k8sClient, metricsClient)

	// ─── Services ─────────────────────────────────────────────────────────────
	advisorSvc := services.NewAdvisorService(repo, repo, repo, advisor, liveFetcher)

	var discoverySvc *services.DiscoveryService
	if k8sClient != nil && repo != nil {
		discoverer, err := discovery.New(kubeconfig)
		if err != nil {
			slog.Warn("K8s discoverer unavailable", "err", err)
		} else {
			discoverySvc = services.NewDiscoveryService(discoverer, advisor, repo, discoveryInterval)
			go discoverySvc.Run(ctx)
			slog.Info("discovery service started", "interval", discoveryInterval)
		}
	}

	// ─── HTTP Server ──────────────────────────────────────────────────────────
	jwtSecret := envOrDefault("AUTH_JWT_ACCESS_SECRET", "")
	if jwtSecret == "" {
		slog.Error("AUTH_JWT_ACCESS_SECRET is required")
		os.Exit(1)
	}
	jwtAuth := authMiddleware.NewJWTAuth(jwtSecret)

	router := httphandler.NewRouter(advisorSvc, discoverySvc, jwtAuth)
	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 120 * time.Second,
	}

	go func() {
		slog.Info("app-advisor-srv listening", "port", port, "tenant", tenantID)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func parseDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 10 * time.Minute
	}
	return d
}
