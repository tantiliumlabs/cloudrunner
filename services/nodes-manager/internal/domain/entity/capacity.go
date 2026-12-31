package entity

import "time"

// Capacity read models: what Plimsoll (the capacity agent) sees of a
// cluster. They are cloud-neutral on purpose. Everything that differs
// between TKS, EKS, AKS and GKE is either normalised here or named in
// ClusterCapabilities, so Plimsoll needs no cloud SDK and no kubeconfig.

// HeadroomLabel marks the placeholder pods that hold spare capacity. They
// are counted apart from real demand: counting them as demand would make
// the agent chase its own headroom.
const HeadroomLabel = "capacity.kubeopera.io/headroom"

// HeadroomPoolLabel names the pool a placeholder pod holds capacity in.
const HeadroomPoolLabel = "capacity.kubeopera.io/pool"

// Kubernetes distributions.
const (
	DistributionTKS        = "tks" // Tantilium Kubernetes Service, on any cloud
	DistributionEKS        = "eks"
	DistributionAKS        = "aks"
	DistributionGKE        = "gke"
	DistributionKubernetes = "kubernetes" // anything else
)

// Node engines: what adds and removes nodes when pods need it.
const (
	EngineKarpenter         = "karpenter"
	EngineClusterAutoscaler = "cluster-autoscaler"
	// EngineNone: nothing does, so nodes change only through node groups.
	EngineNone = "none"
)

// ClusterCapabilities says what can be done to a cluster's nodes.
type ClusterCapabilities struct {
	// Distribution and Cloud are separate: TKS can run on any cloud.
	Distribution      string `json:"distribution"`
	Cloud             string `json:"cloud"` // aws | azure | gcp | "" (unknown)
	KubernetesVersion string `json:"kubernetes_version"`

	Engine            string `json:"engine"`
	Karpenter         bool   `json:"karpenter"`
	ClusterAutoscaler bool   `json:"cluster_autoscaler"`
	// NodeGroups: the cluster's cloud node groups can be read and resized.
	NodeGroups bool `json:"node_groups"`
	// Spot: at least one pool may use spot capacity.
	Spot bool `json:"spot"`
	// InPlaceResize: the version can resize running pods (1.33 or later).
	InPlaceResize bool `json:"in_place_resize"`
	// GPUs: some node offers GPUs to pods now, so a GPU device plugin runs.
	GPUs bool `json:"gpus"`
}

// ResourceVector is an amount of capacity.
type ResourceVector struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
	Pods        int64 `json:"pods"`
	// GPUs are whole devices (nvidia.com/gpu, amd.com/gpu).
	GPUs int64 `json:"gpus"`
}

// Add adds o to v.
func (v *ResourceVector) Add(o ResourceVector) {
	v.CPUMillis += o.CPUMillis
	v.MemoryBytes += o.MemoryBytes
	v.Pods += o.Pods
	v.GPUs += o.GPUs
}

// Kinds of capacity pool.
const (
	PoolKarpenter = "karpenter"
	PoolNodeGroup = "nodegroup"
	// PoolOther holds worker nodes nothing known owns.
	PoolOther = "other"
)

// CapacityPool is a set of nodes that grow and shrink together: a Karpenter
// NodePool or a cloud node group. Control plane nodes are never in one.
type CapacityPool struct {
	Name string `json:"name"`
	Kind string `json:"kind"`

	Nodes int `json:"nodes"`
	// SchedulableNodes are Ready and not cordoned.
	SchedulableNodes int `json:"schedulable_nodes"`
	// Autoscaled says whether an autoscaler resizes this pool; nil when that
	// isn't known apart from the cluster's engine. AKS and GKE turn
	// autoscaling on pool by pool, and placeholders in a pool without it
	// would wait forever.
	Autoscaled *bool `json:"autoscaled,omitempty"`
	// LaunchingNodes were requested and aren't Ready yet (Karpenter only).
	LaunchingNodes int `json:"launching_nodes"`
	SpotNodes      int `json:"spot_nodes"`

	// Allocatable is what the schedulable nodes offer to pods.
	Allocatable ResourceVector `json:"allocatable"`
	// Demand is what real workloads on the pool request.
	Demand ResourceVector `json:"demand"`
	// System is what DaemonSet and static pods request: it comes and goes
	// with nodes, so it is a cost per node and not demand.
	System ResourceVector `json:"system"`
	// Headroom is what placeholder pods running on the pool hold.
	Headroom        ResourceVector `json:"headroom"`
	HeadroomPending int            `json:"headroom_pending"`
	// Used is real use from metrics-server; nil when it can't be read.
	Used *ResourceVector `json:"used"`

	// Limits caps the pool (Karpenter's spec.limits).
	Limits map[string]string `json:"limits,omitempty"`
	// InUse is the pool's total capacity counted against Limits.
	InUse map[string]string `json:"in_use,omitempty"`
	// ManagedBy names a GitOps owner that would revert edits to the pool.
	ManagedBy string `json:"managed_by,omitempty"`
	// BootSeconds are how long the pool's present nodes took from being
	// requested to being ready for pods.
	BootSeconds []float64 `json:"boot_seconds"`

	// Prices are cloud list prices in USD, each node at its own capacity
	// type (spot or on-demand), without discounts, so they read high.
	// HourlyCost is what the priced nodes cost an hour together.
	// NodeHourlyCost is the dearest node's price, to estimate the next
	// node with. Both are 0 when no node could be priced. PricedNodes of
	// Nodes were priced; PriceSource names the price lists used, and
	// PriceMissing says why a node wasn't priced.
	HourlyCost     float64 `json:"hourly_cost,omitempty"`
	NodeHourlyCost float64 `json:"node_hourly_cost,omitempty"`
	PricedNodes    int     `json:"priced_nodes"`
	PriceSource    string  `json:"price_source,omitempty"`
	PriceMissing   string  `json:"price_missing,omitempty"`
	// GPUCapable: the pool can make GPU nodes, even with none now (a
	// Karpenter pool that allows GPU instances), or has some.
	GPUCapable bool `json:"gpu_capable"`
	// GPUModels are the kinds of GPU the pool's nodes have; empty when none
	// has any.
	GPUModels []PoolGPU `json:"gpu_models,omitempty"`

	// Machines are the pool's nodes as a price list sees them.
	Machines []Machine `json:"-"`
}

// PoolGPU is one kind of GPU in a pool.
type PoolGPU struct {
	// Model is the GPU's short name, such as T4, L4 or A10G; "unknown" when
	// the node doesn't say.
	Model     string `json:"model"`
	MemoryMiB int64  `json:"memory_mib,omitempty"`
	// PerNode is how many the node has; Nodes how many nodes have them.
	PerNode int64 `json:"per_node"`
	Nodes   int   `json:"nodes"`
	// WaitingNodes have the GPUs but don't offer them to pods yet: the
	// driver or device plugin isn't ready, as on a node that has just
	// joined.
	WaitingNodes int `json:"waiting_nodes"`
}

// Machine is a node as a price list sees it.
type Machine struct {
	Region       string
	Zone         string
	InstanceType string
	Spot         bool
	// CPUMillis and MemoryBytes are the node's capacity, for a machine
	// type whose size can't be read from its name.
	CPUMillis   int64
	MemoryBytes int64
	// GPUs and GPUModel are the node's GPUs, for clouds that price them
	// apart from the machine (Google). GPUModel is the cloud's own name
	// where the node gives it, such as nvidia-tesla-t4.
	GPUs     int64
	GPUModel string
}

// PendingPod is a pod the scheduler can't place.
type PendingPod struct {
	Namespace    string            `json:"namespace"`
	Name         string            `json:"name"`
	Request      ResourceVector    `json:"request"`
	NodeSelector map[string]string `json:"node_selector,omitempty"`
	Since        time.Time         `json:"since"`
	Reason       string            `json:"reason,omitempty"`
	// Pools are the pools it could run on, by selector, affinity and
	// taints; empty when no pool would take it.
	Pools []string `json:"pools"`
}

// CapacitySnapshot is one cluster's capacity at one moment.
type CapacitySnapshot struct {
	TakenAt      time.Time           `json:"taken_at"`
	Capabilities ClusterCapabilities `json:"capabilities"`
	Pools        []CapacityPool      `json:"pools"`
	Pending      []PendingPod        `json:"pending"`
	// Complete is false when part of the cluster couldn't be read; Warnings
	// says which. Capacity must never be removed on an incomplete snapshot.
	Complete bool     `json:"complete"`
	Warnings []string `json:"warnings"`
}

// HeadroomSet is the placeholder pods holding spare capacity in one pool:
// Replicas pods of PodCPUMillis and PodMemoryBytes each. They run at a
// priority below every real pod, so real pods preempt them and the
// autoscaler (Karpenter or Cluster Autoscaler) buys a node for the
// placeholders that were pushed out. Nothing removes them when Plimsoll
// stops: they stay at their last size.
type HeadroomSet struct {
	Pool           string    `json:"pool"`
	Kind           string    `json:"kind"`
	Replicas       int32     `json:"replicas"`
	PodCPUMillis   int64     `json:"pod_cpu_millis"`
	PodMemoryBytes int64     `json:"pod_memory_bytes"`
	Running        int32     `json:"running"` // placeholders on a node now
	UpdatedAt      time.Time `json:"updated_at,omitzero"`
	UpdatedBy      string    `json:"updated_by,omitempty"`
	Reason         string    `json:"reason,omitempty"`
}

// Total is what the set holds when every placeholder runs.
func (h HeadroomSet) Total() ResourceVector {
	return ResourceVector{CPUMillis: int64(h.Replicas) * h.PodCPUMillis, MemoryBytes: int64(h.Replicas) * h.PodMemoryBytes}
}

// RemovalCandidate is a node that could be drained and removed.
type RemovalCandidate struct {
	Node       string `json:"node"`
	InstanceID string `json:"instance_id"`
	// Removing: a removal of it was started before and cut off.
	Removing bool `json:"removing"`
}
