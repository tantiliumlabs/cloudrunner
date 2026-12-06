package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/robfig/cron/v3"
	httpSwagger "github.com/swaggo/http-swagger"

	_ "github.com/tantiliumlabs/cloudrunner/services/security-cron/docs"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/adapters/collector"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/adapters/http/httpmetrics"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/adapters/k8s"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/adapters/scanner"
	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/services"
)

func main() {

	collectorURL := envStrings([]string{"SECURITYDATA_URL", "SECURITY_COLLECTOR_URL"}, "http://security-collector:8084")
	clusterID := envString("CLUSTER_ID", "default")

	k8sClient, err := k8s.NewClientFromEnv()
	if err != nil {
		log.Fatalf("Failed to initialize Kubernetes client: %v", err)
	}

	collectorAPIKey := envString("SECURITY_COLLECTOR_API_KEY", "")
	collectorClient := collector.NewHTTPClient(collectorURL, collectorAPIKey)

	kubeBenchScanner := scanner.NewKubeBenchScanner()
	kubeAuditScanner := scanner.NewKubeAuditScanner()
	rbacScanner := scanner.NewRBACScanner(k8sClient)
	secretsScanner := scanner.NewSecretsScanner(k8sClient)
	networkScanner := scanner.NewNetworkScanner(k8sClient)

	trivyScanner, err := scanner.NewTrivyScanner()
	if err != nil {
		log.Fatalf("Failed to initialize Trivy scanner: %v", err)
	}
	kyvernoScanner, err := scanner.NewKyvernoScanner()
	if err != nil {
		log.Fatalf("Failed to initialize Kyverno scanner: %v", err)
	}
	falcoScanner, err := scanner.NewFalcoScanner()
	if err != nil {
		log.Fatalf("Failed to initialize Falco scanner: %v", err)
	}
	supplyChainScanner, err := scanner.NewSupplyChainScanner(k8sClient)
	if err != nil {
		log.Fatalf("Failed to initialize supply-chain scanner: %v", err)
	}

	schedulerService := services.NewSchedulerService(
		kubeBenchScanner,
		kubeAuditScanner,
		rbacScanner,
		secretsScanner,
		networkScanner,
		trivyScanner,
		kyvernoScanner,
		falcoScanner,
		supplyChainScanner,
		collectorClient,
	)

	cronScheduler := cron.New(cron.WithLocation(time.UTC))
	var startupJobs []func()
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("KUBE_BENCH_CRON", "0 2 * * *"), func(ctx context.Context) error {
		return schedulerService.RunKubeBenchScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("KUBE_AUDIT_CRON", "0 3 * * *"), func(ctx context.Context) error {
		return schedulerService.RunKubeAuditScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("RBAC_CRON", "0 */6 * * *"), func(ctx context.Context) error {
		return schedulerService.RunRBACScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("SECRETS_CRON", "0 4 * * *"), func(ctx context.Context) error {
		return schedulerService.RunSecretsHygieneScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("NETWORK_CRON", "0 */12 * * *"), func(ctx context.Context) error {
		return schedulerService.RunNetworkPolicyScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("TRIVY_CRON", "0 */12 * * *"), func(ctx context.Context) error {
		return schedulerService.RunTrivyScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("KYVERNO_CRON", "0 */2 * * *"), func(ctx context.Context) error {
		return schedulerService.RunKyvernoScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("FALCO_CRON", "*/10 * * * *"), func(ctx context.Context) error {
		return schedulerService.RunFalcoScan(ctx, clusterID)
	}))
	startupJobs = append(startupJobs, registerJob(cronScheduler, envString("SUPPLY_CHAIN_CRON", "0 */12 * * *"), func(ctx context.Context) error {
		return schedulerService.RunSupplyChainScan(ctx, clusterID)
	}))
	cronScheduler.Start()

	// cron.Start() only schedules *future* runs at each job's next matching
	// time -- some of these specs are daily (2am/3am/4am UTC) or every-N-hours,
	// so a freshly restarted pod would otherwise show zero data on the
	// dashboard for up to 24h even though everything is working correctly.
	// Run every job once immediately too, opt-out via RUN_SCANS_ON_STARTUP=false
	// for anyone who wants the original cron-only behavior back.
	if envString("RUN_SCANS_ON_STARTUP", "true") != "false" {
		slog.Info("running all scans once on startup", "job_count", len(startupJobs))
		for _, job := range startupJobs {
			go job()
		}
	}

	router := chi.NewRouter()
	// No CORS: only platform services call this API, never browsers.

	metrics := httpmetrics.New()
	router.Use(httpmetrics.Middleware(metrics))
	router.Handle("/metrics", httpmetrics.Handler())

	httpHandler := handler.NewHTTPHandler(schedulerService, clusterID)
	httpHandler.RegisterRoutes(router)

	router.Get("/swagger/*", httpSwagger.Handler(
		httpSwagger.URL("/swagger/doc.json"),
	))

	httpPort := envInt("HTTP_PORT", 8087)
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

	shutdownChannel := make(chan os.Signal, 1)
	signal.Notify(shutdownChannel, os.Interrupt, syscall.SIGTERM)
	<-shutdownChannel

	slog.Info("shutting down security-cron")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cronScheduler.Stop()
	if err := httpServer.Shutdown(ctx); err != nil {
		slog.Error("HTTP server shutdown error", "error", err)
	}

	slog.Info("security-cron stopped")
}

// registerJob schedules job on scheduler and returns the same wrapped
// closure so callers can also invoke it once immediately (see
// RUN_SCANS_ON_STARTUP) without duplicating the context/timeout/error
// handling.
func registerJob(scheduler *cron.Cron, spec string, job func(context.Context) error) func() {
	wrapped := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := job(ctx); err != nil {
			slog.Error("cron job failed", "error", err)
		}
	}
	if _, err := scheduler.AddFunc(spec, wrapped); err != nil {
		slog.Error("invalid cron spec — job will not run", "spec", spec, "error", err)
	}
	return wrapped
}

func envString(key, fallback string) string {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	return value
}

func envStrings(keys []string, fallback string) string {
	for _, key := range keys {
		value := os.Getenv(key)
		if value != "" {
			return value
		}
	}
	return fallback
}

func envInt(key string, fallback int) int {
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
