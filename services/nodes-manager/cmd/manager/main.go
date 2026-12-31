package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"go.uber.org/zap"
	"k8s.io/client-go/kubernetes"

	k8sadapter "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapter/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/httpmetrics"
	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/nodes"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/messaging/rabbitmq"
	awsnodegroups "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/nodegroups/aws"
	azurenodegroups "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/nodegroups/azure"
	gcpnodegroups "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/nodegroups/gcp"
	awsprices "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/prices/aws"
	azureprices "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/prices/azure"
	gcpprices "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/prices/gcp"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/config"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/leader"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/usecase"
)

func main() {
	configPath := flag.String("config", "./config/config.yaml", "Path to configuration file")
	flag.Parse()

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load configuration: %v\n", err)
		os.Exit(1)
	}

	// Zap logger
	var zapLogger *zap.Logger
	if cfg.App.Environment == "production" {
		zapLogger, _ = zap.NewProduction()
	} else {
		zapLogger, _ = zap.NewDevelopment()
	}
	defer func() {
		_ = zapLogger.Sync()
	}()
	appLogger := logger.NewLogger(cfg.Logging.Level, cfg.Logging.Format)

	zapLogger.Info("Starting nodes-manager",
		zap.String("version", cfg.App.Version),
		zap.String("env", cfg.App.Environment),
		zap.Int("port", cfg.App.Port),
	)

	// Database
	dsn := buildDSN(cfg)
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	db := bun.NewDB(sqldb, pgdialect.New())
	defer func() { _ = db.Close() }()

	// The database is not a startup requirement. The auto-uncordon
	// reconciler only needs the Kubernetes API, and it is most needed exactly
	// when Postgres is down: on 2026-11-02 a cordoned spot worker held the
	// only workload=database node, Postgres could not reschedule, and this
	// service crash-looped on its migration instead of uncordoning the node.
	// Migrations retry in the background; until they succeed the cycle skips
	// the node sync and history writes, and the read API returns errors.
	var dbReady atomic.Bool
	if err := runMigrations(sqldb); err != nil {
		zapLogger.Warn("database unavailable, starting without it (node sync and history paused)", zap.Error(err))
		go func() {
			for {
				time.Sleep(dbRetryInterval)
				if err := runMigrations(sqldb); err != nil {
					zapLogger.Warn("database still unavailable", zap.Error(err))
					continue
				}
				dbReady.Store(true)
				zapLogger.Info("database available, node sync and history resumed")
				return
			}
		}()
	} else {
		dbReady.Store(true)
	}

	// Repositories
	nodeRepo := postgres.NewNodeRepository(db)
	eventRepo := postgres.NewScalingEventRepository(db)
	decisionRepo := postgres.NewSchedulingDecisionRepository(db)

	// Kubernetes adapters (optional)
	var nodeAdapter *k8sadapter.NodeAdapter
	k8sClient, err := k8sadapter.NewClient(cfg.Kubernetes.KubeconfigPath, appLogger)
	if err != nil {
		zapLogger.Warn("Kubernetes client unavailable — node sync disabled", zap.Error(err))
	} else {
		nodeAdapter = k8sadapter.NewNodeAdapter(k8sClient, appLogger)
	}

	// RabbitMQ publisher (optional)
	var mqPublisher *rabbitmq.Publisher
	if amqpURL := os.Getenv("RABBITMQ_URL"); amqpURL != "" {
		mqPublisher, err = rabbitmq.NewPublisher(amqpURL)
		if err != nil {
			// mqPublisher is still usable: the next publish connects.
			zapLogger.Warn("RabbitMQ not reachable yet; the next event publish retries", zap.Error(err))
		} else {
			zapLogger.Info("RabbitMQ publisher connected")
		}
		defer mqPublisher.Close()
	}

	// nodes-manager doesn't scale nodes itself: the cluster autoscaler
	// does (Karpenter later). The optimizer and scale-up use cases in
	// internal/usecase are not wired.

	var reconcileCordonUC *usecase.ReconcileCordonUseCase
	if cfg.Cluster.AutoUncordonEnabled && nodeAdapter != nil {
		gracePeriod := time.Duration(cfg.Cluster.AutoUncordonGracePeriodMinutes) * time.Minute
		reconcileCordonUC = usecase.NewReconcileCordonUseCase(nodeAdapter, eventRepo, mqPublisher, gracePeriod, zapLogger).
			WithEventsEnabled(dbReady.Load)
		zapLogger.Info("auto-uncordon reconciler enabled", zap.Duration("grace_period", gracePeriod))
	}

	// Context + graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	elector := electLeader(ctx, k8sClient, zapLogger)

	// HTTP server
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(clientIP)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))

	metrics := httpmetrics.New()
	r.Use(httpmetrics.Middleware(metrics))
	r.Handle("/metrics", httpmetrics.Handler())

	jwtSecret := os.Getenv("AUTH_JWT_ACCESS_SECRET")
	if jwtSecret == "" {
		zapLogger.Fatal("AUTH_JWT_ACCESS_SECRET is required")
	}
	jwtAuth := authMiddleware.NewJWTAuth(jwtSecret)

	h := handler.NewHandler(nodeRepo, eventRepo, decisionRepo, zapLogger)
	if k8sClient != nil {
		if nm := buildNodeManagement(k8sClient, db, dbReady.Load, cfg.CloudAWS.Region, elector, zapLogger); nm != nil {
			h.WithNodeManagement(nm)
		}
	}
	h.RegisterRoutes(r, jwtAuth)

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%d", cfg.App.Port),
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigChan
		zapLogger.Info("Shutdown signal received", zap.String("signal", sig.String()))
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(),
			time.Duration(cfg.App.GracefulTimeout)*time.Second)
		defer shutCancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			zapLogger.Warn("server shutdown error", zap.Error(err))
		}
	}()

	// Management cycle goroutine
	ticker := time.NewTicker(time.Duration(cfg.Cluster.ScanIntervalSeconds) * time.Second)
	defer ticker.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !elector.Leading() {
					continue
				}
				runManagementCycle(ctx, cfg, dbReady.Load(), nodeRepo, nodeAdapter, mqPublisher, reconcileCordonUC, zapLogger)
			}
		}
	}()

	zapLogger.Info("nodes-manager ready",
		zap.Int("port", cfg.App.Port),
		zap.Int("scan_interval_secs", cfg.Cluster.ScanIntervalSeconds),
		zap.Bool("auto_uncordon", reconcileCordonUC != nil),
	)

	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		zapLogger.Fatal("HTTP server error", zap.Error(err))
	}
	zapLogger.Info("nodes-manager stopped")
}

// dbRetryInterval is how often a database that was down at startup is retried.
const dbRetryInterval = 15 * time.Second

func runManagementCycle(
	ctx context.Context,
	cfg *config.Config,
	dbReady bool,
	nodeRepo *postgres.NodeRepository,
	nodeAdapter *k8sadapter.NodeAdapter,
	mqPublisher *rabbitmq.Publisher,
	reconcileCordonUC *usecase.ReconcileCordonUseCase,
	log *zap.Logger,
) {
	log.Debug("Management cycle start")

	// Sync nodes from Kubernetes into DB
	if nodeAdapter != nil {
		k8sNodes, err := nodeAdapter.GetAllNodes(ctx)
		if err != nil {
			log.Warn("K8s node sync failed", zap.Error(err))
		} else {
			if !dbReady {
				log.Debug("Node DB save skipped, database unavailable")
			} else if err := nodeRepo.SaveAll(ctx, k8sNodes); err != nil {
				log.Warn("Node DB save failed", zap.Error(err))
			} else {
				log.Debug("Node sync complete", zap.Int("count", len(k8sNodes)))
			}

			if reconcileCordonUC != nil {
				reconcileCordonUC.Execute(ctx, cfg.Cluster.Name, k8sNodes)
			}
		}
	}

	// Publish heartbeat event if RabbitMQ connected
	if mqPublisher != nil && dbReady {
		nodes, _ := nodeRepo.GetAll(ctx)
		readyCount := 0
		for _, n := range nodes {
			if n.State == entity.NodeStateReady {
				readyCount++
			}
		}
		evt := rabbitmq.ScalingEventMessage{
			ClusterID:  cfg.Cluster.Name,
			EventType:  "HEARTBEAT",
			Status:     "completed",
			Reason:     "periodic scan",
			NodesAdded: readyCount,
			OccurredAt: time.Now(),
		}
		if err := mqPublisher.PublishScalingEvent(ctx, evt); err != nil {
			log.Warn("Failed to publish heartbeat", zap.Error(err))
		}
	}
}

func buildDSN(cfg *config.Config) string {
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		return dsn
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=%s",
		cfg.Database.Username,
		cfg.Database.Password,
		cfg.Database.Host,
		cfg.Database.Port,
		cfg.Database.Database,
		cfg.Database.SSLMode,
	)
}

func runMigrations(sqldb *sql.DB) error {
	if _, err := sqldb.Exec("CREATE SCHEMA IF NOT EXISTS nodes;"); err != nil {
		return fmt.Errorf("create schema nodes: %w", err)
	}

	// Explicitly schema-qualified so goose's own bookkeeping table can
	// never be resolved against a same-named table sitting in a *later*
	// schema on the search path -- the same real bug already hit live in
	// kubeopera-api/auth-service (a stray public.goose_db_version from
	// another service silently swallowing every migration). Applied here
	// from the start rather than waiting to hit it a third time.
	goose.SetTableName("nodes.goose_db_version")

	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.Up(sqldb, "migrations")
}

// buildNodeManagement wires the super admin node routes: the cluster
// registry (host plus clusters registered in kubeopera-api), node group
// providers per cloud, the drain service and the action log.
func buildNodeManagement(k8sClient *k8sadapter.Client, db *bun.DB, dbReady func() bool, awsRegion string, elector *leader.Elector, log *zap.Logger) *handler.NodeManagement {
	reg, err := clusters.NewRegistry(k8sClient.RESTConfig(),
		os.Getenv("KUBEOPERA_API_BASE_URL"), os.Getenv("KUBEOPERA_API_INTERNAL_KEY"),
		envOr("CLUSTER_SECRETS_NAMESPACE", "kubeopera-system"), log)
	if err != nil {
		log.Warn("cluster registry unavailable; node management disabled", zap.Error(err))
		return nil
	}
	refreshCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	if err := reg.Refresh(refreshCtx); err != nil {
		log.Warn("cluster registry: first refresh failed (host cluster still served)", zap.Error(err))
	}
	cancel()

	// AWS_REGION wins over the config file, whose default is us-east-1.
	if v := os.Getenv("AWS_REGION"); v != "" {
		awsRegion = v
	}
	actions := postgres.NewNodeActionRepository(db, dbReady)
	groups := usecase.NewNodeGroupService([]port.NodeGroupProvider{
		awsnodegroups.New(awsRegion),
		gcpnodegroups.New(os.Getenv("GCP_PROJECT_ID")),
		azurenodegroups.New(os.Getenv("AZURE_SUBSCRIPTION_ID")),
	}, envInt("NODEGROUP_MAX_CEILING", 10), actions, log)

	settings := usecase.DefaultDrainSettings()
	settings.MinSchedulable = envInt("DRAIN_MIN_SCHEDULABLE", settings.MinSchedulable)
	settings.MaxPerHour = envInt("DRAIN_MAX_PER_HOUR", settings.MaxPerHour)
	self := usecase.SelfPod{Node: os.Getenv("NODE_NAME"), Namespace: os.Getenv("POD_NAMESPACE"), Name: os.Getenv("POD_NAME")}
	drains := usecase.NewDrainService(settings, groups, actions, log).
		WithStore(postgres.NewNodeDrainRepository(db, dbReady)).
		WithSelf(self)

	autopilot := startAutopilot(reg, groups, actions, self, elector, log)
	go endExpiredHolds(reg, elector, log)
	// Close drains a restart cut off, once the database is reachable.
	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err := drains.Recover(ctx)
			cancel()
			if err == nil {
				return
			}
			log.Debug("drain recovery waiting for the database", zap.Error(err))
			time.Sleep(dbRetryInterval)
		}
	}()

	log.Info("node management enabled",
		zap.Int("clusters", len(reg.List())), zap.String("aws_region", awsRegion),
		zap.Int("nodegroup_ceiling", groups.Ceiling()))
	return &handler.NodeManagement{
		Clusters: reg, Groups: groups, Drains: drains, Actions: actions, Autopilot: autopilot, Prices: prices(log),
		HostClusterTag: os.Getenv("NODEGROUP_CLUSTER_TAG"),
	}
}

// endExpiredHolds lets the Cluster Autoscaler remove nodes again once a
// hold (PUT /capacity/.../holds) has run out. Karpenter's holds end by
// themselves; the autoscaler's annotation doesn't.
func endExpiredHolds(reg *clusters.Registry, elector *leader.Elector, log *zap.Logger) {
	for range time.Tick(5 * time.Minute) {
		if !elector.Leading() {
			continue
		}
		for _, c := range reg.List() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			released, err := nodes.NewInspector(c.Kube, c.Metrics).ReleaseExpiredHolds(ctx, time.Now())
			cancel()
			if err != nil {
				log.Debug("ending expired holds failed", zap.String("cluster", c.ID), zap.Error(err))
			} else if released {
				log.Info("expired scale-down hold ended", zap.String("cluster", c.ID))
			}
		}
	}
}

// startAutopilot runs NotReady evacuation, node repair and memory-pressure
// relief on the host cluster every AUTOPILOT_INTERVAL (default 30s).
// AUTOPILOT_ENABLED=false turns all off; AUTOPILOT_EVACUATE_ENABLED /
// AUTOPILOT_REPAIR_ENABLED / AUTOPILOT_RELIEF_ENABLED turn off one.
// Returns nil when it is off.
func startAutopilot(reg *clusters.Registry, groups *usecase.NodeGroupService, actions port.ActionLog, self usecase.SelfPod, elector *leader.Elector, log *zap.Logger) *usecase.Autopilot {
	if !envBool("AUTOPILOT_ENABLED", true) {
		log.Info("autopilot disabled (AUTOPILOT_ENABLED=false)")
		return nil
	}
	s := usecase.DefaultAutopilotSettings()
	s.EvacuateEnabled = envBool("AUTOPILOT_EVACUATE_ENABLED", s.EvacuateEnabled)
	s.EvacuateAfter = envDuration("AUTOPILOT_EVACUATE_AFTER", s.EvacuateAfter)
	s.RepairEnabled = envBool("AUTOPILOT_REPAIR_ENABLED", s.RepairEnabled)
	s.RepairAfter = envDuration("AUTOPILOT_REPAIR_AFTER", s.RepairAfter)
	s.RepairEvery = envDuration("AUTOPILOT_REPAIR_EVERY", s.RepairEvery)
	s.ReliefEnabled = envBool("AUTOPILOT_RELIEF_ENABLED", s.ReliefEnabled)
	s.MemoryHigh = envFloat("AUTOPILOT_MEMORY_HIGH", s.MemoryHigh)
	s.MemoryTarget = envFloat("AUTOPILOT_MEMORY_TARGET", s.MemoryTarget)
	s.MemoryLow = envFloat("AUTOPILOT_MEMORY_LOW", s.MemoryLow)
	s.EvictionsPerNode = envInt("AUTOPILOT_EVICTIONS_PER_NODE", s.EvictionsPerNode)
	s.DeferToKarpenter = envBool("AUTOPILOT_DEFER_TO_KARPENTER", s.DeferToKarpenter)
	ap := usecase.NewAutopilot(s, groups, actions, self, log)
	interval := envDuration("AUTOPILOT_INTERVAL", 30*time.Second)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for range t.C {
			if !elector.Leading() {
				continue
			}
			c, ok := reg.Get("host")
			if !ok {
				continue
			}
			name := c.Name
			if tag := os.Getenv("NODEGROUP_CLUSTER_TAG"); tag != "" {
				name = tag
			}
			ac := usecase.AutopilotCluster{
				ID:    c.ID,
				Scope: port.ClusterScope{ClusterID: c.ID, ClusterName: name, Provider: c.Provider, Region: c.Region},
				Ops:   nodes.NewInspector(c.Kube, c.Metrics),
			}
			if c.Karpenter != nil {
				ac.Karpenter = c.Karpenter
			}
			ctx, cancel := context.WithTimeout(context.Background(), interval)
			ap.Tick(ctx, ac)
			cancel()
		}
	}()
	log.Info("autopilot enabled",
		zap.Bool("evacuate", s.EvacuateEnabled), zap.Duration("evacuate_after", s.EvacuateAfter),
		zap.Bool("repair", s.RepairEnabled), zap.Duration("repair_after", s.RepairAfter), zap.Bool("defer_to_karpenter", s.DeferToKarpenter),
		zap.Bool("relief", s.ReliefEnabled), zap.Float64("memory_high", s.MemoryHigh), zap.Duration("interval", interval))
	return ap
}

// electLeader returns the elector the background loops ask before each pass.
// LEADER_ELECTION=true turns election on; it needs access to Leases in this
// namespace. Off by default, for one replica.
//
// Running two replicas also needs drains that know which replica runs them:
// today a starting replica marks every running drain interrupted.
func electLeader(ctx context.Context, k8sClient *k8sadapter.Client, log *zap.Logger) *leader.Elector {
	if !envBool("LEADER_ELECTION", false) {
		return leader.Always()
	}
	ns, id := os.Getenv("POD_NAMESPACE"), os.Getenv("POD_NAME")
	if k8sClient == nil || ns == "" || id == "" {
		log.Fatal("LEADER_ELECTION=true needs Kubernetes access, POD_NAMESPACE and POD_NAME")
	}
	kube, err := kubernetes.NewForConfig(k8sClient.RESTConfig())
	if err != nil {
		log.Fatal("leader election: Kubernetes client", zap.Error(err))
	}
	return leader.Start(ctx, kube, leader.Config{Namespace: ns, Name: "nodes-manager", Identity: id}, log)
}

func envBool(key string, def bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

func envFloat(key string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(key), 64); err == nil {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

// prices looks node prices up in each cloud's public price list, unless
// NODE_PRICES is false.
func prices(log *zap.Logger) *usecase.Prices {
	if on, err := strconv.ParseBool(envOr("NODE_PRICES", "true")); err == nil && !on {
		log.Info("node prices off")
		return nil
	}
	return usecase.NewPrices(awsprices.New(), azureprices.New(), gcpprices.New())
}
