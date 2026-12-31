package config

import (
	"fmt"
	"os"
	"strconv"
)

type Config struct {
	Port        string
	Environment string
	LogLevel    string
	DBHost      string
	DBPort      string
	DBUser      string
	DBPassword  string
	DBName      string
	DBSSLMode   string
	// DBSearchPath scopes this service to its own schema in the shared
	// "kubeopera" database (the same main-DB-plus-per-service-schema
	// pattern auth-service/billing-service already use), falling through
	// to public for anything not (yet) schema-qualified.
	DBSearchPath        string
	RedisHost           string
	RedisPort           string
	RedisPassword       string
	RedisDB             int
	JWTSecret           string
	AuthJWTAccessSecret string
	JWTExpiration       string

	// GitOps / app-controller integration
	AppControllerEnabled bool
	FluxGitURL           string
	FluxGitBranch        string
	FluxGitSecretRef     string
	// FluxGitSecretNamespace is where fleet-git-credentials actually lives
	// on the HOST cluster (kubeopera-system, per tenant-controller's Stage 0
	// provisioning) -- distinct from Flux's own in-vCluster secretRef
	// lookup (always same-namespace-as-the-GitRepository, no namespace
	// field exists for that). This is app-controller's OWN host-cluster
	// git push client's lookup namespace (internal/git/client.go's
	// resolveAuth); left unset it silently falls back to "default" and
	// every push fails with "secret default/fleet-git-credentials not
	// found" -- confirmed live.
	FluxGitSecretNamespace string
	FluxTargetNamespace    string
	FluxInterval           string

	// HostClusterGitOpsRepoURL is Cluster Management Tier 1's default
	// target when connecting a cluster and no explicit repo is given --
	// the platform's own GitOps repo (HOST_CLUSTER_GITOPS_REPO_URL; when
	// unset, connecting a cluster requires an explicit repo). Distinct from FluxGitURL above (kubeopera-tenant-apps, a
	// different repo, SSH-authenticated) -- gitops-iac authenticates via
	// HTTPS username+password (confirmed live against the real
	// flux-system/flux-system Secret), which is why
	// ensureGitOpsCredentialsSecret copies that Secret's data rather than
	// reusing FluxGitSecretRef's SSH-shaped one.
	HostClusterGitOpsRepoURL string

	// Auth service for CloudSpace provisioning
	AuthServiceBaseURL string
	// Gates auth-service's POST /internal/registry-credentials/{tenantID}
	// (self-hosted-registry per-tenant credential provisioning, Phase 9
	// Stage 5) -- must match auth-service's own INTERNAL_API_KEY.
	AuthServiceInternalAPIKey string

	// Namespace Tenant CRs (vCluster provisioning requests) are created in
	TenantNamespace string

	// HostClusterRegion is the region a ready cluster with no recorded
	// region (e.g. the self-registered host) is treated as running in, for
	// GET /regions. Defaults to London.
	HostClusterRegion string
	// PricingConfigPath points at a JSON file overriding the app pricing
	// rates (see internal/domain/pricing.Rates). Empty uses the defaults.
	PricingConfigPath string

	// RabbitMQURL enables publishing app.deployed events on the shared
	// RabbitMQ. Empty disables publishing (deploy events are still stored
	// and served from /internal/v1/deploy-events).
	RabbitMQURL string
	// AppEventsExchange is the topic exchange kubeopera-api publishes on.
	AppEventsExchange string
	// AppHealthSignals "on" watches every running app's pods and publishes
	// app.signal on AppEventsExchange when one goes bad or recovers (needs
	// RabbitMQURL). Anything else keeps it off.
	AppHealthSignals string
	// AppHealthIntervalSecs is how often the watcher looks at each app.
	AppHealthIntervalSecs int
	// IncidentRemediations "on" serves the internal routes incident-manager
	// uses to apply and verify approved incident fixes.
	IncidentRemediations string
	// BuildLogStream "on" serves GET /builds/{id}/logs/stream (SSE).
	BuildLogStream string
	// DomainStatus "on" serves GET /apps/{appId}/domain/status.
	DomainStatus string
	// CostMetering "on" records what every app reserves each
	// CostMeterIntervalSecs and serves GET /cloudspaces/{id}/spend.
	CostMetering          string
	CostMeterIntervalSecs int
	// BudgetAlerts "on" emails tenants as a cloudspace approaches its budget
	// cap. Needs CostMetering, the auth-service internal key and an email
	// sender (XeniaBaseURL or SMTP).
	BudgetAlerts string
	// XeniaBaseURL is an optional notification service that accepts
	// POST {base}/send. When it is empty, email goes out over SMTP.
	XeniaBaseURL string
	// XeniaAPIKey is this service's Xenia key, sent as X-API-Key.
	XeniaAPIKey string
	// SMTP settings for email when no notification service is configured.
	SMTPHost     string
	SMTPPort     string
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
	// TenantAppURL is linked from budget emails. Optional.
	TenantAppURL string
	// AppsDomainSuffix is the zone default app addresses live under
	// (APPS_DOMAIN_SUFFIX, e.g. apps.example.com).
	AppsDomainSuffix string
	// ClusterRegistryHost is the self-hosted registry host:port
	// (CLUSTER_REGISTRY_HOST). Must equal build-service's value.
	ClusterRegistryHost string
	// UptimeProbes "on" checks every running web app's address each minute
	// and serves GET /cloudspaces/{id}/report. Needs CostMetering for spend.
	UptimeProbes string
	// PrometheusURL, when set, serves GET /cloudspaces/{id}/monitoring/metrics
	// from named queries pinned to the tenant's namespaces, e.g.
	// http://kube-prometheus-stack-prometheus.monitoring:9090.
	PrometheusURL string
	// LokiURL, when set, serves GET /cloudspaces/{id}/monitoring/logs, pinned
	// to the tenant's namespaces, e.g. http://loki.monitoring:3100.
	LokiURL string
	// AppSLOs "on" serves tenant SLOs, samples them hourly and sends burn
	// alerts (as incidents when APP_HEALTH_SIGNALS is on, and by email via
	// XENIA_BASE_URL). Without PROMETHEUS_URL only address checks count.
	AppSLOs string
	// AppAlerts "on" serves tenant alert rules and channels and checks the
	// rules every minute. Without PROMETHEUS_URL only app_down is checked,
	// and without an email sender there are no email channels.
	AppAlerts string
	// AlertChannelKey (32 bytes in base64) encrypts Slack and webhook URLs.
	// Empty leaves those two kinds of channel off.
	AlertChannelKey string
	// New environments' vCluster control-plane size and the allowance for
	// their own pods (Flux, KEDA, DNS) counted against an app quota.
	VClusterControlPlaneCPU    string
	VClusterControlPlaneMemory string
	VClusterSystemCPU          string
	VClusterSystemMemory       string

	// EntitlementsBaseURL is an optional entitlements API that returns a
	// tenant's plan limits and features (GET {base}/api/v1/entitlements).
	// Empty disables enforcement: every tenant is unlimited.
	// BILLING_SERVICE_BASE_URL is read as a fallback.
	EntitlementsBaseURL string

	// Incident manager for active incidents proxy
	IncidentManagerBaseURL string

	// cicd-gateway: this service is the trusted, tenant-aware gateway in
	// front of it for all pipeline CRUD -- cicd-gateway itself has no
	// JWT-parsing capability and trusts whichever tenant_id this service
	// asserts, using CicdGatewayAPIKey as its own internal credential
	// (never forwarded to or exposed in the browser).
	CicdGatewayBaseURL string
	CicdGatewayAPIKey  string

	// build-service: same trusted-gateway shape as cicd-gateway above --
	// this service resolves tenant_id from the caller's JWT and asserts
	// it explicitly on every internal call.
	BuildServiceBaseURL string
	BuildServiceAPIKey  string

	// workflow-manager: Argo workflow aggregation + data pipelines. Same
	// trusted-gateway shape -- this service asserts tenant, admin flag,
	// role and actor from the caller's JWT on every call.
	WorkflowManagerBaseURL string
	WorkflowManagerAPIKey  string

	// InternalAPIKey authenticates service-to-service calls into
	// /internal/v1/* (build-service's CI/CD deploy step setting an app's
	// image and polling its rollout). Empty disables those routes entirely.
	InternalAPIKey string

	// GitHub App tenants connect repositories through (the github-app
	// Secret). GitHub connect is off unless all five are set; the client
	// ID and secret verify who completed an install.
	GitHubAppID           string
	GitHubAppSlug         string
	GitHubAppPrivateKey   string
	GitHubAppClientID     string
	GitHubAppClientSecret string

	// SecretEnvVars "sealed" stores secret variables sealed for the Sealed
	// Secrets controller (fetched from SealedSecretsCertURL) instead of as
	// given. Anything else keeps today's behaviour.
	SecretEnvVars        string
	SealedSecretsCertURL string

	// BackgroundServices "on" accepts apps of the background kinds
	// (worker, cron, job, job-on-deploy) on POST /apps. Anything else
	// accepts web apps only, as before.
	BackgroundServices string
	// QueueWorkers "on" also accepts queue workers. The gitops CRD with
	// scaledObject must be deployed first, or the API server prunes the field.
	QueueWorkers string
	// ManagedQueues "on" also accepts managed RabbitMQ queues.
	ManagedQueues string
}

// GitHubAppConfigured reports whether GitHub connect can be turned on.
func (c *Config) GitHubAppConfigured() bool {
	return c.GitHubAppID != "" && c.GitHubAppSlug != "" && c.GitHubAppPrivateKey != "" &&
		c.GitHubAppClientID != "" && c.GitHubAppClientSecret != ""
}

func Load() (*Config, error) {
	cfg := &Config{
		Port:                getEnv("PORT", "8080"),
		Environment:         getEnv("ENVIRONMENT", "development"),
		LogLevel:            getEnv("LOG_LEVEL", "info"),
		DBHost:              getEnv("DB_HOST", "localhost"),
		DBPort:              getEnv("DB_PORT", "5432"),
		DBUser:              getEnv("DB_USER", "kubeopera"),
		DBPassword:          getEnv("DB_PASSWORD", ""),
		DBName:              getEnv("DB_NAME", "kubeopera"),
		DBSSLMode:           getEnv("DB_SSLMODE", "disable"),
		DBSearchPath:        getEnv("DB_SEARCH_PATH", "kubeopera_api,public"),
		RedisHost:           getEnv("REDIS_HOST", "localhost"),
		RedisPort:           getEnv("REDIS_PORT", "6379"),
		RedisPassword:       getEnv("REDIS_PASSWORD", ""),
		RedisDB:             getEnvInt("REDIS_DB", 0),
		JWTSecret:           getEnv("JWT_SECRET", ""),
		AuthJWTAccessSecret: getEnv("AUTH_JWT_ACCESS_SECRET", getEnv("JWT_ACCESS_SECRET", "")),
		JWTExpiration:       getEnv("JWT_EXPIRATION", "24h"),

		AppControllerEnabled:       getEnv("APP_CONTROLLER_ENABLED", "false") == "true",
		FluxGitURL:                 getEnv("FLUX_GIT_URL", ""),
		FluxGitBranch:              getEnv("FLUX_GIT_BRANCH", "main"),
		FluxGitSecretRef:           getEnv("FLUX_GIT_SECRET_REF", "fleet-git-credentials"),
		HostClusterGitOpsRepoURL:   getEnv("HOST_CLUSTER_GITOPS_REPO_URL", ""),
		FluxGitSecretNamespace:     getEnv("FLUX_GIT_SECRET_NAMESPACE", "kubeopera-system"),
		FluxTargetNamespace:        getEnv("FLUX_TARGET_NAMESPACE", "production"),
		FluxInterval:               getEnv("FLUX_INTERVAL", "5m"),
		AuthServiceBaseURL:         getEnv("AUTH_SERVICE_BASE_URL", "http://localhost:8082"),
		AuthServiceInternalAPIKey:  getEnv("AUTH_SERVICE_INTERNAL_API_KEY", ""),
		TenantNamespace:            getEnv("TENANT_NAMESPACE", "kubeopera-system"),
		HostClusterRegion:          getEnv("HOST_CLUSTER_REGION", "eu-west-2"),
		PricingConfigPath:          getEnv("PRICING_CONFIG_PATH", ""),
		RabbitMQURL:                getEnv("RABBITMQ_URL", ""),
		AppEventsExchange:          getEnv("APP_EVENTS_EXCHANGE", "apps.events"),
		AppHealthSignals:           getEnv("APP_HEALTH_SIGNALS", ""),
		AppHealthIntervalSecs:      getEnvInt("APP_HEALTH_INTERVAL_SECS", 60),
		IncidentRemediations:       getEnv("INCIDENT_REMEDIATIONS", ""),
		BuildLogStream:             getEnv("BUILD_LOG_STREAM", ""),
		DomainStatus:               getEnv("DOMAIN_STATUS", ""),
		CostMetering:               getEnv("COST_METERING", ""),
		BudgetAlerts:               getEnv("BUDGET_ALERTS", ""),
		XeniaBaseURL:               getEnv("XENIA_BASE_URL", ""),
		XeniaAPIKey:                getEnv("XENIA_API_KEY", ""),
		SMTPHost:                   getEnv("SMTP_HOST", ""),
		SMTPPort:                   getEnv("SMTP_PORT", "587"),
		SMTPUsername:               getEnv("SMTP_USERNAME", ""),
		SMTPPassword:               getEnv("SMTP_PASSWORD", ""),
		SMTPFrom:                   getEnv("SMTP_FROM", ""),
		TenantAppURL:               getEnv("TENANT_APP_URL", ""),
		AppsDomainSuffix:           getEnv("APPS_DOMAIN_SUFFIX", ""),
		ClusterRegistryHost:        getEnv("CLUSTER_REGISTRY_HOST", ""),
		UptimeProbes:               getEnv("UPTIME_PROBES", ""),
		VClusterControlPlaneCPU:    getEnv("VCLUSTER_CP_CPU", "1"),
		VClusterControlPlaneMemory: getEnv("VCLUSTER_CP_MEMORY", "2Gi"),
		VClusterSystemCPU:          getEnv("VCLUSTER_SYSTEM_CPU", "750m"),
		VClusterSystemMemory:       getEnv("VCLUSTER_SYSTEM_MEMORY", "768Mi"),
		PrometheusURL:              getEnv("PROMETHEUS_URL", ""),
		LokiURL:                    getEnv("LOKI_URL", ""),
		AppSLOs:                    getEnv("APP_SLOS", ""),
		AppAlerts:                  getEnv("APP_ALERTS", ""),
		AlertChannelKey:            getEnv("ALERT_CHANNEL_KEY", ""),
		CostMeterIntervalSecs:      getEnvInt("COST_METER_INTERVAL_SECS", 300),
		IncidentManagerBaseURL:     getEnv("INCIDENT_MANAGER_BASE_URL", ""),
		CicdGatewayBaseURL:         getEnv("CICD_GATEWAY_BASE_URL", "http://localhost:8087"),
		CicdGatewayAPIKey:          getEnv("CICD_GATEWAY_API_KEY", ""),
		BuildServiceBaseURL:        getEnv("BUILD_SERVICE_BASE_URL", "http://localhost:8098"),
		BuildServiceAPIKey:         getEnv("BUILD_SERVICE_API_KEY", ""),
		WorkflowManagerBaseURL:     getEnv("WORKFLOW_MANAGER_BASE_URL", "http://localhost:8120"),
		WorkflowManagerAPIKey:      getEnv("WORKFLOW_MANAGER_API_KEY", ""),
		InternalAPIKey:             getEnv("INTERNAL_API_KEY", ""),
		EntitlementsBaseURL:        getEnv("ENTITLEMENTS_BASE_URL", getEnv("BILLING_SERVICE_BASE_URL", "")),
		GitHubAppID:                getEnv("GITHUB_APP_ID", ""),
		GitHubAppSlug:              getEnv("GITHUB_APP_SLUG", ""),
		GitHubAppPrivateKey:        getEnv("GITHUB_APP_PRIVATE_KEY", ""),
		GitHubAppClientID:          getEnv("GITHUB_APP_CLIENT_ID", ""),
		GitHubAppClientSecret:      getEnv("GITHUB_APP_CLIENT_SECRET", ""),
		SecretEnvVars:              getEnv("SECRET_ENV_VARS", ""),
		SealedSecretsCertURL:       getEnv("SEALED_SECRETS_CERT_URL", "http://sealed-secrets.sealed-secrets.svc:8080/v1/cert.pem"),
		BackgroundServices:         getEnv("BACKGROUND_SERVICES", ""),
		QueueWorkers:               getEnv("QUEUE_WORKERS", ""),
		ManagedQueues:              getEnv("MANAGED_QUEUES", ""),
	}

	if cfg.JWTSecret == "" {
		return nil, fmt.Errorf("JWT_SECRET is required")
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if value := os.Getenv(key); value != "" {
		if intVal, err := strconv.Atoi(value); err == nil {
			return intVal
		}
	}
	return fallback
}
