// workflow-manager: KubeOpera's workflow-management module. It watches Argo
// Workflows on every registered cluster into Postgres (cross-cluster list,
// DAG, logs, artifacts, retry/stop/terminate/submit, live stream) and runs
// tenants' data-engineering pipelines on the host's argo-workflows-data
// controller, and their ML / LLM pipelines (GPU training, model registry,
// promotion gate, KServe canary deployments). Reached only through
// kubeopera-api.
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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/gitsource"
	httpHandler "github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/kube"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/kubeoperaapi"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/mlflow"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/notify"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/prometheus"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/s3store"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/services"
)

// dbSchema follows the other services' convention: own schema, own goose
// version table, on the shared Postgres.
const dbSchema = "workflow_manager"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	databaseURL = ensureSearchPath(databaseURL, dbSchema)
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(databaseURL)))
	defer sqlDB.Close()
	waitForDB(ctx, sqlDB)
	if err := ensureSchema(ctx, sqlDB, dbSchema); err != nil {
		log.Fatalf("ensure schema %q: %v", dbSchema, err)
	}
	if envBool("RUN_MIGRATIONS", true) {
		if err := runMigrations(ctx, sqlDB, envString("MIGRATIONS_DIR", "migrations")); err != nil {
			log.Fatalf("migrations failed: %v", err)
		}
	}
	db := bun.NewDB(sqlDB, pgdialect.New())
	repo := postgres.NewRepository(db)

	kcfg, err := kube.LoadConfig()
	if err != nil {
		log.Fatalf("kubernetes config: %v", err)
	}
	clientset, err := kubernetes.NewForConfig(kcfg)
	if err != nil {
		log.Fatalf("kubernetes client: %v", err)
	}

	argoDataServer := envString("ARGO_DATA_SERVER_URL", "http://argo-workflows-data-server.kubeopera-data-system.svc.cluster.local:2746")
	// The registry source is nil (host only) without kubeopera-api's
	// internal API configured.
	var source ports.ClusterSource
	if c := kubeoperaapi.NewClient(os.Getenv("KUBEOPERA_API_BASE_URL"), os.Getenv("KUBEOPERA_API_INTERNAL_KEY")); c != nil {
		source = c
	} else {
		logger.Warn("KUBEOPERA_API_BASE_URL/KUBEOPERA_API_INTERNAL_KEY not set -- watching the host cluster only")
	}
	registry, err := kube.NewRegistry(source, kcfg, kube.HostInfo{
		// All optional: until the host is registered in the UI it's
		// identified and described by self-inspection (see kube.Registry).
		ID:       os.Getenv("HOST_CLUSTER_ID"),
		Name:     os.Getenv("HOST_CLUSTER_NAME"),
		Provider: os.Getenv("HOST_CLUSTER_PROVIDER"),
		Region:   os.Getenv("HOST_CLUSTER_REGION"),
	}, argoDataServer, envString("CLUSTER_SECRETS_NAMESPACE", "kubeopera-system"), logger)
	if err != nil {
		log.Fatalf("cluster registry: %v", err)
	}
	if err := registry.Refresh(ctx); err != nil {
		logger.Warn("initial cluster registry refresh failed", "error", err)
	}

	dataPlane, err := kube.NewDataPlane(kcfg, argoDataServer)
	if err != nil {
		log.Fatalf("data plane: %v", err)
	}
	// store stays nil (data pipelines answer 503) unless the S3 artifact
	// bucket is configured (terraform: data-pipelines.tf).
	var store ports.ArtifactStore
	if bucket := os.Getenv("ARTIFACT_BUCKET"); bucket != "" && envBool("DATA_PIPELINES_ENABLED", true) {
		s, err := s3store.New(ctx, s3store.Config{
			Bucket:      bucket,
			Region:      os.Getenv("AWS_REGION"), // required with ARTIFACT_BUCKET
			UserPath:    envString("ARTIFACT_IAM_USER_PATH", "/kubeopera-data-tenants/"),
			UserPrefix:  envString("ARTIFACT_IAM_USER_PREFIX", "kd"),
			BoundaryARN: os.Getenv("ARTIFACT_IAM_BOUNDARY_ARN"),
		})
		if err != nil {
			log.Fatalf("artifact store: %v", err)
		}
		bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := s.Check(bctx); err != nil {
			logger.Warn("the artifact bucket isn't reachable", "bucket", bucket, "error", err)
		}
		cancel()
		store = s
	} else {
		logger.Warn("ARTIFACT_BUCKET not set -- data pipelines are disabled")
	}

	nsCfg := services.NamespaceConfig{
		QuotaCPU: quantity("DATA_NS_QUOTA_CPU", "8"), QuotaMemory: quantity("DATA_NS_QUOTA_MEMORY", "16Gi"),
		QuotaPods: quantity("DATA_NS_QUOTA_PODS", "50"),
		MaxCPU:    quantity("DATA_MAX_CPU", "4"), MaxMemory: quantity("DATA_MAX_MEMORY", "8Gi"),
		DefaultCPU: quantity("DATA_DEFAULT_CPU", "500m"), DefaultMemory: quantity("DATA_DEFAULT_MEMORY", "512Mi"),
		EgressPorts:       envInts("DATA_EGRESS_PORTS", "443"),
		EgressExceptCIDRs: envList("DATA_EGRESS_EXCEPT_CIDRS", "10.0.0.0/8,172.16.0.0/12,192.168.0.0/16"),
	}
	limits := services.Limits{MaxCPU: resource.MustParse(nsCfg.MaxCPU), MaxMemory: resource.MustParse(nsCfg.MaxMemory)}

	// ML pipelines (on the same stores and namespaces). GPU steps need
	// ML_MAX_GPU > 0 and a GPU quota; tracking needs the shared MLflow
	// server's admin login; deployment needs KServe (ML_SERVING_DOMAIN).
	mlEnabled := store != nil && envBool("ML_PIPELINES_ENABLED", true)
	nsCfg.QuotaGPU = quantity("ML_NS_QUOTA_GPU", "0")
	limits.MaxGPU = envInt("ML_MAX_GPU", 0)
	var tracking ports.Tracking
	mlflowURL := strings.TrimRight(os.Getenv("MLFLOW_URL"), "/")
	if mlEnabled && mlflowURL != "" && os.Getenv("MLFLOW_ADMIN_USERNAME") != "" {
		tracking = mlflow.New(mlflowURL, os.Getenv("MLFLOW_ADMIN_USERNAME"), os.Getenv("MLFLOW_ADMIN_PASSWORD"))
		if u, err := url.Parse(mlflowURL); err == nil {
			nsCfg.MLflowNamespace = envString("MLFLOW_NAMESPACE", "kubeopera-mlflow")
			nsCfg.MLflowPort, _ = strconv.Atoi(u.Port())
			if nsCfg.MLflowPort == 0 {
				nsCfg.MLflowPort = 80
			}
		}
	} else if mlEnabled {
		mlflowURL = ""
		logger.Warn("MLFLOW_URL / MLFLOW_ADMIN_USERNAME not set -- ML experiment tracking is off")
	}

	namespaces := services.NewTenantNamespaceService(dataPlane, store, repo, nsCfg)
	if tracking != nil {
		namespaces.WithTracking(tracking)
	}
	query := services.NewQueryService(repo, repo, repo, repo)
	actions := services.NewActionService(registry, query, repo, logger)
	logs := services.NewLogService(registry, query, store)
	// Event triggers run on Argo Events in one shared namespace
	// (clusters/development/infrastructure/data/argo-events); Git-sourced
	// definitions are read over the GitHub/GitLab APIs.
	integ := services.PipelineIntegrations{Git: gitsource.New()}
	if envBool("EVENTS_ENABLED", true) {
		eventsCfg := services.EventsConfig{
			Namespace:     envString("EVENTS_NAMESPACE", "kubeopera-pipeline-events"),
			SensorAccount: envString("EVENTS_SENSOR_ACCOUNT", "pipeline-sensor"),
			PublicHost:    os.Getenv("EVENTS_PUBLIC_HOST"),
			TLSSecret:     os.Getenv("EVENTS_TLS_SECRET"),
			IngressClass:  envString("EVENTS_INGRESS_CLASS", "nginx"),
		}
		events, err := kube.NewEventsPlane(kcfg, eventsCfg.Namespace)
		if err != nil {
			log.Fatalf("events plane: %v", err)
		}
		integ.Events, integ.EventsConfig = events, eventsCfg
	}
	pipelines := services.NewDataPipelineService(repo, repo, namespaces, dataPlane, repo, limits, integ, logger)
	notifier := services.NewNotificationService(repo, repo, repo, dataPlane, notify.New(), strings.TrimRight(os.Getenv("PUBLIC_UI_URL"), "/"), logger)
	go notifier.Run(ctx)

	var (
		mlPipelines *services.DataPipelineService
		serving     *services.ServingService
		stages      *services.MLStageController
		models      *services.ModelRegistryService
		trackingSvc *services.TrackingService
	)
	observe := notifier.Observe
	if mlEnabled {
		mlPipelines = services.NewMLPipelineService(pipelines,
			services.MLEnvironment{MLflowURL: mlflowURL, Bucket: store.Bucket(), Region: store.Region()}, tracking)
		if domainName := os.Getenv("ML_SERVING_DOMAIN"); domainName != "" {
			plane, err := kube.NewServingPlane(kcfg)
			if err != nil {
				log.Fatalf("serving plane: %v", err)
			}
			var metrics ports.Metrics
			if u := os.Getenv("PROMETHEUS_URL"); u != "" {
				metrics = prometheus.New(u)
			} else {
				logger.Warn("PROMETHEUS_URL not set -- canaries are promoted without analysis")
			}
			serving = services.NewServingService(repo, plane, dataPlane, store, metrics, services.ServingConfig{
				Domain:            domainName,
				Gateway:           envString("KNATIVE_GATEWAY", "kourier-internal.kourier-system.svc.cluster.local:80"),
				AuthURL:           envString("INFERENCE_AUTH_URL", "http://workflow-manager.kubeopera-core.svc.cluster.local:8120/internal/v1/inference-auth"),
				IngressNamespaces: envList("ML_SERVING_INGRESS_NAMESPACES", "knative-serving,kourier-system,monitoring"),
				QuotaCPU:          quantity("ML_SERVE_QUOTA_CPU", "8"),
				QuotaMemory:       quantity("ML_SERVE_QUOTA_MEMORY", "16Gi"),
				QuotaGPU:          quantity("ML_SERVE_QUOTA_GPU", "0"),
				RequestsMetric:    os.Getenv("ML_CANARY_REQUESTS_METRIC"),
				LatencyMetric:     os.Getenv("ML_CANARY_LATENCY_METRIC"),
			})
		} else {
			logger.Warn("ML_SERVING_DOMAIN not set -- ML pipelines can't deploy models")
		}
		stages = services.NewMLStageController(repo, repo, store, registry, serving, logger)
		models = services.NewModelRegistryService(repo, repo, store, serving, stages)
		if tracking != nil {
			trackingSvc = services.NewTrackingService(tracking, repo)
		}
		observe = func(rec *domain.WorkflowRecord) {
			notifier.Observe(rec)
			stages.Observe(rec)
		}
	}
	hub := services.NewHub()

	// Refresh requests arrive on every replica; only the lease holder's
	// watcher is listening on poke, the rest drop them.
	poke := make(chan struct{}, 1)
	onRefresh := func() {
		select {
		case poke <- struct{}{}:
		default:
		}
	}
	go postgres.Listen(ctx, db, hub.Publish, onRefresh, logger)
	gitSyncEvery := 2 * time.Minute
	if d, err := time.ParseDuration(os.Getenv("GIT_SYNC_INTERVAL")); err == nil && d >= 30*time.Second {
		gitSyncEvery = d
	}
	go runWatcher(ctx, clientset, func(lctx context.Context) {
		go services.PruneLoop(lctx, repo, time.Duration(envPort("RUN_RETENTION_DAYS", 90))*24*time.Hour, logger)
		go pipelines.GitSyncLoop(lctx, gitSyncEvery)
		if mlPipelines != nil {
			go mlPipelines.GitSyncLoop(lctx, gitSyncEvery)
			go stages.Run(lctx)
		}
		services.NewWatcher(registry, repo, repo, poke, observe, logger).Run(lctx)
	}, logger)

	router := chi.NewRouter()
	router.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type", "X-Api-Key"},
		MaxAge:         300,
	}))
	httpHandler.RegisterRoutes(router, httpHandler.Deps{
		Query: query, Actions: actions, Logs: logs, Pipelines: pipelines, Hub: hub,
		MLPipelines: mlPipelines, Models: models, Tracking: trackingSvc, Serving: serving,
		Grants: repo, Registry: registry, Log: logger,
		RequestRefresh: func(ctx context.Context) error { return postgres.RequestRefresh(ctx, db) },
	})

	httpPort := envPort("HTTP_PORT", 8120)
	srv := &http.Server{
		Addr:    ":" + strconv.Itoa(httpPort),
		Handler: router,
		// SSE and artifact responses lift WriteTimeout per response.
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}
	go func() {
		logger.Info("starting workflow-manager", "port", httpPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down workflow-manager")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown error", "error", err)
	}
}

// runWatcher runs lead -- the cluster watcher, history pruning and Git
// sync -- on whichever replica holds the Lease. Outside a cluster (no
// POD_NAMESPACE) it just runs.
func runWatcher(ctx context.Context, clientset kubernetes.Interface, lead func(context.Context), logger *slog.Logger) {
	podNS := os.Getenv("POD_NAMESPACE")
	if podNS == "" || !envBool("LEADER_ELECTION", true) {
		lead(ctx)
		return
	}
	identity := envString("POD_NAME", fmt.Sprintf("workflow-manager-%d", os.Getpid()))
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Name: "workflow-manager-watcher", Namespace: podNS},
		Client:     clientset.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: identity},
	}
	for ctx.Err() == nil {
		leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
			Lock: lock, ReleaseOnCancel: true,
			LeaseDuration: 30 * time.Second, RenewDeadline: 20 * time.Second, RetryPeriod: 5 * time.Second,
			Callbacks: leaderelection.LeaderCallbacks{
				OnStartedLeading: func(lctx context.Context) {
					logger.Info("acquired watcher lease", "identity", identity)
					lead(lctx)
				},
				OnStoppedLeading: func() { logger.Info("released watcher lease", "identity", identity) },
			},
		})
	}
}

func waitForDB(ctx context.Context, db *sql.DB) {
	backoff := 500 * time.Millisecond
	for {
		if err := db.PingContext(ctx); err == nil {
			return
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
}

// quantity reads a resource quantity from env, failing startup on a bad one
// rather than panicking at the first namespace provisioning.
func quantity(key, fallback string) string {
	v := envString(key, fallback)
	if _, err := resource.ParseQuantity(v); err != nil {
		log.Fatalf("%s: invalid quantity %q", key, v)
	}
	return v
}

func envList(key, fallback string) []string {
	var out []string
	for _, s := range strings.Split(envString(key, fallback), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func envInts(key, fallback string) []int {
	var out []int
	for _, s := range envList(key, fallback) {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 || n > 65535 {
			log.Fatalf("%s: invalid port %q", key, s)
		}
		out = append(out, n)
	}
	return out
}

// envInt reads a non-negative integer.
func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return fallback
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
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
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
