package domain

// DrainPlan is what draining a node would do.
type DrainPlan struct {
	Node          string   `json:"node"`
	Ready         bool     `json:"ready"`
	Unschedulable bool     `json:"already_cordoned"`
	Evict         []PodRef `json:"pods_to_evict"`
	Skipped       []PodRef `json:"daemonset_pods_kept"`
	Summary       string   `json:"summary"`
}

// PodRef names a pod and what owns it.
type PodRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Owner     string `json:"owner,omitempty"` // Kind/name
}

// RollbackPlan is what the "rollback" action would do. The action restarts
// the rollout (pods are replaced with the same spec); it does not change the
// image or revert to an older ReplicaSet.
type RollbackPlan struct {
	Namespace     string   `json:"namespace"`
	Deployment    string   `json:"deployment"`
	Replicas      int32    `json:"replicas"`
	ReadyReplicas int32    `json:"ready_replicas"`
	Images        []string `json:"images"`
	Revision      string   `json:"revision,omitempty"`
	Summary       string   `json:"summary"`
}
