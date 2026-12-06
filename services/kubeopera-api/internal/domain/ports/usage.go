package ports

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// UsageRepository stores metered app usage.
type UsageRepository interface {
	// RecordUsage stores samples; a window already recorded is left as it
	// is.
	RecordUsage(ctx context.Context, samples []models.UsageSample) error
	// UsageByAppDay totals a cloudspace's usage per app per UTC day in
	// [from, to), only ever for tenantID.
	UsageByAppDay(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) ([]models.UsageTotal, models.UsageCoverage, error)
	// Utilization returns reserved and used CPU and memory per time bucket in
	// [from, to), only ever for tenantID. With hostNamespace set it covers that
	// environment and groups by app; otherwise it groups by environment.
	Utilization(ctx context.Context, tenantID, cloudSpaceID, hostNamespace string, from, to time.Time, bucketSecs int) ([]models.UtilizationRow, error)
}

// VClusterNamespace is one Ready vCluster of a cloudspace and the host
// namespace its pods run in.
type VClusterNamespace struct {
	CRName        string
	HostNamespace string
}

// HostPod is a running pod on the host cluster with what it reserves.
// VirtualNamespace and AppName say which app it is, for pods synced out of
// a vCluster (empty for the vCluster's own pods).
type HostPod struct {
	// Name is the pod's name on the host, which metrics-server reports by.
	Name             string
	VirtualNamespace string
	AppName          string
	CPUCores         float64
	MemGB            float64
}

// HostVolume is a bound persistent volume claim on the host cluster, synced out
// of a vCluster. VirtualNamespace says which app it belongs to, since each app has
// a namespace of its own.
type HostVolume struct {
	VirtualNamespace string
	GB               float64
}

// PodUsage is what a pod is actually using right now, from metrics-server.
type PodUsage struct {
	CPUCores float64
	MemGB    float64
}

// PodUsageReader reads current usage of the pods in a host namespace, keyed by
// pod name. Optional: without it, only what pods reserve is metered.
type PodUsageReader interface {
	PodUsage(ctx context.Context, hostNamespace string) (map[string]PodUsage, error)
}

// HostPodLister reads a cloudspace's vClusters and their pods and disks on the host.
type HostPodLister interface {
	VClusterNamespaces(ctx context.Context, cloudSpaceID string) ([]VClusterNamespace, error)
	RunningPods(ctx context.Context, hostNamespace string) ([]HostPod, error)
	BoundVolumes(ctx context.Context, hostNamespace string) ([]HostVolume, error)
}
