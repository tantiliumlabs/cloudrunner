package entity

import (
	"time"
)

// Cluster represents a Kubernetes cluster
type Cluster struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	CloudProvider CloudProvider `json:"cloud_provider"`
	Region        string        `json:"region"`
	Nodes         []*Node       `json:"nodes"`
	Pods          []*Pod        `json:"pods"`
	Config        ClusterConfig `json:"config"`
	Status        ClusterStatus `json:"status"`
	CreatedAt     time.Time     `json:"created_at"`
	UpdatedAt     time.Time     `json:"updated_at"`
}

// ClusterStatus represents the status of a cluster
type ClusterStatus string

const (
	ClusterStatusActive   ClusterStatus = "ACTIVE"
	ClusterStatusInactive ClusterStatus = "INACTIVE"
	ClusterStatusScaling  ClusterStatus = "SCALING"
	ClusterStatusDegraded ClusterStatus = "DEGRADED"
)

// ClusterConfig represents cluster configuration
type ClusterConfig struct {
	MaxNodes              int                        `json:"max_nodes"`
	MinNodes              int                        `json:"min_nodes"`
	HeadroomPercentage    float64                    `json:"headroom_percentage"`
	HeadroomAbsolute      ResourceAllocation         `json:"headroom_absolute"`
	ScaleUpThreshold      float64                    `json:"scale_up_threshold"`   // Utilization percentage
	ScaleDownThreshold    float64                    `json:"scale_down_threshold"` // Utilization percentage
	BinPackingStrategy    BinPackingStrategy         `json:"bin_packing_strategy"`
	AllowedInstanceTypes  map[CloudProvider][]string `json:"allowed_instance_types"`
	PreferredInstanceType map[CloudProvider]string   `json:"preferred_instance_type"`
	AutoScalingEnabled    bool                       `json:"auto_scaling_enabled"`
	DryRunMode            bool                       `json:"dry_run_mode"`
	ScanIntervalSeconds   int                        `json:"scan_interval_seconds"`
	CooldownPeriodSeconds int                        `json:"cooldown_period_seconds"`
}

// BinPackingStrategy represents the bin packing strategy
type BinPackingStrategy string

const (
	BinPackingStrategyFirstFit      BinPackingStrategy = "FIRST_FIT"
	BinPackingStrategyBestFit       BinPackingStrategy = "BEST_FIT"
	BinPackingStrategyWorstFit      BinPackingStrategy = "WORST_FIT"
	BinPackingStrategyMostRequested BinPackingStrategy = "MOST_REQUESTED"
	BinPackingStrategyPriority      BinPackingStrategy = "PRIORITY"
)

// ClusterMetrics represents cluster-level metrics
type ClusterMetrics struct {
	ClusterID          string             `json:"cluster_id"`
	TotalResources     ResourceAllocation `json:"total_resources"`
	AllocatedResources ResourceAllocation `json:"allocated_resources"`
	AvailableResources ResourceAllocation `json:"available_resources"`
	CPUUtilization     float64            `json:"cpu_utilization"`
	MemoryUtilization  float64            `json:"memory_utilization"`
	DiskUtilization    float64            `json:"disk_utilization"`
	NodeCount          int                `json:"node_count"`
	ReadyNodeCount     int                `json:"ready_node_count"`
	PodCount           int                `json:"pod_count"`
	PendingPodCount    int                `json:"pending_pod_count"`
	Timestamp          time.Time          `json:"timestamp"`
}

// GetUtilizationPercentage calculates overall cluster utilization
func (cm ClusterMetrics) GetUtilizationPercentage() float64 {
	total := cm.CPUUtilization + cm.MemoryUtilization + cm.DiskUtilization
	return total / 3
}

// ScalingEvent represents a scaling event
type ScalingEvent struct {
	ID              string             `json:"id"`
	ClusterID       string             `json:"cluster_id"`
	EventType       ScalingEventType   `json:"event_type"`
	Reason          string             `json:"reason"`
	PreviousMetrics *ClusterMetrics    `json:"previous_metrics"`
	CurrentMetrics  *ClusterMetrics    `json:"current_metrics"`
	NodesAdded      []string           `json:"nodes_added"`
	NodesRemoved    []string           `json:"nodes_removed"`
	Status          ScalingEventStatus `json:"status"`
	StartedAt       time.Time          `json:"started_at"`
	CompletedAt     *time.Time         `json:"completed_at"`
	Error           string             `json:"error"`
}

// ScalingEventType represents the type of scaling event
type ScalingEventType string

const (
	ScalingEventTypeScaleUp   ScalingEventType = "SCALE_UP"
	ScalingEventTypeScaleDown ScalingEventType = "SCALE_DOWN"
	ScalingEventTypeOptimize  ScalingEventType = "OPTIMIZE"
)

// ScalingEventStatus represents the status of a scaling event
type ScalingEventStatus string

const (
	ScalingEventStatusInProgress ScalingEventStatus = "IN_PROGRESS"
	ScalingEventStatusSucceeded  ScalingEventStatus = "SUCCEEDED"
	ScalingEventStatusFailed     ScalingEventStatus = "FAILED"
	ScalingEventStatusCancelled  ScalingEventStatus = "CANCELLED"
)
