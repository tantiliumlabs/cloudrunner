// The Agent Registry catalogues every agent, MCP server and model the
// platform's AI layer uses. Runtimes publish to it on release; the web app,
// the docs and the gateways read from it. Published agent versions never
// change.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap"

	httpapi "github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/http"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/kube"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/ports"
)

func main() {
	log := newLogger()
	defer func() { _ = log.Sync() }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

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

	srv := &http.Server{
		Addr: ":" + envOr("PORT", "8118"),
		Handler: httpapi.Router(httpapi.Deps{
			Service:    application.New(store),
			Auth:       middleware.NewJWTAuth(os.Getenv("AUTH_JWT_ACCESS_SECRET")),
			Publishers: publishers(log),
			Ready:      store.Ping,
			Log:        log,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		log.Info("agent-registry listening", zap.String("addr", srv.Addr))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("server", zap.Error(err))
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
}

// publishers checks publish calls. PUBLISHERS lists the allowed service
// accounts as namespace/name, comma-separated. Outside a cluster nobody
// may publish.
func publishers(log *zap.Logger) ports.Publishers {
	allowed := strings.Split(envOr("PUBLISHERS", "kubeopera-core/agent-runtime"), ",")
	p, err := kube.InCluster(kube.Config{Audience: envOr("PUBLISH_AUDIENCE", "agent-registry"), Allowed: allowed})
	if err != nil {
		log.Warn("publishing disabled", zap.Error(err))
		return noPublishers{}
	}
	log.Info("publishers", zap.Strings("allowed", allowed))
	return p
}

type noPublishers struct{}

func (noPublishers) Authenticate(context.Context, string) (string, error) {
	return "", kube.ErrUnauthorized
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
	return log
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
