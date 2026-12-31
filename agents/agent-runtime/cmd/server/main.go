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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/agents"
	aiRunner "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/runner"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/aicredential"
	httpHandler "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	mcpAdapter "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/mcp"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/queue"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/telemetry"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/tenants"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/gate"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/policy"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

const dbSchema = "agents"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	evalResults := scriptedEvals(ctx)

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		slog.Error("DATABASE_URL is required")
		os.Exit(1)
	}
	dbURL = ensureSearchPath(dbURL, dbSchema)

	// One pgx pool serves bun (through database/sql), the migrations and the
	// durable run queue.
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		slog.Error("invalid DATABASE_URL", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer func() { _ = sqlDB.Close() }()

	if err := waitPostgres(ctx, sqlDB); err != nil {
		slog.Error("postgres not ready", "err", err)
		os.Exit(1)
	}

	db := bun.NewDB(sqlDB, pgdialect.New())
	if err := runMigrations(sqlDB, dbSchema); err != nil {
		slog.Error("migrations failed", "err", err)
		os.Exit(1)
	}
	if err := queue.Migrate(ctx, pool, dbSchema); err != nil {
		slog.Error("run queue migrations failed", "err", err)
		os.Exit(1)
	}

	// Traces go to OTEL_EXPORTER_OTLP_ENDPOINT (e.g. Jaeger's OTLP port) when
	// it is set; otherwise tracing is off.
	shutdownTracing, err := telemetry.Setup(ctx, version())
	if err != nil {
		slog.Error("init tracing", "err", err)
		os.Exit(1)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracing(sctx)
	}()
	if telemetry.Enabled(os.Getenv) {
		slog.Info("tracing enabled")
	}

	repo := pgRepo.NewRunRepository(db)
	usageRepo := pgRepo.NewUsageRepository(db)
	runManager := aiRunner.NewRunManager()

	// Every model call goes through llm-gateway (LLM_GATEWAY_URL): it maps
	// the tiers to models, holds the provider keys (the tenant's own or the
	// platform's), meters usage and enforces the monthly caps.
	gw := llm.GatewayFromEnv(os.Getenv)
	if gw == nil {
		slog.Error("LLM_GATEWAY_URL is not set: agent-runtime calls models only through llm-gateway")
		os.Exit(1)
	}
	gateway := llm.NewGatewayRouter(userFacing{gw.WithLabels(gatewayLabels)})
	slog.Info("model calls go through llm-gateway", "url", os.Getenv("LLM_GATEWAY_URL"))
	// auth-service's per-tenant quota for usage reported by the web app's
	// support chat (POST /internal/v1/usage), until that chat moves to the
	// gateway too.
	aiCredClient := aicredential.New(
		strings.TrimSpace(os.Getenv("AUTH_SERVICE_BASE_URL")),
		strings.TrimSpace(os.Getenv("AI_CREDENTIAL_INTERNAL_API_KEY")),
	)
	if !aiCredClient.Configured() {
		slog.Warn("AUTH_SERVICE_BASE_URL/AI_CREDENTIAL_INTERNAL_API_KEY not set — AI run features will fail if invoked, but the service will still start")
	}

	// The gateway meters and caps model calls. These serve the usage that
	// other callers still report here, the spend console and its caps.
	prices, err := usage.ParsePrices(os.Getenv("LLM_PRICES"))
	if err != nil {
		slog.Error("invalid LLM_PRICES", "err", err)
		os.Exit(1)
	}
	// Caps: staff settings in agents.spend_limits (Symphony), falling back
	// to these env values.
	spendLimitRepo := pgRepo.NewSpendLimitRepository(db)
	limits := usage.NewLimits(spendLimitRepo,
		envFloat("AGENT_MONTHLY_BUDGET_USD"),
		envFloat("AGENT_PLATFORM_MONTHLY_BUDGET_USD"))
	meter := usage.NewMeter(usageRepo, prices, aiCredClient)
	budget := usage.NewBudget(usageRepo, limits.EnvTenant, limits.EnvPlatform)
	budget.Limit = limits.USD
	gateway.Observe = telemetry.ObserveModel
	slog.Info("ai spend caps (env defaults)", "per_tenant_usd", limits.EnvTenant, "platform_usd", limits.EnvPlatform)
	urls := tools.NewServiceURLs()

	// The policy gate (AG-4) decides every agent tool call. The policy is code:
	// AGENT_POLICY_FILE names a JSON document (a GitOps-managed ConfigMap);
	// without it the embedded default applies, where every change needs a
	// person's approval. Each agent's autonomy comes from its agent.yaml unless
	// the policy document sets it.
	agentPolicy := policy.Default()
	if path := strings.TrimSpace(os.Getenv("AGENT_POLICY_FILE")); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			slog.Error("read AGENT_POLICY_FILE", "path", path, "err", err)
			os.Exit(1)
		}
		if agentPolicy, err = policy.Parse(raw); err != nil {
			slog.Error("invalid agent policy", "path", path, "err", err)
			os.Exit(1)
		}
		slog.Info("agent policy loaded", "path", path, "rules", len(agentPolicy.Rules))
	}
	agentPolicy = agents.Policy(agentPolicy)
	if os.Getenv("AGENT_WRITE_TOOLS") != "" {
		slog.Warn("AGENT_WRITE_TOOLS is no longer used: the agent policy and approvals decide what agents may change")
	}
	builtinTools, err := tools.BuildAllTools(urls)
	if err != nil {
		slog.Error("build tool catalogue", "err", err)
		os.Exit(1)
	}
	// MCP_SERVERS attaches external MCP servers (name=url, comma-separated);
	// their read-only tools join the catalogue for platform runs. Tenant runs
	// and tenant chat never see them.
	mcpServers, err := mcpAdapter.ParseServers(os.Getenv)
	if err != nil {
		slog.Error("MCP_SERVERS", "err", err)
		os.Exit(1)
	}
	externalTools, remotes := mcpAdapter.LoadAll(ctx, mcpServers)
	defer func() {
		for _, r := range remotes {
			_ = r.Close()
		}
	}()
	// External tools join read-only for now; approval-gated external tools
	// come with bring-your-own MCP (AG-10).
	catalogue := append([]llm.Tool(nil), builtinTools...)
	for _, t := range externalTools {
		if t.Effect() == llm.EffectReadOnly {
			catalogue = append(catalogue, t)
		}
	}
	approvalGate := gate.New(agentPolicy, pgRepo.NewApprovalRepository(db), builtinTools, tools.Planners(urls))
	streamingRunner := aiRunner.NewStreamingRunnerWithTools(gateway, catalogue, repo, approvalGate)
	streamingRunner.SetLimits(usageRepo, int64(envFloatDefault("AGENT_CONTEXT_WINDOW", aiRunner.DefaultContextWindow)))
	publishToRegistry(ctx, evalResults, gw, prices, builtinTools)

	// Runs execute from a durable queue in Postgres: stored and queued in one
	// transaction, retried after transient failures, and picked up by another
	// replica if this one dies.
	svc := services.NewRunService(repo, streamingRunner, runManager, services.WithUsage(usageRepo))
	runQueue, err := queue.New(pool, db, svc, queue.Config{
		Schema:     dbSchema,
		Workers:    envInt("AGENT_RUN_WORKERS", 4),
		RunTimeout: envDuration("AGENT_RUN_TIMEOUT", 20*time.Minute),
	})
	if err != nil {
		slog.Error("init run queue", "err", err)
		os.Exit(1)
	}
	svc.SetQueue(runQueue)
	// Not ctx: cancelling River's start context stops it hard, cancelling
	// running runs. Shutdown below drains them first.
	if err := runQueue.Start(context.WithoutCancel(ctx)); err != nil {
		slog.Error("start run queue", "err", err)
		os.Exit(1)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8097"
	}

	metrics := httpmetrics.New()

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Content-Type", "X-API-Key", "Authorization"},
	}))
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	jwtSecret := strings.TrimSpace(os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if jwtSecret == "" {
		slog.Error("AUTH_JWT_ACCESS_SECRET is required")
		os.Exit(1)
	}
	jwtAuth := authMiddleware.NewJWTAuth(jwtSecret)

	tenantsClient := tenants.New(
		strings.TrimSpace(os.Getenv("AUTH_SERVICE_BASE_URL")),
		strings.TrimSpace(os.Getenv("KUBEOPERA_API_BASE_URL")),
	)
	if !tenantsClient.Configured() {
		slog.Warn("tenant lookup not configured, customer-triggered runs will be rejected")
	}

	h := httpHandler.New(svc, tenantsClient, streamingRunner, approvalGate)
	h.SetUsage(usageRepo, limits)
	h.SetSpendLimits(spendLimitRepo, limits)
	// Other services meter their model calls here (AI_USAGE_* on their side).
	if key := strings.TrimSpace(os.Getenv("AI_USAGE_INTERNAL_KEY")); key != "" {
		h.SetInternalUsage(key, meter, budget)
		slog.Info("internal usage metering enabled")

		// AG-9: anomaly-detector hands each anomaly over for an automatic
		// run (same internal key). kubeopera-api says which tenant owns the
		// anomaly's namespace; without it only platform namespaces are run.
		owners := tenants.NewOwners(
			strings.TrimSpace(os.Getenv("KUBEOPERA_API_BASE_URL")),
			strings.TrimSpace(os.Getenv("KUBEOPERA_INTERNAL_API_KEY")),
		)
		var ownerLookup ports.NamespaceOwners = unknownOwners{}
		if owners.Configured() {
			ownerLookup = owners
		} else {
			slog.Warn("KUBEOPERA_INTERNAL_API_KEY not set: anomalies in tenant namespaces will not start runs")
		}
		h.SetAnomalies(services.NewAnomalyTrigger(svc, ownerLookup, strings.ToLower(os.Getenv("AGENT_ANOMALY_MIN_SEVERITY"))))
		slog.Info("anomaly-triggered runs enabled")
	}
	httpHandler.RegisterRoutes(r, h, jwtAuth)

	// The read-only platform tool catalogue over MCP (streamable HTTP), for
	// platform staff and their assistants. Tenant access comes with the
	// tenant MCP endpoint (AG-10).
	r.Group(func(r chi.Router) {
		r.Use(authMiddleware.RequireAuth(jwtAuth))
		r.Use(authMiddleware.RequireNonCustomer)
		r.Handle("/mcp", mcpAdapter.Handler(mcpAdapter.NewServer("1", builtinTools)))
	})

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 0, // streaming — no write timeout
	}

	go func() {
		slog.Info("agent-runtime starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down agent-runtime")
	// Within the pod's 30 s grace period: let running runs finish for up to
	// 20 s (their live streams still served), cancel the rest (they go back to
	// pending and another replica retries them), then close HTTP.
	queueCtx, cancelQueue := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelQueue()
	runQueue.Stop(queueCtx)
	shutCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

// envFloatDefault reads a positive number, or def when unset or invalid.
func envFloatDefault(key string, def float64) float64 {
	if v := envFloat(key); v > 0 {
		return v
	}
	return def
}

func envFloat(key string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(key)), 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil && v > 0 {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(strings.TrimSpace(os.Getenv(key))); err == nil && v > 0 {
		return v
	}
	return def
}

// version is the image's commit when the build stamps one.
func version() string {
	if v := os.Getenv("APP_VERSION"); v != "" {
		return v
	}
	return "dev"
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

// unknownOwners is used when kubeopera-api can't be asked: vCluster
// namespaces are treated as unknown (no run), everything else as platform.
type unknownOwners struct{}

func (unknownOwners) TenantFor(_ context.Context, namespace string) (string, error) {
	if strings.HasPrefix(namespace, "vcluster-") {
		return "", domain.ErrOwnerUnknown
	}
	return "", nil
}
