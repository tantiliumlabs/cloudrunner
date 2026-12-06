package handler

import "time"

// NodeResponse is the REST representation of a node
type NodeResponse struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	State        string            `json:"state"`
	CloudProvider string           `json:"cloud_provider"`
	InstanceID   string            `json:"instance_id"`
	InstanceType string            `json:"instance_type"`
	Zone         string            `json:"zone"`
	TotalResources  ResourceDTO    `json:"total_resources"`
	AllocatedResources ResourceDTO `json:"allocated_resources"`
	UtilizationPct float64         `json:"utilization_pct"`
	Pods         []string          `json:"pods"`
	Labels       map[string]string `json:"labels"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// ResourceDTO represents resource quantities
type ResourceDTO struct {
	CPUMillis    int64 `json:"cpu_millis"`
	MemoryBytes  int64 `json:"memory_bytes"`
	StorageBytes int64 `json:"storage_bytes"`
	GPUs         int32 `json:"gpus"`
}

// ScalingEventResponse is the REST representation of a scaling event
type ScalingEventResponse struct {
	ID           string     `json:"id"`
	ClusterID    string     `json:"cluster_id"`
	EventType    string     `json:"event_type"`
	Status       string     `json:"status"`
	NodesAdded   int        `json:"nodes_added"`
	NodesRemoved int        `json:"nodes_removed"`
	Reason       string     `json:"reason"`
	SavingsUSD   float64    `json:"savings_usd"`
	CreatedAt    time.Time  `json:"created_at"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
}

// SchedulingDecisionResponse is the REST representation of a scheduling decision
type SchedulingDecisionResponse struct {
	ID            string             `json:"id"`
	ClusterID     string             `json:"cluster_id"`
	PodName       string             `json:"pod_name"`
	Namespace     string             `json:"namespace"`
	SelectedNode  string             `json:"selected_node"`
	WorkloadClass string             `json:"workload_class"`
	TotalScore    float64            `json:"total_score"`
	Dimensions    map[string]float64 `json:"dimensions"`
	Rationale     string             `json:"rationale"`
	CreatedAt     time.Time          `json:"created_at"`
}

// DrainNodeRequest is the body for POST /api/v1/nodes/{id}/drain
type DrainNodeRequest struct {
	GracePeriodSeconds int  `json:"grace_period_seconds"`
	Force              bool `json:"force"`
}

// SimulateRequest is the body for POST /api/v1/simulate
type SimulateRequest struct {
	PodCount    int    `json:"pod_count"`
	CPUMillis   int64  `json:"cpu_millis"`
	MemoryBytes int64  `json:"memory_bytes"`
	InstanceType string `json:"instance_type,omitempty"`
}

// SimulateResponse is the result of POST /api/v1/simulate
type SimulateResponse struct {
	ProjectedNewNodes int     `json:"projected_new_nodes"`
	CanScheduleOnExisting int `json:"can_schedule_on_existing"`
	RequiresScaleUp   bool    `json:"requires_scale_up"`
	EstimatedCostUSD  float64 `json:"estimated_cost_usd"`
}

// OptimizePlanResponse is the result of GET /api/v1/optimize/plan
type OptimizePlanResponse struct {
	CanConsolidate       bool     `json:"can_consolidate"`
	NodesAvailableToRemove int   `json:"nodes_available_to_remove"`
	PotentialSavingsUSD  float64  `json:"potential_savings_usd"`
	AverageUtilizationPct float64 `json:"average_utilization_pct"`
	Recommendations      []string `json:"recommendations"`
}

// ErrorResponse is a standard error envelope
type ErrorResponse struct {
	Error string `json:"error"`
}
