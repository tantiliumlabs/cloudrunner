package domain

import (
	"errors"
	"time"
)

// AnomalyEvent is an anomaly anomaly-detector hands over for an automatic
// run (AG-9). It replaces the analysis-agent insights feed.
type AnomalyEvent struct {
	AnomalyID string  `json:"anomaly_id"`
	ClusterID string  `json:"cluster_id"`
	Namespace string  `json:"namespace"`
	Resource  string  `json:"resource"`
	Metric    string  `json:"metric"`
	Value     float64 `json:"value"`
	Baseline  float64 `json:"baseline"`
	ZScore    float64 `json:"z_score"`
	Severity  string  `json:"severity"` // low | medium | high | critical
	Message   string  `json:"message,omitempty"`
	// SuggestedAction is the detector's own guess (restart_pod, cordon_node,
	// scale_deployment, notify). The run treats it as a hint only.
	SuggestedAction string    `json:"suggested_action,omitempty"`
	DetectedAt      time.Time `json:"detected_at"`
}

// ErrOwnerUnknown means a namespace looks like a tenant's vCluster but no
// tenant is known for it, so no run is started (it must not run with
// platform scope, nor spend against the wrong budget).
var ErrOwnerUnknown = errors.New("no tenant is known for this namespace")
