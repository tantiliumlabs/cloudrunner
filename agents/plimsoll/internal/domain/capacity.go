// Package domain holds Plimsoll's own model. No infrastructure imports.
package domain

import (
	"slices"
	"time"
)

// What nodes-manager reports about a cluster. The JSON matches its
// /api/v1/capacity responses; Plimsoll sees nothing cloud-specific beyond
// the capabilities.

// Cluster is a cluster nodes-manager can reach.
type Cluster struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Region   string `json:"region"`
	IsHost   bool   `json:"is_host"`
	IsTKS    bool   `json:"is_tks"`
	// TenantID owns the cluster; empty for the platform's own. A tenant's
	// cluster never moves past Observe without that tenant's opt-in.
	TenantID string `json:"tenant_id,omitempty"`
}

// Capabilities says what can be done to a cluster's nodes.
type Capabilities struct {
	Distribution      string `json:"distribution"`
	Cloud             string `json:"cloud"`
	KubernetesVersion string `json:"kubernetes_version"`
	Engine            string `json:"engine"`
	Karpenter         bool   `json:"karpenter"`
	ClusterAutoscaler bool   `json:"cluster_autoscaler"`
	NodeGroups        bool   `json:"node_groups"`
	Spot              bool   `json:"spot"`
	InPlaceResize     bool   `json:"in_place_resize"`
}

// Resources is an amount of capacity.
type Resources struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
	Pods        int64 `json:"pods"`
}

// Pool is a set of nodes that grow and shrink together.
type Pool struct {
	Name             string `json:"name"`
	Kind             string `json:"kind"`
	Nodes            int    `json:"nodes"`
	SchedulableNodes int    `json:"schedulable_nodes"`
	// Autoscaled: an autoscaler resizes this pool; nil when only the
	// cluster's engine is known. AKS and GKE turn it on pool by pool.
	Autoscaled      *bool             `json:"autoscaled,omitempty"`
	LaunchingNodes  int               `json:"launching_nodes"`
	SpotNodes       int               `json:"spot_nodes"`
	Allocatable     Resources         `json:"allocatable"`
	Demand          Resources         `json:"demand"`
	System          Resources         `json:"system"`
	Headroom        Resources         `json:"headroom"`
	HeadroomPending int               `json:"headroom_pending"`
	Used            *Resources        `json:"used"`
	Limits          map[string]string `json:"limits,omitempty"`
	ManagedBy       string            `json:"managed_by,omitempty"`
	BootSeconds     []float64         `json:"boot_seconds"`

	// Prices come from nodes-manager: cloud list prices in USD, each node
	// at its own capacity type, without discounts. HourlyCost is the priced
	// nodes together, NodeHourlyCost the dearest node. PricedNodes of
	// Nodes were priced; PriceMissing says why one wasn't. An older
	// nodes-manager sends none.
	HourlyCost     float64 `json:"hourly_cost,omitempty"`
	NodeHourlyCost float64 `json:"node_hourly_cost,omitempty"`
	PricedNodes    int     `json:"priced_nodes"`
	PriceSource    string  `json:"price_source,omitempty"`
	PriceMissing   string  `json:"price_missing,omitempty"`
	// LastPrice is the last full price seen for the pool, which Plimsoll
	// keeps for when the pool is empty.
	LastPrice *SeenPrice `json:"-"`
}

// SeenPrice is a price nodes-manager gave for every node of a pool.
type SeenPrice struct {
	NodeHourlyCost float64   `json:"node_hourly_cost"`
	Source         string    `json:"source"`
	At             time.Time `json:"at"`
}

// FullyPriced: the pool has nodes and nodes-manager priced every one.
func (p Pool) FullyPriced() bool {
	return p.Nodes > 0 && p.PricedNodes >= p.Nodes && p.NodeHourlyCost > 0
}

// PendingPod is a pod the scheduler can't place.
type PendingPod struct {
	Namespace    string            `json:"namespace"`
	Name         string            `json:"name"`
	Request      Resources         `json:"request"`
	NodeSelector map[string]string `json:"node_selector,omitempty"`
	Since        time.Time         `json:"since"`
	Reason       string            `json:"reason,omitempty"`
	// Pools are the pools it could run on; nil when nodes-manager didn't
	// say, which counts as any of them.
	Pools []string `json:"pools"`
}

// MayUse says whether the pod could run on the pool.
func (p PendingPod) MayUse(pool string) bool { return p.Pools == nil || slices.Contains(p.Pools, pool) }

// Snapshot is one cluster's capacity at one moment.
type Snapshot struct {
	TakenAt      time.Time    `json:"taken_at"`
	Capabilities Capabilities `json:"capabilities"`
	Pools        []Pool       `json:"pools"`
	Pending      []PendingPod `json:"pending"`
	Complete     bool         `json:"complete"`
	Warnings     []string     `json:"warnings"`
}

// Pool returns the named pool, if the snapshot has it.
func (s *Snapshot) Pool(name string) (Pool, bool) {
	for _, p := range s.Pools {
		if p.Name == name {
			return p, true
		}
	}
	return Pool{}, false
}
