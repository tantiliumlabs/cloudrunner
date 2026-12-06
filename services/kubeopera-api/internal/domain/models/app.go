package models

import "time"

// creatingTimeout bounds how long an app can plausibly still be "creating"
// before it's more likely CR creation silently failed at birth (see
// AppService.CreateApp's non-fatal crClient error path) than genuinely
// still deploying.
const creatingTimeout = 15 * time.Minute

type App struct {
	ID                 string              `json:"id"`
	Name               string              `json:"name"`
	Status             AppStatus           `json:"status"`
	Health             HealthStatus        `json:"health"`
	CreatedAt          time.Time           `json:"created_at"`
	UpdatedAt          time.Time           `json:"updated_at"`
	Cluster            string              `json:"cluster"`
	Namespace          string              `json:"namespace"`
	Version            string              `json:"version"`
	Image              string              `json:"image"`
	Replicas           Replicas            `json:"replicas"`
	Source             Source              `json:"source"`
	Configuration      Configuration       `json:"configuration"`
	DeploymentStrategy *DeploymentStrategy `json:"deployment_strategy,omitempty"`
	TenantID           string              `json:"tenant_id,omitempty"`
	CloudSpaceID       string              `json:"cloud_space_id,omitempty"`
	// TenantCRName pins this app to one specific Tenant CR (by its
	// Kubernetes object name) when its CloudSpace owns more than one
	// vCluster -- empty means "resolve any Ready vCluster for
	// CloudSpaceID", the pre-existing, non-deterministic-when-ambiguous
	// behavior, kept as the fallback for apps created before this field
	// existed.
	TenantCRName        string `json:"tenant_cr_name,omitempty"`
	DomainType          string `json:"domain_type,omitempty"`
	BusinessDescription string `json:"business_description,omitempty"`
	// Kind is fixed at creation; empty (rows from before kinds existed)
	// means web. Workload is set for every kind except web. See workload.go.
	Kind     AppKind   `json:"kind,omitempty"`
	Workload *Workload `json:"workload,omitempty"`
	// LiveRevision is set only on an app read from the cluster: the
	// WorkloadRevision a job-on-deploy Job was built from. See workload.go.
	LiveRevision string `json:"-"`
}

type AppStatus string

const (
	AppStatusRunning  AppStatus = "running"
	AppStatusStopped  AppStatus = "stopped"
	AppStatusCreating AppStatus = "creating"
	AppStatusError    AppStatus = "error"
	// AppStatusDeploying is a still-converging Deployment (replicas
	// scheduled but not yet all available) with no genuine failure signal
	// -- distinct from AppStatusError, which now means a real problem
	// (e.g. the Deployment's own ReplicaFailure condition). Every normal
	// rollout passes through this state for a few seconds; labeling that
	// "error" was misleading enough to flash a false failure in the
	// dashboard on every single deploy.
	AppStatusDeploying AppStatus = "deploying"
	// Background services (cron, job, job-on-deploy) have no replicas to
	// count: a CronJob is scheduled or paused between runs, and a
	// job-on-deploy Job ends succeeded, failed or, if someone stopped it,
	// cancelled.
	AppStatusScheduled AppStatus = "scheduled"
	AppStatusPaused    AppStatus = "paused"
	AppStatusSucceeded AppStatus = "succeeded"
	AppStatusFailed    AppStatus = "failed"
	AppStatusCancelled AppStatus = "cancelled"
)

type HealthStatus string

const (
	HealthHealthy   HealthStatus = "healthy"
	HealthDegraded  HealthStatus = "degraded"
	HealthUnhealthy HealthStatus = "unhealthy"
)

type Replicas struct {
	Current   int `json:"current"`
	Desired   int `json:"desired"`
	Available int `json:"available"`
	Ready     int `json:"ready"`
}

type Source struct {
	Type       SourceType `json:"type"`
	Repository string     `json:"repository"`
	Branch     string     `json:"branch"`
	Commit     string     `json:"commit"`
	Registry   string     `json:"registry"`
	ImageName  string     `json:"image_name"`
	ImageTag   string     `json:"image_tag"`
}

type SourceType string

const (
	SourceTypeGitHub   SourceType = "github"
	SourceTypeRegistry SourceType = "registry"
	// SourceTypeApp takes the image from another app (Workload.SourceAppID).
	SourceTypeApp SourceType = "app"
)

type Configuration struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Domain   string `json:"domain"`
	TLS      bool   `json:"tls"`
	// TLSIssuer names the cert-manager ClusterIssuer to annotate the app's
	// Ingress with (e.g. "letsencrypt-prod-dns"). Empty means "use the
	// platform default" -- see appToCRSpec.
	TLSIssuer    string       `json:"tls_issuer,omitempty"`
	Resources    Resources    `json:"resources"`
	Autoscaling  Autoscaling  `json:"autoscaling"`
	EnvVars      []EnvVar     `json:"env_vars"`
	HealthChecks HealthChecks `json:"health_checks"`
}

type Resources struct {
	Requests ResourceSpec `json:"requests"`
	Limits   ResourceSpec `json:"limits"`
}

type ResourceSpec struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

type Autoscaling struct {
	Enabled      bool `json:"enabled"`
	Min          int  `json:"min"`
	Max          int  `json:"max"`
	CPUTarget    int  `json:"cpu_target"`
	MemoryTarget int  `json:"memory_target"`
}

type EnvVar struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	IsSecret bool   `json:"is_secret"`
	// Sealed is the value encrypted for the cluster's Sealed Secrets
	// controller (base64), set instead of Value for a secret once secret
	// storage is on (SECRET_ENV_VARS=sealed). Only that controller can
	// decrypt it, so it is safe to store and return; the app reads the
	// value from a Secret, never from its manifest. See env_secret.go.
	Sealed string `json:"sealed,omitempty"`
}

type HealthChecks struct {
	Liveness  HealthCheck `json:"liveness"`
	Readiness HealthCheck `json:"readiness"`
}

type HealthCheck struct {
	Path         string `json:"path"`
	InitialDelay int    `json:"initial_delay"`
	Period       int    `json:"period"`
}

func (a *App) CanBeDeleted() bool {
	return a.Status != AppStatusCreating
}

// IsStuckCreating reports whether an app has been "creating" long enough
// that CanBeDeleted's guard should no longer block it -- without this, an
// app whose CR creation failed at birth has no live Deployment for
// AppService.getAppSynced to ever observe, so its status would stay
// "creating" (and CanBeDeleted false) forever.
func (a *App) IsStuckCreating(now time.Time) bool {
	return a.Status == AppStatusCreating && now.Sub(a.CreatedAt) > creatingTimeout
}

func (a *App) IsHealthy() bool {
	return a.Health == HealthHealthy
}

func (a *App) UpdateVersion(version string) {
	a.Version = version
	a.UpdatedAt = time.Now()
}
