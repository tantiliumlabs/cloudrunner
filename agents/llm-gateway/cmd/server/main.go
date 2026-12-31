// The LLM gateway is the one way the platform calls a language model. It
// holds the provider keys, maps aliases (fast, standard, deep, embed,
// rerank) to models with fallback, refuses tenants over their monthly cap, rate-limits
// tokens per tenant, trips a breaker on a failing provider, and meters and
// traces every call. It speaks the Anthropic Messages, OpenAI Chat
// Completions and Embeddings, and Cohere-style rerank formats, so any SDK
// works by changing its base URL.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/aicredential"
	httpapi "github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/http"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/kube"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/provider"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/ratelimit"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/adapters/telemetry"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	log := newLogger()
	defer func() { _ = log.Sync() }()
	fatal := func(msg string, err error) { log.Fatal(msg, zap.Error(err)) }

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.Setup(ctx, version)
	if err != nil {
		fatal("tracing", err)
	}
	metrics := telemetry.NewMetrics(prometheus.DefaultRegisterer)

	routes, err := application.RoutesFromEnv(os.Getenv)
	if err != nil {
		fatal("model aliases", err)
	}
	for _, a := range routes.List() {
		log.Info("alias", zap.String("alias", a.Name), zap.Strings("models", a.Models))
	}
	localServers, err := application.LocalServersFromEnv(os.Getenv)
	if err != nil {
		fatal("local servers", err)
	}
	if err := routes.CheckLocal(localServers); err != nil {
		fatal("routes", err)
	}
	prices, err := application.ParsePrices(os.Getenv("LLM_PRICES"))
	if err != nil {
		fatal("prices", err)
	}
	rates, err := application.ParseRates(os.Getenv("LLM_RATE_LIMITS"))
	if err != nil {
		fatal("rate limits", err)
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}
	store := postgres.Open(dsn)
	defer func() { _ = store.Close() }()
	// The database may come up after us: keep trying rather than crash-loop.
	for {
		mctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := store.Migrate(mctx)
		cancel()
		if err == nil {
			break
		}
		log.Warn("database not ready; retrying", zap.Error(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}

	creds := aicredential.New(strings.TrimSpace(os.Getenv("AUTH_SERVICE_BASE_URL")), strings.TrimSpace(os.Getenv("AI_CREDENTIAL_INTERNAL_API_KEY")))
	if !creds.Configured() {
		log.Warn("AUTH_SERVICE_BASE_URL/AI_CREDENTIAL_INTERNAL_API_KEY not set: Anthropic calls use ANTHROPIC_API_KEY for every tenant")
	}
	envKeys := map[string]string{
		"anthropic": strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")),
		"openai":    strings.TrimSpace(os.Getenv("OPENAI_API_KEY")),
	}
	localBase := map[string]string{}
	for _, s := range localServers {
		envKeys[s.Provider] = s.Key
		localBase[s.Provider] = s.BaseURL
		log.Info("local server", zap.String("provider", s.Provider), zap.String("base_url", s.BaseURL))
	}
	keys := application.NewKeys(creds, envKeys)

	limits := application.NewLimits(store, envFloat("LLM_TENANT_MONTHLY_BUDGET_USD", "AGENT_MONTHLY_BUDGET_USD"),
		envFloat("LLM_PLATFORM_MONTHLY_BUDGET_USD", "AGENT_PLATFORM_MONTHLY_BUDGET_USD"))

	var limiter ports.RateLimiter
	ready := store.Ping
	if url := os.Getenv("REDIS_URL"); url != "" {
		rl, err := ratelimit.NewRedis(url)
		if err != nil {
			fatal("REDIS_URL", err)
		}
		defer func() { _ = rl.Close() }()
		limiter = rl
		log.Info("rate limits in Redis")
	} else {
		limiter = ratelimit.NewMemory()
		log.Warn("REDIS_URL not set: rate limits are per replica")
	}

	gw := &application.Gateway{
		Routes:   routes,
		Keys:     keys,
		Budget:   application.NewBudget(store, limits, metrics),
		Rates:    rates,
		Limiter:  limiter,
		Breakers: application.NewBreakers(envInt("LLM_BREAKER_THRESHOLD", 5), time.Duration(envInt("LLM_BREAKER_COOLDOWN_SECONDS", 30))*time.Second, metrics),
		Prices:   prices,
		Usage:    store,
		Capture:  application.NewCapture(store, os.Getenv("LLM_CAPTURE_AGENTS")),
		Obs:      metrics,
	}
	if creds.Configured() {
		gw.Creds = creds
	}
	if gw.Capture != nil {
		go purgeCaptures(ctx, log, store, envInt("LLM_CAPTURE_RETENTION_DAYS", 7))
		log.Warn("prompt and completion capture is ON", zap.String("agents", os.Getenv("LLM_CAPTURE_AGENTS")))
	}

	up := provider.New(provider.Config{
		AnthropicBaseURL: os.Getenv("ANTHROPIC_BASE_URL"),
		OpenAIBaseURL:    os.Getenv("OPENAI_BASE_URL"),
		Local:            localBase,
	}, nil)

	srv := &http.Server{
		Addr: ":" + envOr("PORT", "8119"),
		Handler: httpapi.Router(httpapi.Deps{
			Gateway:    gw,
			Upstream:   up,
			Auth:       callers(log),
			Trace:      telemetry.Span,
			Middleware: []func(http.Handler) http.Handler{telemetry.Extract},
			Ready:      ready,
			Log:        log,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		// Streams of long answers run for minutes.
		WriteTimeout: 15 * time.Minute,
		IdleTimeout:  120 * time.Second,
	}
	go func() {
		log.Info("llm-gateway listening", zap.String("addr", srv.Addr), zap.String("version", version))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("server", zap.Error(err))
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	// Let streams in flight finish; the pod's grace period must allow this.
	sctx, cancel := context.WithTimeout(context.Background(), time.Duration(envInt("SHUTDOWN_GRACE_SECONDS", 120))*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	_ = shutdownTracing(sctx)
}

// callers checks every /v1 call. LLM_GATEWAY_CALLERS lists the allowed
// service accounts as namespace/name, comma-separated. Outside a cluster
// nobody may call, unless LLM_GATEWAY_AUTH=disabled in development.
func callers(log *zap.Logger) ports.Authenticator {
	allowed := strings.Split(envOr("LLM_GATEWAY_CALLERS", "kubeopera-core/agent-runtime"), ",")
	if os.Getenv("LLM_GATEWAY_AUTH") == "disabled" && os.Getenv("ENVIRONMENT") == "development" {
		log.Warn("caller authentication is DISABLED (development only)")
		return anyCaller{}
	}
	c, err := kube.InCluster(kube.Config{Audience: envOr("LLM_GATEWAY_AUDIENCE", "llm-gateway"), Allowed: allowed})
	if err != nil {
		log.Warn("no caller can be authenticated", zap.Error(err))
		return noCallers{}
	}
	log.Info("callers", zap.Strings("allowed", allowed))
	return c
}

type noCallers struct{}

func (noCallers) Authenticate(context.Context, string) (string, error) {
	return "", kube.ErrUnauthorized
}

type anyCaller struct{}

func (anyCaller) Authenticate(context.Context, string) (string, error) { return "local/dev", nil }

func purgeCaptures(ctx context.Context, log *zap.Logger, store ports.CaptureStore, days int) {
	if days <= 0 {
		days = 7
	}
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		n, err := store.PurgeCaptures(ctx, time.Now().Add(-time.Duration(days)*24*time.Hour))
		if err != nil {
			log.Warn("purge captures", zap.Error(err))
		} else if n > 0 {
			log.Info("purged captures", zap.Int64("rows", n))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func newLogger() *zap.Logger {
	cfg := zap.NewProductionConfig()
	if os.Getenv("ENVIRONMENT") == "development" {
		cfg = zap.NewDevelopmentConfig()
	}
	if lvl := os.Getenv("LOG_LEVEL"); lvl != "" {
		_ = cfg.Level.UnmarshalText([]byte(lvl))
	}
	log, err := cfg.Build()
	if err != nil {
		panic(err)
	}
	// pkg/llm and the application layer log with slog; send it to stderr
	// as JSON alongside zap.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	return log
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envFloat reads the first of keys that is set.
func envFloat(keys ...string) float64 {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err == nil && f >= 0 {
				return f
			}
		}
	}
	return 0
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil {
		return v
	}
	return def
}
