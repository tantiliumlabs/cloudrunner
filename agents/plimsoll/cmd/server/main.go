// Plimsoll is the capacity agent: it forecasts each node pool's demand and
// plans the nodes it needs. It reads and changes clusters only through
// nodes-manager, as far as each cluster's mode allows, and records every
// decision.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"go.uber.org/zap"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/agentruntime"
	httpapi "github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/http"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/kube"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/metrics"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/nodesmanager"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/leader"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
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

	secret := os.Getenv("AUTH_JWT_ACCESS_SECRET")
	nm := nodesmanager.New(envOr("NODES_MANAGER_BASE_URL", "http://nodes-manager:8115"), secret)

	settings, elector := kubernetesParts(ctx, log)
	settings = application.WithPauses(application.WithLimits(settings, store), store)

	// Big shrinks are reviewed by an agent in agent-runtime. Without it
	// they wait for a person.
	var reviewer ports.Reviewer
	if c := agentruntime.New(os.Getenv("AGENT_RUNTIME_BASE_URL"), secret); c != nil {
		reviewer = c
	} else {
		log.Warn("AGENT_RUNTIME_BASE_URL is not set: only people review big shrinks")
	}

	observer := application.NewObserver(nm, store, settings, elector, store, reviewer, metrics.Prometheus{}, log)
	go observer.Run(ctx)

	srv := &http.Server{
		Addr: ":" + envOr("PORT", "8117"),
		Handler: httpapi.Router(httpapi.Deps{NodesManager: nm, History: store, Settings: settings,
			Reviews: store, Pauses: store, Limits: store, Explanations: store, Reviewer: reviewer,
			Auth: middleware.NewJWTAuth(secret), Ready: store.Ping, Log: log}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		log.Info("plimsoll listening", zap.String("addr", srv.Addr))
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

// kubernetesParts returns the settings reader and the leader elector. Both
// use only this cluster's in-cluster service account: Plimsoll never holds
// another cluster's kubeconfig. Outside a cluster (local runs) it uses
// default settings and always leads.
func kubernetesParts(ctx context.Context, log *zap.Logger) (ports.SettingsSource, ports.Leader) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		log.Warn("not in a cluster: default settings (Observe), and this replica leads", zap.Error(err))
		return defaultSettings{}, leader.Always()
	}
	ns := envOr("POD_NAMESPACE", "kubeopera-core")
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		log.Fatal("kubernetes client", zap.Error(err))
	}
	settings := kube.NewSettings(dyn, envOr("SETTINGS_NAMESPACE", ns))

	if on, _ := strconv.ParseBool(envOr("LEADER_ELECTION", "true")); !on {
		return settings, leader.Always()
	}
	id := os.Getenv("POD_NAME")
	if id == "" {
		log.Fatal("leader election needs POD_NAME")
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Fatal("kubernetes client", zap.Error(err))
	}
	return settings, leader.Start(ctx, clientset, leader.Config{Namespace: ns, Name: "plimsoll", Identity: id}, log)
}

type defaultSettings struct{}

func (defaultSettings) Settings(context.Context) (domain.Settings, error) {
	s := domain.DefaultSettings()
	s.ReadAt = time.Now()
	return s, nil
}

func (defaultSettings) Paused(context.Context, string) (bool, error) { return false, nil }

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
