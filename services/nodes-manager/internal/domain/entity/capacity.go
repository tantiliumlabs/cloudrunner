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
}

// ResourceVector is an amount of capacity.
type ResourceVector struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
	Pods        int64 `json:"pods"`
}

// Add adds o to v.
func (v *ResourceVector) Add(o ResourceVector) {
	v.CPUMillis += o.CPUMillis
	v.MemoryBytes += o.MemoryBytes
	v.Pods += o.Pods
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
}

// PendingPod is a pod the scheduler can't place.
type PendingPod struct {
	Namespace    string            `json:"namespace"`
	Name         string            `json:"name"`
	Request      ResourceVector    `json:"request"`
	NodeSelector map[string]string `json:"node_selector,omitempty"`
	Since        time.Time         `json:"since"`
	Reason       string            `json:"reason,omitempty"`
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
