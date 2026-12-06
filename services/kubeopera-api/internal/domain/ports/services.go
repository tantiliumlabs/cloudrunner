package ports

import (
	"context"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
)

// KubernetesService defines the interface for Kubernetes operations.
//
// CreateDeployment/UpdateDeployment/DeleteDeployment stay host-cluster-only:
// they're the dev/local fallback path used when app-controller/GitOps isn't
// configured (see AppService.CreateApp/UpdateApp/DeleteApp), never called
// once a real tenant vCluster is in play. The read/operate methods below
// take cloudSpaceID because a deployed app actually lives inside its
// tenant's vCluster, not the host cluster -- confirmed live: without
// resolving the right cluster, these silently looked in the wrong place
// and found nothing.
type KubernetesService interface {
	CreateDeployment(ctx context.Context, app *models.App) error
	GetDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error)
	UpdateDeployment(ctx context.Context, app *models.App) error
	DeleteDeployment(ctx context.Context, namespace, name string) error
	ScaleDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string, replicas int32) error
	RestartDeployment(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) error
	GetPods(ctx context.Context, cloudSpaceID, tenantCRName, namespace, appName string) ([]*corev1.Pod, error)
	GetEvents(ctx context.Context, cloudSpaceID, tenantCRName, namespace string) ([]corev1.Event, error)
	GetLogs(ctx context.Context, cloudSpaceID, tenantCRName, namespace, podName string, options LogOptions) ([]string, error)

	// ListVClusterPods/ListVClusterEvents span EVERY app's namespace inside
	// the tenant's vCluster (unlike GetPods/GetEvents above, which target
	// one app's own namespace) -- the tenant dashboard's Workloads/Home/
	// Performance views show pods across a whole vCluster at once, not one
	// app at a time. tenantCRName disambiguates which vCluster when a
	// CloudSpace owns more than one; empty resolves any Ready one.
	ListVClusterPods(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*corev1.Pod, error)
	ListVClusterEvents(ctx context.Context, cloudSpaceID, tenantCRName string) ([]corev1.Event, error)

	// ListVClusterDeployments/Services/Ingresses/PVCs/Jobs/CronJobs are the
	// same vCluster-wide, tenantCRName-disambiguated pattern as
	// ListVClusterPods, one per Kubernetes Workloads tab resource type.
	ListVClusterDeployments(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*appsv1.Deployment, error)
	ListVClusterServices(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*corev1.Service, error)
	ListVClusterIngresses(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*networkingv1.Ingress, error)
	ListVClusterPVCs(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*corev1.PersistentVolumeClaim, error)
	ListVClusterJobs(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*batchv1.Job, error)
	ListVClusterCronJobs(ctx context.Context, cloudSpaceID, tenantCRName string) ([]*batchv1.CronJob, error)

	// ListDeploymentRevisions reads one app's real rollout history straight
	// from Kubernetes -- the Deployment's own ReplicaSets, one per
	// pod-template change (image/port/env/resources), each carrying the
	// standard "deployment.kubernetes.io/revision" annotation. This is
	// deliberately NOT backed by Postgres: Kubernetes is already the
	// authoritative source for "what actually rolled out and when," and a
	// parallel DB copy could only drift from it. A scale-only change (no
	// pod-template change) never creates a new ReplicaSet, so this list is
	// automatically limited to genuine rollouts -- no separate "meaningful
	// change" heuristic is needed on this side.
	ListDeploymentRevisions(ctx context.Context, cloudSpaceID, tenantCRName, namespace, appName string) ([]DeploymentRevision, error)

	// GetRolloutStatus reads one app's Deployment rollout progress from its
	// tenant vCluster -- what CI/CD promotion waits on before declaring an
	// environment deployed. Returns (nil, nil) when the Deployment doesn't
	// exist yet (Flux hasn't applied it), which callers treat as "still
	// progressing", not an error.
	GetRolloutStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*RolloutStatus, error)
}

// BatchStatusReader reads the live status of background services that run
// to completion: a cron or on-demand job's CronJob, and a job-on-deploy
// Job. Optional: AppService type-asserts its KubernetesService for it, so
// a KubernetesService without it simply never syncs those apps. Both
// return nil, nil while the object doesn't exist yet. The returned app
// carries the live object's Image and, for a Job, its LiveRevision.
type BatchStatusReader interface {
	GetCronJobStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error)
	GetJobStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error)
}

// ManagedQueueReader reads a managed queue where it runs. Optional, like
// BatchStatusReader. GetStatefulSetStatus returns nil, nil while it doesn't exist
// yet; ManagedQueueURL returns "" until its Secret is there.
type ManagedQueueReader interface {
	GetStatefulSetStatus(ctx context.Context, cloudSpaceID, tenantCRName, namespace, name string) (*models.App, error)
	ManagedQueueURL(ctx context.Context, queue *models.App) (string, error)
}

// RolloutStatus is a Deployment's spec-vs-status rollout snapshot. A
// rollout of Image is complete when ObservedGeneration >= Generation and
// UpdatedReplicas == AvailableReplicas == TotalReplicas == DesiredReplicas
// -- i.e. no pod from an older ReplicaSet is still around.
type RolloutStatus struct {
	Image              string
	Generation         int64
	ObservedGeneration int64
	DesiredReplicas    int32
	TotalReplicas      int32
	UpdatedReplicas    int32
	AvailableReplicas  int32
	// ProgressDeadlineExceeded mirrors the Deployment controller's own
	// Progressing=False/ProgressDeadlineExceeded condition -- the rollout
	// has stalled (crash loop, image pull failure, unschedulable pods).
	ProgressDeadlineExceeded bool
	Message                  string
}

// DeploymentRevision is one ReplicaSet-backed rollout of an app, as read
// live from its tenant vCluster. RollbackTo (AppService/DeploymentHandler)
// reconstructs Configuration/Image straight from this struct's fields and
// pushes them through the normal crClient.UpdateKubeOperaApp CR-update path
// -- the same GitOps/Flux mechanism as any other edit, never a direct
// cluster mutation (which Flux would just overwrite on its next reconcile).
type DeploymentRevision struct {
	Revision  int              `json:"revision"`
	Image     string           `json:"image"`
	Port      int              `json:"port"`
	EnvVars   []models.EnvVar  `json:"env_vars,omitempty"`
	Resources models.Resources `json:"resources"`
	Replicas  int32            `json:"replicas"`
	CreatedAt time.Time        `json:"created_at"`
	IsCurrent bool             `json:"is_current"`
	// ChangeCause mirrors "kubectl.kubernetes.io/change-cause" -- almost
	// always empty today, since nothing in this pipeline sets it yet.
	// Surfaced as-is rather than fabricated.
	ChangeCause string `json:"change_cause,omitempty"`
}

type LogOptions struct {
	Since     string
	Tail      int
	Follow    bool
	Container string
}

// ArgoRolloutsService defines the interface for Argo Rollouts operations
type ArgoRolloutsService interface {
	GetCanaryStatus(ctx context.Context, namespace, name string) (*models.ActiveCanary, error)
	PromoteCanary(ctx context.Context, namespace, name string) error
	AbortCanary(ctx context.Context, namespace, name string) error
	PauseCanary(ctx context.Context, namespace, name string) error
	ResumeCanary(ctx context.Context, namespace, name string) error
	GetBlueGreenStatus(ctx context.Context, namespace, name string) (*models.BlueGreenStatus, error)
	SwitchBlueGreen(ctx context.Context, namespace, name string) error
}

// CacheService defines the interface for caching
type CacheService interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key string, value string, ttl int) error
	Delete(ctx context.Context, key string) error
	Clear(ctx context.Context, pattern string) error
}

// ErrAppNameTaken means the app's KubeOperaApp CR name is held by a
// different app. The CR lives in a host namespace named after the app alone,
// so two apps with the same name in different cloudspaces or environments
// collide. Each CR carries its app's ID in the kubeopera.io/app-id label;
// a CR without that label predates it and counts as the caller's.
var ErrAppNameTaken = errors.New("app name already used by another app on the platform")

// KubeOperaAppClient creates KubeOperaApp CRs so app-controller can GitOps-sync manifests.
//
// Every call that names an existing CR also takes the app's ID, and acts
// only on a CR that belongs to that app: Create and Update return
// ErrAppNameTaken, Delete leaves it alone, and status returns ErrAppNameTaken.
type KubeOperaAppClient interface {
	// CheckAppNameFree returns ErrAppNameTaken when another app already
	// holds this app's CR name, so a create can be refused before anything
	// is saved.
	CheckAppNameFree(ctx context.Context, app *models.App) error
	CreateKubeOperaApp(ctx context.Context, app *models.App, registry *RegistryCredentials) error
	UpdateKubeOperaApp(ctx context.Context, app *models.App) error
	DeleteKubeOperaApp(ctx context.Context, name, namespace, appID string) error
	GetKubeOperaAppStatus(ctx context.Context, name, namespace, appID string) (*KubeOperaAppStatus, error)
}

// RegistryCredentials carries a caller-supplied private registry username/
// password from the HTTP layer down to CRClient.CreateKubeOperaApp, which
// stores them in a host-cluster Secret (never in the DB, never in git --
// see cr_client.go's ensureRegistrySecret). nil means "no credentials
// given" -- the existing public-image path, unchanged.
type RegistryCredentials struct {
	Registry string
	Username string
	Password string
	// CopyFromApp, in CopyFromNamespace, reuses that app's pull secret, if it
	// has one, instead of the fields above. A service that takes its image
	// from an app can pull whatever that app can.
	CopyFromNamespace string
	CopyFromApp       string
}

// KubeOperaAppStatus is the KubeOperaApp CR's own status subresource --
// "Ready" here means app-controller pushed manifests and created Flux's
// GitRepository/Kustomization, NOT that the app is running and reachable.
// See AppHandler.GetDeployStatus for the composed status that actually
// checks that.
type KubeOperaAppStatus struct {
	Phase   string
	Message string
	GitPath string
	// Generation is the CR's current .metadata.generation (bumped by every
	// spec change); ObservedGeneration is the generation app-controller last
	// pushed to git (status.observedGeneration). Ready with
	// ObservedGeneration < Generation is the previous spec's Ready.
	Generation         int64
	ObservedGeneration int64
	// SpecImage is the image the CR currently asks for; Image is the image
	// of ObservedGeneration.
	SpecImage string
	Image     string
}

// MetricsService defines the interface for metrics collection
type MetricsService interface {
	RecordRequest(method, path string, status int, duration float64)
	RecordDeployment(appID string, strategy string, success bool)
	RecordCanaryPromotion(appID string, stage int)
	GetMetrics(ctx context.Context, appID string) (*models.Metrics, error)
}
