package entity

import "time"

// Read models for the super admin node pages. They describe live cluster
// state (read from the Kubernetes API on request), unlike Node, which is
// the management cycle's persisted snapshot. The JSON shape is the API's.

// ResourceUse is one resource on a node. Quantities are millicores for
// CPU and bytes for memory, ephemeral storage, and a plain count for pods.
// Used is nil when metrics-server can't be read.
type ResourceUse struct {
	Capacity    int64  `json:"capacity"`
	Allocatable int64  `json:"allocatable"`
	Requested   int64  `json:"requested"`
	Limits      int64  `json:"limits"`
	Used        *int64 `json:"used"`
}

// NodeSummary is one row of the node list.
type NodeSummary struct {
	Name          string   `json:"name"`
	Roles         []string `json:"roles"`
	Ready         bool     `json:"ready"`
	Unschedulable bool     `json:"unschedulable"`
	InstanceType  string   `json:"instance_type"`
	Zone          string   `json:"zone"`
	CapacityType  string   `json:"capacity_type"` // spot | on-demand | ""
	NodeGroup     string   `json:"node_group,omitempty"`
	// KarpenterPool is the Karpenter NodePool that launched the node
	// (label karpenter.sh/nodepool); empty when Karpenter doesn't own it.
	KarpenterPool  string      `json:"karpenter_pool,omitempty"`
	InstanceID     string      `json:"instance_id,omitempty"`
	CreatedAt      time.Time   `json:"created_at"`
	KubeletVersion string      `json:"kubelet_version"`
	PodCount       int         `json:"pod_count"`
	CPU            ResourceUse `json:"cpu"`
	Memory         ResourceUse `json:"memory"`
	Pressure       []string    `json:"pressure"` // MemoryPressure, DiskPressure, PIDPressure, NetworkUnavailable
	TaintCount     int         `json:"taint_count"`
	// TaintKeys are the node's taint keys, for the autopilot (not shown).
	TaintKeys []string `json:"-"`
	// ReadyChangedAt is when the Ready condition last changed: how long a
	// NotReady node has been down.
	ReadyChangedAt time.Time `json:"ready_changed_at,omitempty"`
	Protected      string    `json:"protected,omitempty"` // why a drain needs force, if it does
}

// LiveNodeCondition mirrors a Kubernetes node condition.
type LiveNodeCondition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason,omitempty"`
	Message            string    `json:"message,omitempty"`
	LastTransitionTime time.Time `json:"last_transition_time"`
	LastHeartbeatTime  time.Time `json:"last_heartbeat_time"`
}

// NodeTaint mirrors a Kubernetes taint.
type NodeTaint struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

// NodeDetail is everything the node page shows.
type NodeDetail struct {
	NodeSummary
	Conditions       []LiveNodeCondition `json:"conditions"`
	Labels           map[string]string   `json:"labels"`
	Annotations      map[string]string   `json:"annotations"`
	Taints           []NodeTaint         `json:"taints"`
	Addresses        map[string]string   `json:"addresses"`
	ProviderID       string              `json:"provider_id"`
	EphemeralStorage ResourceUse         `json:"ephemeral_storage"`
	Pods             ResourceUse         `json:"pods"`
	OSImage          string              `json:"os_image"`
	KernelVersion    string              `json:"kernel_version"`
	ContainerRuntime string              `json:"container_runtime"`
	Architecture     string              `json:"architecture"`
}

// NodePod is a pod scheduled on a node.
type NodePod struct {
	Namespace     string    `json:"namespace"`
	Name          string    `json:"name"`
	Phase         string    `json:"phase"`
	Ready         bool      `json:"ready"`
	Restarts      int32     `json:"restarts"`
	OwnerKind     string    `json:"owner_kind,omitempty"`
	OwnerName     string    `json:"owner_name,omitempty"`
	PriorityClass string    `json:"priority_class,omitempty"`
	DaemonSet     bool      `json:"daemonset"`
	Mirror        bool      `json:"mirror"`
	LocalStorage  bool      `json:"local_storage"` // has an emptyDir volume
	CPURequest    int64     `json:"cpu_request"`   // millicores
	CPULimit      int64     `json:"cpu_limit"`
	MemoryRequest int64     `json:"memory_request"` // bytes
	MemoryLimit   int64     `json:"memory_limit"`
	CPUUsed       *int64    `json:"cpu_used"`
	MemoryUsed    *int64    `json:"memory_used"`
	CreatedAt     time.Time `json:"created_at"`
	PDB           string    `json:"pdb,omitempty"` // a PodDisruptionBudget covering it
}

// NodeEvent is a Kubernetes event about a node or one of its pods.
type NodeEvent struct {
	Type      string    `json:"type"` // Normal | Warning
	Reason    string    `json:"reason"`
	Message   string    `json:"message"`
	Object    string    `json:"object"` // Node/<name> or Pod/<ns>/<name>
	Count     int32     `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// DrainPodPlan says what a drain would do with one pod.
type DrainPodPlan struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Action    string `json:"action"` // evict | skip | blocked
	Reason    string `json:"reason,omitempty"`
}

// DrainPreview is what a drain of a node would do, before doing it.
type DrainPreview struct {
	Cluster string         `json:"cluster"`
	Node    string         `json:"node"`
	Pods    []DrainPodPlan `json:"pods"`
	// Refusals are why the drain needs force=true (control plane, dedicated
	// node, last schedulable worker, ...). Empty: it can go ahead.
	Refusals []string `json:"refusals"`
	// Warnings don't stop a drain but the person should see them.
	Warnings        []string `json:"warnings"`
	SchedulableLeft int      `json:"schedulable_left"` // schedulable workers if this one goes
	CanSurge        bool     `json:"can_surge"`        // belongs to a node group that can add a replacement
	NodeGroup       string   `json:"node_group,omitempty"`
}

// Drain statuses.
const (
	DrainRunning   = "running"
	DrainSucceeded = "succeeded"
	DrainPartial   = "partial" // some pods stayed (PDB, timeout); node stays cordoned
	DrainFailed    = "failed"
	// DrainInterrupted: nodes-manager restarted mid-drain. The node stays
	// cordoned; pods not yet evicted are still on it.
	DrainInterrupted = "interrupted"
)

// DrainPodResult is what happened to one pod.
type DrainPodResult struct {
	Namespace string     `json:"namespace"`
	Name      string     `json:"name"`
	Status    string     `json:"status"` // pending | evicted | gone | blocked | failed | skipped
	Message   string     `json:"message,omitempty"`
	Attempts  int        `json:"attempts"`
	At        *time.Time `json:"at,omitempty"`
}

// Drain is one drain request and its progress.
type Drain struct {
	ID         string           `json:"id"`
	Cluster    string           `json:"cluster"`
	Node       string           `json:"node"`
	Actor      string           `json:"actor"`
	Reason     string           `json:"reason"`
	Force      bool             `json:"force"`
	Surge      bool             `json:"surge"`
	Status     string           `json:"status"`
	Phase      string           `json:"phase"` // surging | cordoning | evicting | done
	Message    string           `json:"message,omitempty"`
	Pods       []DrainPodResult `json:"pods"`
	StartedAt  time.Time        `json:"started_at"`
	FinishedAt *time.Time       `json:"finished_at,omitempty"`
}

// NodeAction is an audited cordon/uncordon/drain/nodegroup change.
type NodeAction struct {
	ID        string    `json:"id"`
	Cluster   string    `json:"cluster"`
	Target    string    `json:"target"` // node name or node group id
	Action    string    `json:"action"` // cordon | uncordon | drain | nodegroup.resize
	Actor     string    `json:"actor"`
	Reason    string    `json:"reason,omitempty"`
	Force     bool      `json:"force,omitempty"`
	Before    string    `json:"before,omitempty"` // JSON
	After     string    `json:"after,omitempty"`  // JSON
	Result    string    `json:"result"`
	CreatedAt time.Time `json:"created_at"`
}

// PressureTaintKey is the NoSchedule taint the autopilot puts on a node
// whose real memory use is too high, so nothing new lands there while it
// moves pods off. It comes off once usage has stayed low.
const PressureTaintKey = "nodes.kubeopera.io/pressure"

// DedicatedTaintKey marks a node reserved for one workload (the dev
// Postgres node). Draining one needs force.
const DedicatedTaintKey = "kubeopera.io/dedicated"

// DrainFacts is what the drain rules need to know about a node and its
// cluster.
type DrainFacts struct {
	Node            string
	Exists          bool
	ControlPlane    bool
	Dedicated       string // value of the kubeopera.io/dedicated taint, if any
	Ready           bool
	Unschedulable   bool
	SchedulableLeft int // other Ready, schedulable, non-control-plane nodes
	InstanceID      string
	Pods            []DrainPodPlan
}
