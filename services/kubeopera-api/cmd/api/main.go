package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/authservice"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/incidentreport"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/secretbox"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/smtpmail"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/webhook"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/xenia"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	// Cron time zones are validated with time.LoadLocation, and the
	// distroless image may not ship a zoneinfo database.
	_ "time/tzdata"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/joho/godotenv"
	_ "github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"k8s.io/client-go/kubernetes"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/handlers"
	httpmiddleware "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	argoadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/argo"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/entitlements"
	githubadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/github"
	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
	lokiadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/loki"
	postgresadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/postgres"
	prometheusadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/prometheus"
	rabbitmqadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/rabbitmq"
	redisadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/redis"
	sealedsecretsadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/sealedsecrets"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/pricing"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/logger"
)

func main() {
	_ = godotenv.Load()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// Environment-specific names: the apps zone and the self-hosted registry.
	models.SetAppsDomainSuffix(cfg.AppsDomainSuffix)
	kubernetesadapter.SetSelfHostedRegistryHost(cfg.ClusterRegistryHost)

	zapLogger, err := logger.NewZapLogger(cfg.LogLevel, cfg.Environment)
	if err != nil {
		log.Fatalf("Failed to initialize logger: %v", err)
	}
	defer func() {
		_ = zapLogger.Sync()
	}()
	if cfg.AppsDomainSuffix == "" {
		zapLogger.Warn("APPS_DOMAIN_SUFFIX is not set; default app addresses use the placeholder " + models.DefaultAppsDomainSuffix)
	}
	if cfg.ClusterRegistryHost == "" {
		zapLogger.Warn("CLUSTER_REGISTRY_HOST is not set; the self-hosted registry is the placeholder " + kubernetesadapter.DefaultSelfHostedRegistryHost)
	}

	zapLogger.Info("🚀 Starting Kubeopera API", zap.String("version", "2.0.0"), zap.String("environment", cfg.Environment))

	db, err := initPostgreSQL(cfg)
	if err != nil {
		zapLogger.Warn("PostgreSQL connection failed, running without database", zap.Error(err))
		db = nil
	} else {
		defer db.Close()
		zapLogger.Info("✅ PostgreSQL connected")
	}

	redisClient := initRedis(cfg)
	defer redisClient.Close()
	zapLogger.Info("✅ Redis connected")

	// Kubernetes client is optional; if it fails, we continue without K8s integration.
	// Kept in scope beyond this block too -- VClusterHandler's Kubeconfig
	// endpoint reads a Secret directly via the same clientset.
	var clientset *kubernetes.Clientset
	if cfg.Environment != "test" {
		cs, err := kubernetesadapter.NewInClusterOrKubeconfig()
		if err != nil {
			zapLogger.Warn("Kubernetes client initialization failed, running without Kubernetes integration", zap.Error(err))
		} else {
			clientset = cs
		}
	}

	// CR client for GitOps (app-controller) — optional, non-fatal if unavailable.
	var crClient ports.KubeOperaAppClient
	if cfg.AppControllerEnabled && cfg.FluxGitURL != "" {
		cc, err := kubernetesadapter.NewCRClient(cfg)
		if err != nil {
			zapLogger.Warn("CR client initialization failed, GitOps sync disabled", zap.Error(err))
		} else {
			crClient = cc
		}
	}

	// CR client for Tenant provisioning (vClusters) — independent of the
	// GitOps flags above since vCluster provisioning doesn't need Flux/git
	// config, only a working k8s dynamic client. Also doubles as the source
	// of Tenant CR lookups for TenantClientResolver below -- an app's Pods/
	// Logs/Scale/Restart all need to resolve which vCluster it actually
	// lives in, same as vCluster provisioning does.
	var tenantCRClient *kubernetesadapter.CRClient
	if cfg.Environment != "test" {
		tc, err := kubernetesadapter.NewCRClient(cfg)
		if err != nil {
			zapLogger.Warn("Tenant CR client initialization failed, vCluster provisioning disabled", zap.Error(err))
		} else {
			tenantCRClient = tc
		}
	}

	// Once apps deploy via GitOps they live inside their tenant's vCluster,
	// not the host cluster -- without this, GetPods/GetEvents/GetLogs/
	// ScaleDeployment/RestartDeployment/GetDeployment all silently looked in
	// the wrong cluster and found nothing (confirmed live this session,
	// after the GitOps path itself was verified working end to end).
	var k8sService ports.KubernetesService
	if clientset != nil {
		if tenantCRClient != nil {
			k8sService = kubernetesadapter.NewTenantAwareKubernetesService(clientset, kubernetesadapter.NewTenantClientResolver(tenantCRClient, clientset))
		} else {
			k8sService = kubernetesadapter.NewKubernetesService(clientset)
		}
	}

	appRepo := postgresadapter.NewAppRepository(db)
	strategyRepo := postgresadapter.NewStrategyRepository(db)
	cacheService := redisadapter.NewCacheService(redisClient)
	metricsService := prometheusadapter.NewMetricsService()

	argoService := argoadapter.NewArgoService(nil)

	appService := services.NewAppService(appRepo, k8sService, crClient, cacheService, metricsService, strategyRepo, zapLogger)
	// Who-changed-what for every app change (non-fatal side effect).
	appService.WithDeployEvents(postgresadapter.NewDeployEventRepository(db))
	// ...and announce each one as app.deployed on RabbitMQ when configured.
	var deployPublisher *rabbitmqadapter.DeployEventPublisher
	if cfg.RabbitMQURL != "" {
		deployPublisher = rabbitmqadapter.NewDeployEventPublisher(cfg.RabbitMQURL, cfg.AppEventsExchange, zapLogger)
		deployPublisher.Start()
		appService.WithDeployEventPublisher(deployPublisher)
		zapLogger.Info("app.deployed publishing enabled", zap.String("exchange", cfg.AppEventsExchange))
	} else {
		zapLogger.Info("RABBITMQ_URL not set, app.deployed events are not published")
	}
	// App health signals: watch running apps and publish app.signal so
	// incident-manager can open incidents linked to the app.
	var appPods ports.AppPodSource
	if k8sService != nil && tenantCRClient != nil {
		appPods = kubernetesadapter.NewAppPodSource(k8sService, tenantCRClient)
	}
	stopHealthWatcher := func() {}
	if cfg.AppHealthSignals == "on" {
		switch {
		case deployPublisher == nil:
			zapLogger.Error("APP_HEALTH_SIGNALS=on needs RABBITMQ_URL; app health is not watched")
		case appPods == nil:
			zapLogger.Error("APP_HEALTH_SIGNALS=on needs cluster access; app health is not watched")
		default:
			interval := time.Duration(cfg.AppHealthIntervalSecs) * time.Second
			watcher := services.NewAppHealthWatcher(appRepo, appPods, deployPublisher, interval, zapLogger)
			watchCtx, cancelWatch := context.WithCancel(context.Background())
			stopHealthWatcher = cancelWatch
			go watcher.Run(watchCtx)
			zapLogger.Info("app health signals enabled", zap.Duration("interval", interval))
		}
	}
	// Secret variables sealed for the cluster's Sealed Secrets controller.
	// Needs the GitOps path (crClient) to deliver them: the dev fallback
	// that writes Deployments directly has no Secret to read them from.
	if cfg.SecretEnvVars == "sealed" {
		if crClient == nil {
			zapLogger.Error("SECRET_ENV_VARS=sealed needs the app-controller GitOps path; secret variables stay as given")
		} else {
			appService.WithSecretSealer(sealedsecretsadapter.New(cfg.SealedSecretsCertURL))
			zapLogger.Info("secret variables are sealed", zap.String("cert_url", cfg.SealedSecretsCertURL))
		}
	}
	// Deployment history is read live from Kubernetes (the app's own
	// ReplicaSets), not Postgres -- see DeploymentService.
	deploymentService := services.NewDeploymentService(k8sService)
	strategyService := services.NewStrategyService(strategyRepo, argoService)

	jwtAuth := auth.NewJWTAuth(cfg.JWTSecret, cfg.AuthJWTAccessSecret)

	appHandler := handlers.NewAppHandler(appService, k8sService, crClient, metricsService, zapLogger).
		WithEntitlements(entitlements.NewClient(cfg.EntitlementsBaseURL, 30*time.Second)).
		WithBackgroundServices(cfg.BackgroundServices == "on").
		WithQueueWorkers(cfg.BackgroundServices == "on" && cfg.QueueWorkers == "on").
		WithManagedQueues(cfg.BackgroundServices == "on" && cfg.ManagedQueues == "on").
		WithCloudSpaceOwners(handlers.NewAuthServiceCloudSpaces(cfg.AuthServiceBaseURL))
	stopRunWatcher := func() {}
	stopImageSources := func() {}
	if cfg.BackgroundServices == "on" {
		sourcesCtx, cancelSources := context.WithCancel(context.Background())
		stopImageSources = cancelSources
		go appService.WatchImageSources(sourcesCtx, runSyncInterval)
		if runner, ok := k8sService.(ports.JobRunner); ok {
			// Failed runs only become signals where app health signals are on.
			var signals ports.AppSignalPublisher
			var hosts ports.AppHostNamespaces
			if cfg.AppHealthSignals == "on" && deployPublisher != nil {
				signals = deployPublisher
				hosts, _ = appPods.(ports.AppHostNamespaces)
			}
			runs := services.NewRunService(appService, postgresadapter.NewAppRunRepository(db), runner, signals, hosts, zapLogger)
			appHandler.WithRuns(runs)
			runCtx, cancelRuns := context.WithCancel(context.Background())
			stopRunWatcher = cancelRuns
			go runs.Watch(runCtx, runSyncInterval)
		} else {
			zapLogger.Error("BACKGROUND_SERVICES=on needs cluster access; job runs are off")
		}
	}
	deploymentHandler := handlers.NewDeploymentHandler(deploymentService, appService)
	strategyHandler := handlers.NewStrategyHandler(strategyService, appService, zapLogger)
	onboardingHandler := handlers.NewOnboardingHandler(cfg.AuthServiceBaseURL, zapLogger)
	vclusterHandler := handlers.NewVClusterHandler(tenantCRClient, clientset, k8sService, appRepo, cfg.AuthServiceBaseURL, zapLogger).
		WithSizing(handlers.VClusterSizing{
			ControlPlane:  kubernetesadapter.TenantQuota{CPU: cfg.VClusterControlPlaneCPU, Memory: cfg.VClusterControlPlaneMemory},
			SystemReserve: kubernetesadapter.TenantQuota{CPU: cfg.VClusterSystemCPU, Memory: cfg.VClusterSystemMemory},
		})
	supportRepo := postgresadapter.NewSupportRepository(db)
	supportHandler := handlers.NewSupportHandler(supportRepo, cfg.IncidentManagerBaseURL, zapLogger)
	pipelineHandler := handlers.NewPipelineHandler(cfg.CicdGatewayBaseURL, cfg.CicdGatewayAPIKey, cfg.BuildServiceBaseURL, cfg.BuildServiceAPIKey, appService, tenantCRClient, zapLogger)
	internalCIHandler := handlers.NewInternalCIHandler(appService, zapLogger)
	if cfg.IncidentRemediations == "on" {
		// incident-manager applies approved incident fixes through these.
		internalCIHandler.WithRemediation(deploymentService, appPods)
	}
	buildHandler := handlers.NewBuildHandler(cfg.BuildServiceBaseURL, cfg.BuildServiceAPIKey, tenantCRClient, zapLogger)

	// GitHub connect: off (status says so, other routes 503) unless the
	// GitHub App is fully configured and its key parses.
	var githubService *services.GitHubService
	if cfg.GitHubAppConfigured() {
		app, err := githubadapter.New(githubadapter.Config{
			AppID:        cfg.GitHubAppID,
			Slug:         cfg.GitHubAppSlug,
			PrivateKey:   []byte(cfg.GitHubAppPrivateKey),
			ClientID:     cfg.GitHubAppClientID,
			ClientSecret: cfg.GitHubAppClientSecret,
		})
		if err != nil {
			zapLogger.Error("GitHub App could not be loaded, GitHub connect disabled", zap.Error(err))
		} else {
			// Install states are signed with a key only this service can
			// derive, from the app's private key.
			stateKey := sha256.Sum256([]byte("github-install-state:" + cfg.GitHubAppPrivateKey))
			githubService = services.NewGitHubService(app, postgresadapter.NewGitHubInstallationRepository(db), stateKey[:])
			buildHandler.WithGitHub(githubService)
			zapLogger.Info("GitHub connect enabled", zap.String("app", cfg.GitHubAppSlug))
		}
	} else {
		zapLogger.Info("GitHub App not configured, GitHub connect disabled")
	}
	githubHandler := handlers.NewGitHubHandler(githubService, zapLogger)

	clusterRepo := postgresadapter.NewClusterRepository(db)
	// selfInspector is nil (not an error) when clientset itself is nil --
	// e.g. local dev with no cluster to inspect. RegisterSelf degrades to a
	// clear 503 in that case rather than a nil-pointer panic.
	var selfInspector *kubernetesadapter.SelfInspector
	if clientset != nil {
		selfInspector = kubernetesadapter.NewSelfInspector(clientset)
	}
	clusterHandler := handlers.NewClusterHandler(clusterRepo, selfInspector, tenantCRClient, cfg, zapLogger)

	workflowHandler := handlers.NewWorkflowHandler(cfg.WorkflowManagerBaseURL, cfg.WorkflowManagerAPIKey, zapLogger)
	// Registering the host (or connecting/removing a cluster) in the UI
	// takes effect in the Workflows view immediately.
	clusterHandler.OnClustersChanged(workflowHandler.NotifyClustersChanged)
	deployEventHandler := handlers.NewDeployEventHandler(appService, zapLogger)
	regionHandler := handlers.NewRegionHandler(clusterRepo, cfg.HostClusterRegion, zapLogger)

	// A configured but unreadable pricing file disables pricing (503s)
	// rather than quoting tenants from the wrong rates.
	var pricingRates *pricing.Rates
	if rates, err := pricing.LoadRates(cfg.PricingConfigPath); err != nil {
		zapLogger.Error("pricing config could not be loaded, pricing endpoints disabled", zap.String("path", cfg.PricingConfigPath), zap.Error(err))
	} else {
		pricingRates = &rates
	}
	pricingHandler := handlers.NewPricingHandler(pricingRates, zapLogger)

	// Cost metering: measured spend per app, priced like the quotes above.
	var spendHandler *handlers.SpendHandler
	var reportHandler *handlers.ReportHandler
	stopCostMeter := func() {}
	stopSLOs := func() {}
	stopAlerts := func() {}
	if cfg.CostMetering == "on" {
		switch {
		case clientset == nil || tenantCRClient == nil:
			zapLogger.Error("COST_METERING=on needs the host cluster and Tenant CRs; spend is not metered")
		case pricingRates == nil:
			zapLogger.Error("COST_METERING=on needs pricing rates; spend is not metered")
		default:
			interval := time.Duration(cfg.CostMeterIntervalSecs) * time.Second
			if interval < time.Minute {
				interval = 5 * time.Minute
			}
			usageRepo := postgresadapter.NewUsageRepository(db)
			meter := services.NewCostMeter(appRepo, kubernetesadapter.NewHostPodLister(clientset, tenantCRClient), usageRepo, interval, zapLogger)
			// Only where run history is being kept: see the run watcher above.
			if _, ok := k8sService.(ports.JobRunner); ok && cfg.BackgroundServices == "on" {
				meter.WithRuns(postgresadapter.NewAppRunRepository(db))
			}
			meterCtx, cancelMeter := context.WithCancel(context.Background())
			stopCostMeter = cancelMeter
			go meter.Run(meterCtx)
			spendService := services.NewSpendService(usageRepo, pricingRates)
			spendHandler = handlers.NewSpendHandler(spendService, zapLogger).WithUtilization(services.NewUtilizationService(usageRepo))
			if cfg.BudgetAlerts == "on" {
				if cfg.AuthServiceBaseURL == "" || cfg.AuthServiceInternalAPIKey == "" || emailSender(cfg) == nil {
					zapLogger.Error("BUDGET_ALERTS=on needs AUTH_SERVICE_BASE_URL, AUTH_SERVICE_INTERNAL_API_KEY and an email sender (XENIA_BASE_URL, or SMTP_HOST and SMTP_FROM); no budget alerts are sent")
				} else {
					alerter := services.NewBudgetAlerter(
						authservice.NewBudgetClient(cfg.AuthServiceBaseURL, cfg.AuthServiceInternalAPIKey),
						spendService,
						postgresadapter.NewBudgetAlertRepository(db),
						emailSender(cfg),
						cfg.TenantAppURL, zapLogger)
					go alerter.Run(meterCtx)
					zapLogger.Info("budget alerts enabled")
				}
			}
			if cfg.UptimeProbes == "on" {
				uptimeRepo := postgresadapter.NewUptimeRepository(db)
				prober := services.NewUptimeProber(appRepo, uptimeRepo, handlers.ProbeAppDomain, kubernetesadapter.DefaultAppDomain, zapLogger)
				go prober.Run(meterCtx)
				var incidentReports ports.IncidentReporter
				if cfg.IncidentManagerBaseURL != "" {
					incidentReports = incidentreport.New(cfg.IncidentManagerBaseURL)
				}
				reportHandler = handlers.NewReportHandler(
					services.NewMonthlyReportService(uptimeRepo, spendService, postgresadapter.NewDeployEventRepository(db), incidentReports),
					zapLogger)
				zapLogger.Info("uptime probes and monthly reports enabled")
			}
			zapLogger.Info("cost metering enabled", zap.Duration("interval", interval))
		}
	}

	// Tenant monitoring metrics: named Prometheus queries, namespaces pinned
	// from the cloudspace's own vClusters.
	var monitoringHandler *handlers.MonitoringHandler
	rollbackHandler := handlers.NewDeploymentRollbackHandler(appRepo, appService, deploymentService, zapLogger)
	if clientset != nil && tenantCRClient != nil && (cfg.PrometheusURL != "" || cfg.LokiURL != "" || cfg.AppSLOs == "on" || cfg.AppAlerts == "on") {
		hostPods := kubernetesadapter.NewHostPodLister(clientset, tenantCRClient)
		var metricsSvc *services.MonitoringMetricsService
		var series ports.MetricsSeriesQuerier
		if cfg.PrometheusURL != "" {
			promClient := prometheusadapter.NewQueryClient(cfg.PrometheusURL)
			series = promClient
			rollbackHandler.WithMemoryTrend(services.NewMemoryTrendService(promClient, hostPods))
			metricsSvc = services.NewMonitoringMetricsService(promClient, hostPods, appRepo).
				WithAPM(promClient, postgresadapter.NewDeployEventRepository(db))
		}
		monitoringHandler = handlers.NewMonitoringHandler(metricsSvc, vclusterHandler, zapLogger)
		if metricsSvc != nil {
			// The app Metrics tab: CPU, memory and traffic from Prometheus.
			appHandler.WithLiveMetrics(metricsSvc)
		}
		if cfg.LokiURL != "" {
			monitoringHandler.WithLogs(services.NewTenantLogsService(lokiadapter.NewQueryClient(cfg.LokiURL), hostPods, appRepo))
			zapLogger.Info("tenant log search enabled")
		}
		// Tenant SLOs: hourly samples in Postgres, burn alerts as incidents
		// and emails. Without Prometheus they run on address checks only.
		if cfg.AppSLOs == "on" {
			sloSvc := services.NewSLOService(postgresadapter.NewSLORepository(db), appRepo, hostPods, series,
				postgresadapter.NewUptimeRepository(db), zapLogger)
			var signals ports.AppSignalPublisher
			if cfg.AppHealthSignals == "on" && deployPublisher != nil {
				signals = deployPublisher
			}
			email := emailSender(cfg)
			sloSvc.WithAlerts(signals, email, cfg.TenantAppURL)
			sloCtx, cancelSLOs := context.WithCancel(context.Background())
			stopSLOs = cancelSLOs
			go sloSvc.Run(sloCtx)
			monitoringHandler.WithSLOs(sloSvc)
			zapLogger.Info("tenant SLOs enabled", zap.Bool("requests", series != nil), zap.Bool("incidents", signals != nil), zap.Bool("email", email != nil))
		}
		// Tenant alerts: rules on address checks and metrics, sent by email,
		// Slack or webhook. Critical ones open incidents.
		if cfg.AppAlerts == "on" {
			alertSvc := services.NewAlertService(postgresadapter.NewAlertRepository(db), appRepo, hostPods, postgresadapter.NewUptimeRepository(db), zapLogger)
			if series != nil {
				alertSvc.WithMetrics(series)
			}
			if cfg.AppHealthSignals == "on" && deployPublisher != nil {
				alertSvc.WithSignals(deployPublisher)
			}
			if email := emailSender(cfg); email != nil {
				alertSvc.WithEmail(email, cfg.TenantAppURL)
			}
			if cfg.AlertChannelKey != "" {
				if box, err := secretbox.New(cfg.AlertChannelKey); err != nil {
					zapLogger.Error("ALERT_CHANNEL_KEY can't be used; Slack and webhook alerts are off", zap.Error(err))
				} else {
					alertSvc.WithWebhooks(webhook.NewPoster(), box)
				}
			}
			alertCtx, cancelAlerts := context.WithCancel(context.Background())
			stopAlerts = cancelAlerts
			go alertSvc.Run(alertCtx)
			monitoringHandler.WithAlerts(alertSvc)
			zapLogger.Info("tenant alerts enabled", zap.Bool("metrics", series != nil))
		}
	}

	r := setupRouter(cfg, zapLogger, jwtAuth, appHandler, deploymentHandler, strategyHandler, onboardingHandler, vclusterHandler, supportHandler, pipelineHandler, buildHandler, clusterHandler, internalCIHandler, workflowHandler, deployEventHandler, regionHandler, pricingHandler, githubHandler, spendHandler, reportHandler, monitoringHandler, metricsService, handlers.NewNamespaceOwnerHandler(appRepo, zapLogger), handlers.NewDeploymentRestartHandler(k8sService, zapLogger), rollbackHandler, handlers.NewInternalVClusterHandler(tenantCRClient, zapLogger))

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%s", cfg.Port),
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		zapLogger.Info("🌐 Server starting", zap.String("port", cfg.Port), zap.String("url", fmt.Sprintf("http://localhost:%s", cfg.Port)))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			zapLogger.Fatal("Server failed", zap.Error(err))
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	zapLogger.Info("🛑 Shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		zapLogger.Fatal("Server forced shutdown", zap.Error(err))
	}

	// After the server stops taking requests, deliver any queued events.
	stopHealthWatcher()
	stopRunWatcher()
	stopImageSources()
	stopCostMeter()
	stopSLOs()
	stopAlerts()
	if deployPublisher != nil {
		deployPublisher.Close(ctx)
	}

	zapLogger.Info("✅ Server exited gracefully")
}

func setupRouter(
	cfg *config.Config,
	logger *zap.Logger,
	jwtAuth *auth.JWTAuth,
	appHandler *handlers.AppHandler,
	deploymentHandler *handlers.DeploymentHandler,
	strategyHandler *handlers.StrategyHandler,
	onboardingHandler *handlers.OnboardingHandler,
	vclusterHandler *handlers.VClusterHandler,
	supportHandler *handlers.SupportHandler,
	pipelineHandler *handlers.PipelineHandler,
	buildHandler *handlers.BuildHandler,
	clusterHandler *handlers.ClusterHandler,
	internalCIHandler *handlers.InternalCIHandler,
	workflowHandler *handlers.WorkflowHandler,
	deployEventHandler *handlers.DeployEventHandler,
	regionHandler *handlers.RegionHandler,
	pricingHandler *handlers.PricingHandler,
	githubHandler *handlers.GitHubHandler,
	spendHandler *handlers.SpendHandler,
	reportHandler *handlers.ReportHandler,
	monitoringHandler *handlers.MonitoringHandler,
	metricsService *prometheusadapter.MetricsService,
	namespaceOwnerHandler *handlers.NamespaceOwnerHandler,
	deploymentRestartHandler *handlers.DeploymentRestartHandler,
	deploymentRollbackHandler *handlers.DeploymentRollbackHandler,
	internalVClusterHandler *handlers.InternalVClusterHandler,
) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(clientIP)
	r.Use(httpmiddleware.LoggerMiddleware(logger))
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"http://localhost:*", "https://*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type"},
		// So browsers can read how long to wait after a 429.
		ExposedHeaders:   []string{"Retry-After"},
		AllowCredentials: true,
		MaxAge:           300,
	}))
	// Flood guard per connection address. Behind ingress-nginx that is the
	// ingress pod, shared by many browsers, so the limit that matters to
	// people is the per-user one on /api/v1 below.
	r.Use(middleware.ClientIPFromRemoteAddr)
	r.Use(httpmiddleware.LimitByAddress(httpmiddleware.AddressRequestsPerMinute))
	r.Use(httpmiddleware.MetricsMiddleware(metricsService))

	r.Get("/", handlers.SwaggerUIHandler)
	r.Get("/openapi.json", handlers.OpenAPISpecHandler)
	r.Get("/health", handlers.HealthCheckHandler)
	r.Get("/ready", handlers.ReadinessCheckHandler)
	r.Handle("/metrics", promhttp.Handler())

	// Sign-in lives in auth-service only. kubeopera-api used to have a
	// placeholder /auth/login that signed a token for any email with no
	// password check; never add token minting here.

	// Service-to-service only (build-service's CI/CD deploy step) --
	// authenticated by a shared key, never a tenant JWT. Disabled (every
	// request 401s) unless INTERNAL_API_KEY is set.
	r.Route("/internal/v1", func(r chi.Router) {
		r.Use(httpmiddleware.InternalAPIKey(cfg.InternalAPIKey))
		r.Put("/tenants/{tenantId}/apps/{appId}/image", internalCIHandler.SetAppImage)
		r.Get("/tenants/{tenantId}/apps/{appId}/rollout", internalCIHandler.GetRollout)
		// incident-manager's incident fixes (503 unless INCIDENT_REMEDIATIONS=on).
		r.Get("/tenants/{tenantId}/apps/{appId}/revisions", internalCIHandler.ListRevisions)
		r.Post("/tenants/{tenantId}/apps/{appId}/rollback", internalCIHandler.Rollback)
		r.Put("/tenants/{tenantId}/apps/{appId}/memory", internalCIHandler.SetMemory)
		r.Get("/tenants/{tenantId}/apps/{appId}/health", internalCIHandler.Health)
		// workflow-manager's view of the cluster registry.
		r.Get("/clusters", clusterHandler.ListInternal)
		// incident-manager's change feed for correlating incidents.
		r.Get("/deploy-events", deployEventHandler.ListInternal)
		// agent-runtime: which tenant owns a namespace an anomaly came from.
		r.Get("/namespace-owner", namespaceOwnerHandler.Get)
		// agent-runtime's restart_deployment and rollback_deployment tools
		// (and their dry runs).
		r.Post("/deployments/restart", deploymentRestartHandler.Restart)
		r.Get("/deployments/revisions", deploymentRollbackHandler.Revisions)
		r.Get("/deployments/memory-trend", deploymentRollbackHandler.MemoryTrend)
		r.Post("/deployments/rollback", deploymentRollbackHandler.Rollback)
		// observability-agent-srv: every tenant's vCluster, to collect from.
		r.Get("/vclusters", internalVClusterHandler.List)
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(httpmiddleware.JWTMiddleware(jwtAuth))
		r.Use(httpmiddleware.LimitByUser(httpmiddleware.UserRequestsPerMinute))

		r.Route("/apps", func(r chi.Router) {
			r.Get("/", appHandler.ListApps)
			r.Post("/", appHandler.CreateApp)
			// Apps with their latest deploy, for the cloudspace home.
			r.Get("/summary", deployEventHandler.AppSummary)

			r.Route("/{appId}", func(r chi.Router) {
				r.Get("/", appHandler.GetApp)
				r.Put("/", appHandler.UpdateApp)
				r.Patch("/domain", appHandler.PatchAppDomain)
				r.Delete("/", appHandler.DeleteApp)
				r.Post("/restart", appHandler.RestartApp)
				r.Post("/scale", appHandler.ScaleApp)
				r.Post("/stop", appHandler.StopApp)
				r.Post("/start", appHandler.StartApp)

				r.Route("/deployment-strategy", func(r chi.Router) {
					r.Get("/", strategyHandler.GetStrategy)
					r.Put("/", strategyHandler.UpdateStrategy)
				})

				r.Route("/canary", func(r chi.Router) {
					r.Get("/", strategyHandler.GetCanaryStatus)
					r.Post("/promote", strategyHandler.PromoteCanary)
					r.Post("/abort", strategyHandler.AbortCanary)
					r.Post("/pause", strategyHandler.PauseCanary)
					r.Post("/resume", strategyHandler.ResumeCanary)
				})

				r.Route("/bluegreen", func(r chi.Router) {
					r.Get("/", strategyHandler.GetBlueGreenStatus)
					r.Post("/switch", strategyHandler.SwitchBlueGreen)
					r.Post("/rollback", strategyHandler.RollbackBlueGreen)
				})

				r.Route("/deployments", func(r chi.Router) {
					r.Get("/", deploymentHandler.ListDeployments)
					r.Get("/compare", deploymentHandler.CompareDeployments)
					r.Route("/{deploymentId}", func(r chi.Router) {
						r.Get("/", deploymentHandler.GetDeployment)
						r.Get("/export", deploymentHandler.ExportDeployment)
						r.Post("/tags", deploymentHandler.UpdateTags)
						r.Put("/notes", deploymentHandler.UpdateNotes)
					})
				})

				r.Post("/rollback", deploymentHandler.Rollback)
				r.Post("/clone", deploymentHandler.Clone)
				r.Post("/promote", deploymentHandler.Promote)

				r.Get("/metrics", appHandler.GetMetrics)
				r.Get("/pods", appHandler.GetPods)
				r.Get("/events", appHandler.GetEvents)
				r.Get("/logs", appHandler.GetLogs)
				r.Get("/deploy-status", appHandler.GetDeployStatus)
				if cfg.DomainStatus == "on" {
					r.Get("/domain/status", appHandler.GetDomainStatus)
				}
				r.Get("/deploy-events", deployEventHandler.ListForApp)
				// Background services: schedule, pause, command, limits.
				r.Put("/workload", appHandler.UpdateWorkload)
				r.Post("/pause", appHandler.PauseSchedule)
				r.Post("/resume", appHandler.ResumeSchedule)
				r.Route("/runs", func(r chi.Router) {
					r.Get("/", appHandler.ListRuns)
					r.Post("/", appHandler.RunNow)
					r.Get("/{runId}", appHandler.GetRun)
					r.Post("/{runId}/cancel", appHandler.CancelRun)
					r.Get("/{runId}/logs", appHandler.GetRunLogs)
				})

				r.Route("/config", func(r chi.Router) {
					r.Get("/", appHandler.GetConfig)
					r.Put("/", appHandler.UpdateConfig)
					r.Get("/env-vars", appHandler.GetEnvVars)
					r.Put("/env-vars", appHandler.UpdateEnvVars)
				})
			})
		})

		// A schedule's next run times, for the background-service wizard.
		r.Get("/schedule/preview", appHandler.SchedulePreview)
		// Recent app changes with authors (cloudspace home, incident timelines).
		r.Get("/deploy-events", deployEventHandler.List)
		// Regions a tenant can place a cloudspace in (no cluster details).
		r.Get("/regions", regionHandler.List)
		// App size presets and price quotes for the new-app wizard.
		r.Get("/pricing/app-sizes", pricingHandler.AppSizes)
		r.Get("/pricing/quote", pricingHandler.Quote)
		r.Get("/pricing/job-quote", pricingHandler.JobQuote)

		// Connecting GitHub accounts through the Tantilium GitHub App.
		r.Route("/integrations/github", func(r chi.Router) {
			r.Get("/", githubHandler.Status)
			r.Get("/install-url", githubHandler.InstallURL)
			r.Post("/callback", githubHandler.Callback)
			r.Delete("/installations/{installationId}", githubHandler.Disconnect)
			r.Get("/repos", githubHandler.Repos)
			r.Get("/repos/{owner}/{repo}/branches", githubHandler.Branches)
			r.Get("/repos/{owner}/{repo}/detect", githubHandler.Detect)
		})

		r.Route("/clusters", func(r chi.Router) {
			r.Get("/", clusterHandler.List)
			r.Post("/", clusterHandler.Create)
			r.Post("/register-self", clusterHandler.RegisterSelf)
			r.Get("/{clusterId}", clusterHandler.Get)
			r.Delete("/{clusterId}", clusterHandler.Delete)
		})

		// vCluster provisioning — explicit, CloudSpace-scoped action (never
		// auto-triggered by app deployment).
		r.Route("/cloudspaces/{cloudSpaceId}", func(r chi.Router) {
			r.Post("/vclusters", vclusterHandler.Create)
			r.Get("/vclusters", vclusterHandler.List)
			r.Get("/vclusters/{name}", vclusterHandler.Get)
			r.Patch("/vclusters/{name}", vclusterHandler.Resize)
			r.Delete("/vclusters/{name}", vclusterHandler.Delete)
			r.Get("/vclusters/{name}/kubeconfig", vclusterHandler.Kubeconfig)
			r.Get("/pods", vclusterHandler.Pods)
			r.Get("/events", vclusterHandler.Events)
			r.Get("/logs/{podName}", vclusterHandler.Logs)
			r.Get("/deployments", vclusterHandler.Deployments)
			r.Get("/services", vclusterHandler.Services)
			r.Get("/ingresses", vclusterHandler.Ingresses)
			r.Get("/pvcs", vclusterHandler.PVCs)
			r.Get("/jobs", vclusterHandler.Jobs)
			r.Get("/cronjobs", vclusterHandler.CronJobs)
			if spendHandler != nil {
				r.Get("/spend", spendHandler.Get)
				r.Get("/utilization", spendHandler.Utilization)
			}
			if reportHandler != nil {
				r.Get("/report", reportHandler.Get)
			}
			if monitoringHandler.MetricsEnabled() {
				r.Get("/monitoring/metrics", monitoringHandler.Metrics)
			}
			if monitoringHandler.APMEnabled() {
				r.Get("/monitoring/apm/services", monitoringHandler.APMServices)
				r.Get("/monitoring/apm/apps/{appId}", monitoringHandler.APMApp)
			}
			if monitoringHandler.LogsEnabled() {
				r.Get("/monitoring/logs", monitoringHandler.Logs)
			}
			if monitoringHandler.SLOsEnabled() {
				r.Get("/monitoring/slos", monitoringHandler.ListSLOs)
				r.Post("/monitoring/slos", monitoringHandler.CreateSLO)
				r.Put("/monitoring/slos/{sloId}", monitoringHandler.UpdateSLO)
				r.Delete("/monitoring/slos/{sloId}", monitoringHandler.DeleteSLO)
				r.Get("/monitoring/slos/{sloId}/history", monitoringHandler.SLOHistory)
			}
			if monitoringHandler.AlertsEnabled() {
				monitoringHandler.AlertRoutes(r)
			}
		})

		// Multi-cluster federation — aggregated views across all registered clusters
		r.Route("/federation", func(r chi.Router) {
			r.Get("/overview", handlers.FederationOverview)
			r.Get("/health", handlers.FederationHealth)
			r.Get("/cost", handlers.FederationCost)
			r.Get("/anomalies", handlers.FederationAnomalies)
			r.Get("/optimizer", handlers.FederationOptimizer)
		})

		r.Route("/onboarding", func(r chi.Router) {
			r.Post("/provision", onboardingHandler.Provision)
			r.Get("/checklist", supportHandler.GetOnboardingChecklist)
		})

		r.Route("/support", func(r chi.Router) {
			r.Get("/tickets", supportHandler.ListTickets)
			r.Post("/tickets", supportHandler.CreateTicket)
			r.Get("/tickets/metrics", supportHandler.GetMetrics)
			r.Patch("/tickets/{id}", supportHandler.UpdateTicket)
		})

		r.Get("/incidents/active", supportHandler.GetActiveIncidents)

		r.Route("/pipelines", func(r chi.Router) {
			r.Get("/", pipelineHandler.ListPipelines)
			r.Post("/", pipelineHandler.CreatePipeline)
			r.Get("/{id}", pipelineHandler.GetPipeline)
			r.Patch("/{id}", pipelineHandler.UpdatePipeline)
			r.Delete("/{id}", pipelineHandler.DeletePipeline)
			r.Get("/{id}/runs", pipelineHandler.ListRuns)
			r.Get("/{id}/runs/summary", pipelineHandler.GetPipelineSummary)
			r.Post("/{id}/trigger", pipelineHandler.TriggerRun)
			r.Get("/summary", pipelineHandler.RunSummary)
			r.Get("/runs/{runId}", pipelineHandler.GetRun)
			r.Post("/runs/{runId}/cancel", pipelineHandler.CancelRun)
			r.Post("/runs/{runId}/environments/{env}/approve", pipelineHandler.ApproveEnvironment)
			r.Post("/runs/{runId}/environments/{env}/reject", pipelineHandler.RejectEnvironment)
			r.Get("/runs/{runId}/stages/{stage}/logs", pipelineHandler.GetStageLogs)
		})

		// Workflow management, data and ML pipelines (workflow-manager). Same
		// paths upstream; tenant, admin flag, role and actor are asserted
		// by WorkflowHandler from this request's JWT.
		for _, p := range []string{
			"/workflows", "/workflows/*", "/workflow-templates/*", "/workflow-clusters",
			"/access-grants", "/access-grants/*", "/data-pipelines", "/data-pipelines/*",
			"/data-secrets", "/data-secrets/*",
			// ML / LLM pipelines, the model registry and experiment tracking.
			"/ml-pipelines", "/ml-pipelines/*", "/models", "/models/*", "/ml-tracking/*",
		} {
			r.HandleFunc(p, workflowHandler.Proxy)
		}

		r.Route("/builds", func(r chi.Router) {
			r.Get("/", buildHandler.ListBuilds)
			r.Post("/", buildHandler.CreateBuild)
			r.Get("/{id}", buildHandler.GetBuild)
			r.Get("/{id}/logs", buildHandler.GetBuildLogs)
			if cfg.BuildLogStream == "on" {
				r.Get("/{id}/logs/stream", buildHandler.StreamBuildLogs)
			}
		})

		r.Route("/build-configs", func(r chi.Router) {
			r.Get("/", buildHandler.ListBuildConfigs)
			r.Post("/", buildHandler.CreateBuildConfig)
			r.Delete("/{id}", buildHandler.DeleteBuildConfig)
			r.Post("/{id}/trigger", buildHandler.TriggerBuildConfig)
		})
	})

	return r
}

// runSyncInterval is how often job run history is brought up to date.
const runSyncInterval = 30 * time.Second

func initPostgreSQL(cfg *config.Config) (*sql.DB, error) {
	// lib/pq's key=value connection string has no native search_path
	// param -- libpq's own mechanism for it is the "options" param passed
	// through to the server as startup options, e.g. "-c
	// search_path=schema,public". Without this, every query silently ran
	// against the DB user's default (public) schema regardless of which
	// schema this service's own migrations actually created its tables
	// in.
	connStr := fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=%s options='-c search_path=%s'",
		cfg.DBHost, cfg.DBPort, cfg.DBUser, cfg.DBPassword, cfg.DBName, cfg.DBSSLMode, cfg.DBSearchPath,
	)

	db, err := sql.Open("postgres", connStr)
	if err != nil {
		return nil, err
	}

	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		return nil, err
	}

	return db, nil
}

func initRedis(cfg *config.Config) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%s", cfg.RedisHost, cfg.RedisPort),
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})
}

// emailSender returns the configured email sender: the notification service
// when XENIA_BASE_URL is set, otherwise SMTP when SMTP_HOST and SMTP_FROM are
// set, otherwise nil (email features stay off).
func emailSender(cfg *config.Config) ports.EmailSender {
	if cfg.XeniaBaseURL != "" {
		return xenia.NewNotifier(cfg.XeniaBaseURL).WithAPIKey(cfg.XeniaAPIKey)
	}
	smtpCfg := smtpmail.Config{Host: cfg.SMTPHost, Port: cfg.SMTPPort, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword, From: cfg.SMTPFrom}
	if smtpCfg.Enabled() {
		return smtpmail.New(smtpCfg)
	}
	return nil
}
