package entity

import "time"

// Karpenter's provider-neutral API (karpenter.sh/v1: NodePool, NodeClaim) is
// modelled field by field. A NodePool's nodeClassRef points at a
// provider-specific NodeClass (EC2NodeClass on AWS, AKSNodeClass on Azure,
// ...), whose schema differs per provider -- those are carried as their raw
// spec instead (KarpenterNodeClass.Spec).

// KarpenterStatus is what's installed on one cluster.
type KarpenterStatus struct {
	Installed bool `json:"installed"`
	// NodeClassKinds are the provider NodeClass CRDs served by the cluster,
	// discovered at runtime (any kind ending in "NodeClass" in a karpenter
	// API group).
	NodeClassKinds []NodeClassKind `json:"node_class_kinds"`
	// Provider is a best guess from NodeClassKinds: aws | azure | gcp | "".
	Provider string `json:"provider"`
	Error    string `json:"error,omitempty"`
}

// NodeClassKind identifies one provider NodeClass resource.
type NodeClassKind struct {
	Group    string `json:"group"`
	Version  string `json:"version"`
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
}

// NodePool is a karpenter.sh/v1 NodePool.
type NodePool struct {
	Name   string            `json:"name"`
	Weight *int32            `json:"weight,omitempty"`
	Labels map[string]string `json:"labels,omitempty"` // spec.template.metadata.labels

	NodeClassRef           NodeClassRef      `json:"node_class_ref"`
	Requirements           []NodeRequirement `json:"requirements"`
	Taints                 []NodePoolTaint   `json:"taints,omitempty"`
	StartupTaints          []NodePoolTaint   `json:"startup_taints,omitempty"`
	ExpireAfter            string            `json:"expire_after,omitempty"`
	TerminationGracePeriod string            `json:"termination_grace_period,omitempty"`

	// Limits caps the pool's total provisioned capacity (cpu, memory,
	// nvidia.com/gpu, ...).
	Limits map[string]string `json:"limits,omitempty"`

	Disruption Disruption `json:"disruption"`

	// ManagedBy names a GitOps/Helm owner (from the object's labels) whose
	// next sync would revert edits made here; "" when nothing claims it.
	ManagedBy string `json:"managed_by,omitempty"`

	// Read-only, from status.
	Ready      bool              `json:"ready"`
	NodeCount  int               `json:"node_count"`
	ReadyNodes int               `json:"ready_nodes"`
	Resources  map[string]string `json:"resources,omitempty"`
	Conditions []Condition       `json:"conditions,omitempty"`
	CreatedAt  *time.Time        `json:"created_at,omitempty"`
}

// NodeClassRef points a NodePool at a provider NodeClass.
type NodeClassRef struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
}

// NodeRequirement is a node selector requirement (In, NotIn, Exists,
// DoesNotExist, Gt, Lt), optionally with minValues.
type NodeRequirement struct {
	Key       string   `json:"key"`
	Operator  string   `json:"operator"`
	Values    []string `json:"values,omitempty"`
	MinValues *int     `json:"min_values,omitempty"`
}

// NodePoolTaint is a taint Karpenter puts on the nodes it launches.
type NodePoolTaint struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

// Disruption is spec.disruption.
type Disruption struct {
	ConsolidationPolicy string   `json:"consolidation_policy,omitempty"` // WhenEmpty | WhenEmptyOrUnderutilized
	ConsolidateAfter    string   `json:"consolidate_after,omitempty"`    // duration or "Never"
	Budgets             []Budget `json:"budgets,omitempty"`
}

// Budget limits how many nodes Karpenter may disrupt at once.
type Budget struct {
	Nodes    string   `json:"nodes"`              // "10%" or "3"
	Reasons  []string `json:"reasons,omitempty"`  // Underutilized | Empty | Drifted
	Schedule string   `json:"schedule,omitempty"` // cron, with Duration
	Duration string   `json:"duration,omitempty"`
}

// Condition is a status condition.
type Condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// NodeClaim is a karpenter.sh/v1 NodeClaim: one node Karpenter launched or
// is launching.
type NodeClaim struct {
	Name         string            `json:"name"`
	NodePool     string            `json:"node_pool"`
	Phase        string            `json:"phase"` // Launching | Registering | Initializing | Ready | Deleting | Unknown
	NodeName     string            `json:"node_name"`
	ProviderID   string            `json:"provider_id,omitempty"`
	InstanceType string            `json:"instance_type"`
	CapacityType string            `json:"capacity_type"`
	Zone         string            `json:"zone"`
	Capacity     map[string]string `json:"capacity,omitempty"`
	Disrupting   []string          `json:"disrupting,omitempty"` // Drifted, Empty, Consolidatable, ... conditions that are True
	Conditions   []Condition       `json:"conditions,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	// BootSeconds is how long the node took from being requested to being
	// initialized; 0 until it is.
	BootSeconds float64 `json:"boot_seconds,omitempty"`
}

// KarpenterNodeClass is a provider NodeClass, carried as its raw spec.
type KarpenterNodeClass struct {
	Group      string                 `json:"group"`
	Version    string                 `json:"version"`
	Kind       string                 `json:"kind"`
	Name       string                 `json:"name"`
	Spec       map[string]interface{} `json:"spec"`
	ManagedBy  string                 `json:"managed_by,omitempty"`
	Ready      bool                   `json:"ready"`
	Conditions []Condition            `json:"conditions,omitempty"`
	CreatedAt  *time.Time             `json:"created_at,omitempty"`
}

// ClusterKarpenter is one cluster as the Karpenter UI sees it.
type ClusterKarpenter struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Provider  string          `json:"provider,omitempty"`
	Region    string          `json:"region,omitempty"`
	IsHost    bool            `json:"is_host"`
	Karpenter KarpenterStatus `json:"karpenter"`
}
