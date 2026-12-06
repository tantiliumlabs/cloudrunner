package entity

import (
	"time"
)

// Pod represents a Kubernetes pod
type Pod struct {
	ID                string             `json:"id"`
	Name              string             `json:"name"`
	Namespace         string             `json:"namespace"`
	NodeName          string             `json:"node_name"`
	Status            PodStatus          `json:"status"`
	RequestedResource ResourceAllocation `json:"requested_resource"`
	LimitedResource   ResourceAllocation `json:"limited_resource"`
	Labels            map[string]string  `json:"labels"`
	Annotations       map[string]string  `json:"annotations"`
	Tolerations       []Toleration       `json:"tolerations"`
	Affinity          PodAffinity        `json:"affinity"`
	Priority          int32              `json:"priority"`
	CreatedAt         time.Time          `json:"created_at"`
	UpdatedAt         time.Time          `json:"updated_at"`
	ScheduledAt       *time.Time         `json:"scheduled_at"`
	StartedAt         *time.Time         `json:"started_at"`
	TerminatedAt      *time.Time         `json:"terminated_at"`
	Containers        []Container        `json:"containers"`
}

// PodStatus represents the status of a pod
type PodStatus string

const (
	PodStatusPending   PodStatus = "PENDING"
	PodStatusRunning   PodStatus = "RUNNING"
	PodStatusSucceeded PodStatus = "SUCCEEDED"
	PodStatusFailed    PodStatus = "FAILED"
	PodStatusUnknown   PodStatus = "UNKNOWN"
)

// Toleration represents a pod toleration for node taints
type Toleration struct {
	Key      string `json:"key"`
	Operator string `json:"operator"` // Equal, Exists
	Value    string `json:"value"`
	Effect   string `json:"effect"`  // NoSchedule, PreferNoSchedule, NoExecute
	Seconds  *int64 `json:"seconds"` // Toleration time in seconds
}

// PodAffinity represents pod affinity and anti-affinity rules
type PodAffinity struct {
	NodeAffinity    *NodeAffinity `json:"node_affinity"`
	PodAffinity     *Affinity     `json:"pod_affinity"`
	PodAntiAffinity *Affinity     `json:"pod_anti_affinity"`
}

// NodeAffinity represents node affinity rules
type NodeAffinity struct {
	RequiredDuringScheduling  []NodeSelectorTerm          `json:"required_during_scheduling"`
	PreferredDuringScheduling []PreferredNodeSelectorTerm `json:"preferred_during_scheduling"`
}

// NodeSelectorTerm represents a node selector term
type NodeSelectorTerm struct {
	MatchExpressions []NodeSelectorRequirement `json:"match_expressions"`
}

// NodeSelectorRequirement represents a node selector requirement
type NodeSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values"`
}

// PreferredNodeSelectorTerm represents a preferred node selector term
type PreferredNodeSelectorTerm struct {
	Weight     int32            `json:"weight"`
	Preference NodeSelectorTerm `json:"preference"`
}

// Affinity represents pod affinity rules
type Affinity struct {
	RequiredDuringScheduling  []PodAffinityTerm         `json:"required_during_scheduling"`
	PreferredDuringScheduling []WeightedPodAffinityTerm `json:"preferred_during_scheduling"`
}

// PodAffinityTerm represents a pod affinity term
type PodAffinityTerm struct {
	LabelSelector map[string]string `json:"label_selector"`
	Namespaces    []string          `json:"namespaces"`
	TopologyKey   string            `json:"topology_key"`
}

// WeightedPodAffinityTerm represents a weighted pod affinity term
type WeightedPodAffinityTerm struct {
	Weight          int32           `json:"weight"`
	PodAffinityTerm PodAffinityTerm `json:"pod_affinity_term"`
}

// Container represents a container in a pod
type Container struct {
	Name      string             `json:"name"`
	Image     string             `json:"image"`
	Resources ResourceAllocation `json:"resources"`
	Env       map[string]string  `json:"env"`
}

// IsSchedulable checks if the pod can be scheduled
func (p Pod) IsSchedulable() bool {
	return p.Status == PodStatusPending || p.Status == PodStatusRunning
}

// GetTotalRequestedResources calculates the total requested resources for all containers
func (p Pod) GetTotalRequestedResources() ResourceAllocation {
	total := ResourceAllocation{}
	for _, container := range p.Containers {
		total.CPUMillis += container.Resources.CPUMillis
		total.MemoryBytes += container.Resources.MemoryBytes
		total.StorageBytes += container.Resources.StorageBytes
		total.GPUs += container.Resources.GPUs
	}
	return total
}

// PendingPods represents a list of pending pods that need to be scheduled
type PendingPods struct {
	Pods []*Pod
}

// Count returns the count of pending pods
func (pp PendingPods) Count() int {
	return len(pp.Pods)
}
