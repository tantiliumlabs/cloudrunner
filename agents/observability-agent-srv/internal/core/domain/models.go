package domain

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// TelemetrySnapshot represents a point-in-time aggregation of cluster observability data.
type TelemetrySnapshot struct {
	bun.BaseModel `bun:"table:telemetry_snapshots,alias:ts"`

	ID        string    `bun:"id,pk"           json:"id"`
	ClusterID string    `bun:"cluster_id,notnull" json:"cluster_id"`
	Source    string    `bun:"source,notnull"  json:"source"` // k8s-monitor, security-api, cicd-gateway
	Timestamp time.Time `bun:"timestamp,notnull" json:"timestamp"`

	// Compute metrics
	CPUUsagePct    float64 `bun:"cpu_usage_pct"    json:"cpu_usage_pct"`
	MemoryUsagePct float64 `bun:"memory_usage_pct" json:"memory_usage_pct"`
	PodCount       int     `bun:"pod_count"        json:"pod_count"`
	FailedPodCount int     `bun:"failed_pod_count" json:"failed_pod_count"`
	NodeCount      int     `bun:"node_count"       json:"node_count"`
	ReadyNodeCount int     `bun:"ready_node_count" json:"ready_node_count"`
	CrashLoopCount int     `bun:"crash_loop_count" json:"crash_loop_count"`

	// Network & API server
	APIServerLatencyMs float64 `bun:"api_server_latency_ms" json:"api_server_latency_ms"`
	NetworkRxBytesPS   float64 `bun:"network_rx_bytes_ps"   json:"network_rx_bytes_ps"`
	NetworkTxBytesPS   float64 `bun:"network_tx_bytes_ps"   json:"network_tx_bytes_ps"`

	// Health score (0-100)
	HealthScore float64 `bun:"health_score" json:"health_score"`

	// Security posture score (0-100, from security-api)
	SecurityScore float64 `bun:"security_score" json:"security_score"`

	// CI/CD signals
	PipelineSuccessRate float64 `bun:"pipeline_success_rate" json:"pipeline_success_rate"`
	ActiveIncidents     int     `bun:"active_incidents"      json:"active_incidents"`

	// Cost (USD/hr)
	EstimatedCostUSDHr float64 `bun:"estimated_cost_usd_hr" json:"estimated_cost_usd_hr"`

	CreatedAt time.Time `bun:"created_at,notnull" json:"created_at"`
}

// LogEntry captures a significant cluster log event.
type LogEntry struct {
	bun.BaseModel `bun:"table:log_entries,alias:le"`

	ID          string    `bun:"id,pk"            json:"id"`
	ClusterID   string    `bun:"cluster_id,notnull" json:"cluster_id"`
	Namespace   string    `bun:"namespace"        json:"namespace"`
	PodName     string    `bun:"pod_name"         json:"pod_name"`
	Container   string    `bun:"container"        json:"container"`
	Level       string    `bun:"level"            json:"level"` // error, warn, info
	Message     string    `bun:"message"          json:"message"`
	Timestamp   time.Time `bun:"timestamp,notnull" json:"timestamp"`
	CreatedAt   time.Time `bun:"created_at,notnull" json:"created_at"`
}

// ClusterEvent captures a Kubernetes event of interest.
type ClusterEvent struct {
	bun.BaseModel `bun:"table:cluster_events,alias:ce"`

	ID         string    `bun:"id,pk"             json:"id"`
	ClusterID  string    `bun:"cluster_id,notnull" json:"cluster_id"`
	Namespace  string    `bun:"namespace"         json:"namespace"`
	Kind       string    `bun:"kind"              json:"kind"`   // Pod, Node, Deployment
	Name       string    `bun:"name"              json:"name"`
	Reason     string    `bun:"reason"            json:"reason"` // OOMKilled, BackOff, Evicted
	Message    string    `bun:"message"           json:"message"`
	Count      int       `bun:"count"             json:"count"`
	FirstSeen  time.Time `bun:"first_seen,notnull" json:"first_seen"`
	LastSeen   time.Time `bun:"last_seen,notnull"  json:"last_seen"`
	CreatedAt  time.Time `bun:"created_at,notnull" json:"created_at"`
}

// TelemetryPublishMessage is the RabbitMQ payload for observability.telemetry exchange.
type TelemetryPublishMessage struct {
	SnapshotID string            `json:"snapshot_id"`
	ClusterID  string            `json:"cluster_id"`
	Timestamp  time.Time         `json:"timestamp"`
	Snapshot   TelemetrySnapshot `json:"snapshot"`
	Events     []ClusterEvent    `json:"events,omitempty"`
}

func NewTelemetrySnapshot(clusterID, source string) *TelemetrySnapshot {
	return &TelemetrySnapshot{
		ID:        uuid.New().String(),
		ClusterID: clusterID,
		Source:    source,
		Timestamp: time.Now().UTC(),
		CreatedAt: time.Now().UTC(),
	}
}

func NewLogEntry(clusterID string) *LogEntry {
	return &LogEntry{
		ID:        uuid.New().String(),
		ClusterID: clusterID,
		Timestamp: time.Now().UTC(),
		CreatedAt: time.Now().UTC(),
	}
}

func NewClusterEvent(clusterID string) *ClusterEvent {
	return &ClusterEvent{
		ID:        uuid.New().String(),
		ClusterID: clusterID,
		FirstSeen: time.Now().UTC(),
		LastSeen:  time.Now().UTC(),
		CreatedAt: time.Now().UTC(),
	}
}
