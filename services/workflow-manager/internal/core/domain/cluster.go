package domain

import (
	"time"

	"github.com/uptrace/bun"
)

// RegisteredCluster is one row of kubeopera-api's cluster registry, as its
// internal endpoint returns it.
type RegisteredCluster struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Provider         string `json:"provider"`
	Region           string `json:"region"`
	IsHost           bool   `json:"is_host"`
	Status           string `json:"status"`
	KubeconfigSecret string `json:"kubeconfig_secret"`
	// ClusterUID is a self-registered cluster's kube-system namespace UID.
	ClusterUID string `json:"cluster_uid"`
}

// WorkflowCluster is a watched cluster's Argo status (workflow_clusters).
type WorkflowCluster struct {
	bun.BaseModel `bun:"table:workflow_clusters"`

	ClusterID     string     `bun:"cluster_id,pk" json:"cluster_id"`
	Name          string     `bun:"name,notnull" json:"name"`
	Provider      string     `bun:"provider,notnull" json:"provider"`
	Region        string     `bun:"region,notnull" json:"region"`
	IsHost        bool       `bun:"is_host,notnull" json:"is_host"`
	ArgoDetected  bool       `bun:"argo_detected,notnull" json:"argo_detected"`
	ArgoServerRef string     `bun:"argo_server_ref,notnull" json:"argo_server_ref,omitempty"`
	Watching      bool       `bun:"watching,notnull" json:"watching"`
	Error         string     `bun:"error,notnull" json:"error,omitempty"`
	LastSyncedAt  *time.Time `bun:"last_synced_at" json:"last_synced_at,omitempty"`
	UpdatedAt     time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// ArgoDiscovery is what probing a cluster found.
type ArgoDiscovery struct {
	Detected bool
	// ServerRef locates argo-server for the service proxy:
	// "<namespace>/<service>:<port>", empty when none was found.
	ServerRef string
}
