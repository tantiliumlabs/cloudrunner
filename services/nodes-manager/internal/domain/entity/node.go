package entity

import (
	"time"
)

// Node represents a Kubernetes node in the cluster
type Node struct {
	ID                      string             `json:"id"`
	Name                    string             `json:"name"`
	State                   NodeState          `json:"state"`
	CloudProvider           CloudProvider      `json:"cloud_provider"`
	InstanceID              string             `json:"instance_id"`
	InstanceType            string             `json:"instance_type"`
	Zone                    string             `json:"zone"`
	AllocatedResources      ResourceAllocation `json:"allocated_resources"`
	TotalResources          ResourceAllocation `json:"total_resources"`
	Conditions              []NodeCondition    `json:"conditions"`
	Labels                  map[string]string  `json:"labels"`
	Annotations             map[string]string  `json:"annotations,omitempty"`
	Taints                  []Taint            `json:"taints"`
	Pods                    []string           `json:"pods"` // Pod names running on this node
	CreatedAt               time.Time          `json:"created_at"`
	UpdatedAt               time.Time          `json:"updated_at"`
	ProvisioningStartedAt   *time.Time         `json:"provisioning_started_at"`
	ProvisioningCompletedAt *time.Time         `json:"provisioning_completed_at"`
	DeprovisioningStartedAt *time.Time         `json:"deprovisioning_started_at"`
}

// CordonedByAnnotation marks a cordon someone made on purpose through
// nodes-manager (the Cordon button, or a drain). The auto-uncordon
// reconciler leaves such nodes alone; uncordoning removes it.
const CordonedByAnnotation = "kubeopera.io/cordoned-by"

// CordonedByNodesManager is CordonedByAnnotation's value for those cordons.
const CordonedByNodesManager = "nodes-manager"

// NodeState represents the state of a node
type NodeState string

const (
	NodeStateProvisioning   NodeState = "PROVISIONING"
	NodeStateReady          NodeState = "READY"
	NodeStateNotReady       NodeState = "NOT_READY"
	NodeStateUnreachable    NodeState = "UNREACHABLE"
	NodeStateDeprovisioning NodeState = "DEPROVISIONING"
	NodeStateTerminated     NodeState = "TERMINATED"
)

// CloudProvider represents the cloud provider
type CloudProvider string

const (
	CloudProviderAWS CloudProvider = "AWS"
	CloudProviderGCP CloudProvider = "GCP"
)

// ResourceAllocation represents CPU, Memory, and other resource allocations
type ResourceAllocation struct {
	CPUMillis    int64 `json:"cpu_millis"`    // CPU in millicores
	MemoryBytes  int64 `json:"memory_bytes"`  // Memory in bytes
	StorageBytes int64 `json:"storage_bytes"` // Storage in bytes
	GPUs         int32 `json:"gpus"`
}

// Available returns the available resources
func (r ResourceAllocation) Available(allocated ResourceAllocation) ResourceAllocation {
	return ResourceAllocation{
		CPUMillis:    r.CPUMillis - allocated.CPUMillis,
		MemoryBytes:  r.MemoryBytes - allocated.MemoryBytes,
		StorageBytes: r.StorageBytes - allocated.StorageBytes,
		GPUs:         r.GPUs - allocated.GPUs,
	}
}

// CanFit checks if the given resources can fit in this allocation
func (r ResourceAllocation) CanFit(resources ResourceAllocation) bool {
	return r.CPUMillis >= resources.CPUMillis &&
		r.MemoryBytes >= resources.MemoryBytes &&
		r.StorageBytes >= resources.StorageBytes &&
		r.GPUs >= resources.GPUs
}

// NodeCondition represents a node condition
type NodeCondition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	LastTransitionTime time.Time `json:"last_transition_time"`
	Reason             string    `json:"reason"`
	Message            string    `json:"message"`
}

// Taint represents a node taint
type Taint struct {
	Key       string    `json:"key"`
	Value     string    `json:"value"`
	Effect    string    `json:"effect"` // NoSchedule, PreferNoSchedule, NoExecute
	TimeAdded time.Time `json:"time_added"`
}

// NodeMetrics represents current metrics for a node
type NodeMetrics struct {
	NodeID            string    `json:"node_id"`
	CPUUtilization    float64   `json:"cpu_utilization"`    // Percentage
	MemoryUtilization float64   `json:"memory_utilization"` // Percentage
	GPUUtilization    float64   `json:"gpu_utilization"`    // Percentage
	DiskUtilization   float64   `json:"disk_utilization"`   // Percentage
	NetworkIO         NetworkIO `json:"network_io"`
	Timestamp         time.Time `json:"timestamp"`
}

// NetworkIO represents network input/output metrics
type NetworkIO struct {
	BytesIn  int64 `json:"bytes_in"`
	BytesOut int64 `json:"bytes_out"`
}

// GetUtilizationPercentage calculates the overall utilization percentage
func (nm NodeMetrics) GetUtilizationPercentage() float64 {
	total := nm.CPUUtilization + nm.MemoryUtilization + nm.DiskUtilization
	if nm.GPUUtilization > 0 {
		total += nm.GPUUtilization
		return total / 4
	}
	return total / 3
}
