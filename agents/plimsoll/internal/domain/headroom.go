package domain

import (
	"math"
	"time"
)

// HeadroomSet is a pool's placeholder pods as nodes-manager reports them:
// Replicas pods of PodCPUMillis and PodMemoryBytes each, at a priority
// below every real pod. Real pods preempt them, and the autoscaler buys a
// node for the placeholders pushed out.
type HeadroomSet struct {
	Pool           string    `json:"pool"`
	Kind           string    `json:"kind"`
	Replicas       int32     `json:"replicas"`
	PodCPUMillis   int64     `json:"pod_cpu_millis"`
	PodMemoryBytes int64     `json:"pod_memory_bytes"`
	Running        int32     `json:"running"`
	UpdatedAt      time.Time `json:"updated_at"`
	UpdatedBy      string    `json:"updated_by,omitempty"`
	Reason         string    `json:"reason,omitempty"`
}

// Total is what the set holds when every placeholder runs.
func (h HeadroomSet) Total() Resources {
	return Resources{CPUMillis: int64(h.Replicas) * h.PodCPUMillis, MemoryBytes: int64(h.Replicas) * h.PodMemoryBytes}
}

// HeadroomChange is the size to set a pool's placeholders to.
type HeadroomChange struct {
	Replicas       int32  `json:"replicas"`
	PodCPUMillis   int64  `json:"pod_cpu_millis"`
	PodMemoryBytes int64  `json:"pod_memory_bytes"`
	Reason         string `json:"reason"`
	// OnlyRaise makes nodes-manager refuse a change that would lower what
	// the pool holds, so a race can't turn an expansion into a shrink.
	OnlyRaise bool `json:"only_raise"`
}

// Total is what the change holds.
func (c HeadroomChange) Total() Resources {
	return Resources{CPUMillis: int64(c.Replicas) * c.PodCPUMillis, MemoryBytes: int64(c.Replicas) * c.PodMemoryBytes}
}

const (
	// MaxPlaceholders is nodes-manager's limit per pool.
	MaxPlaceholders = 200
	// placeholdersPerNode: each placeholder is about a quarter of a node,
	// so one fits beside other pods and a real pod frees no more than it
	// needs.
	placeholdersPerNode = 4
)

// DefaultPlaceholder is the size used for a pool with no node to measure,
// such as an empty Karpenter pool: small enough for any node type.
var DefaultPlaceholder = Resources{CPUMillis: 1000, MemoryBytes: 2 << 30}

// SizePlaceholders splits total into equal placeholder pods. perNode is one
// node's capacity for pods (zero when unknown). Each pod is rounded up, so
// the set holds at least total.
func SizePlaceholders(total, perNode Resources) HeadroomChange {
	if total.CPUMillis <= 0 && total.MemoryBytes <= 0 {
		return HeadroomChange{}
	}
	chunk := DefaultPlaceholder
	if perNode.CPUMillis > 0 && perNode.MemoryBytes > 0 {
		chunk = Resources{CPUMillis: perNode.CPUMillis / placeholdersPerNode, MemoryBytes: perNode.MemoryBytes / placeholdersPerNode}
	}
	n := math.Max(math.Ceil(float64(total.CPUMillis)/float64(max(chunk.CPUMillis, 1))),
		math.Ceil(float64(total.MemoryBytes)/float64(max(chunk.MemoryBytes, 1))))
	n = math.Min(math.Max(n, 1), MaxPlaceholders)
	r := int64(n)
	return HeadroomChange{
		Replicas:       int32(r),
		PodCPUMillis:   max((total.CPUMillis+r-1)/r, 1),
		PodMemoryBytes: max((total.MemoryBytes+r-1)/r, 1<<20),
	}
}
