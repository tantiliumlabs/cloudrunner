package models

import "time"

// Cluster is a Kubernetes cluster KubeOpera knows about -- today, only the
// host cluster it's running in (via self-registration); connecting an
// existing cluster or provisioning a new one are later additions that reuse
// this same table (source/status/kubeconfig_secret/host_cluster_ref are
// already shaped for those cases even though nothing populates them yet).
type Cluster struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Provider          string    `json:"provider"`
	Region            string    `json:"region"`
	Source            string    `json:"source"`
	IsHost            bool      `json:"is_host"`
	Status            string    `json:"status"`
	KubernetesVersion string    `json:"kubernetes_version"`
	NodeCount         int       `json:"node_count"`
	ReadyNodeCount    int       `json:"ready_node_count"`
	KubeconfigSecret  string    `json:"-"` // internal-only: a Secret name, never the kubeconfig itself, never serialized to API responses
	HostClusterRef    string    `json:"host_cluster_ref,omitempty"`
	ClusterUID        string    `json:"-"` // internal fingerprint used for idempotent self-registration, not user-facing
	Message           string    `json:"message,omitempty"`
	CreatedBy         string    `json:"created_by,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`

	// TenantID owns a workload cluster; empty for platform clusters.
	TenantID string `json:"tenant_id,omitempty"`
	// Purpose is ClusterPurposePlatform or ClusterPurposeWorkload.
	Purpose string `json:"purpose"`
	// IsTKS marks the Tantilium Kubernetes Service host cluster, where
	// environments run unless placed on a tenant's own cluster.
	IsTKS bool `json:"is_tks"`
}

const (
	ClusterSourceSelfRegistered     = "self_registered"
	ClusterSourceConnectedExisting  = "connected_existing"
	ClusterSourceProvisionedVanilla = "provisioned_vanilla"
	ClusterSourceProvisionedEKS     = "provisioned_eks"
)

// What a cluster is for (clusters.purpose).
const (
	// ClusterPurposePlatform runs, or receives, the platform itself.
	ClusterPurposePlatform = "platform"
	// ClusterPurposeWorkload is tenant-owned and hosts that tenant's vClusters.
	ClusterPurposeWorkload = "workload"
)

const (
	ClusterStatusPending  = "pending"
	ClusterStatusReady    = "ready"
	ClusterStatusDegraded = "degraded"
	ClusterStatusFailed   = "failed"
)
