package domain

import (
	"math"
	"time"
)

// SampleStep is the history's resolution. Each sample keeps the worst of
// the minute snapshots in its 5 minutes: capacity is planned for peaks.
const SampleStep = 5 * time.Minute

// Sample is one pool over one step. Values are float64 so a missing step is
// NaN.
type Sample struct {
	At time.Time `json:"at"`
	// Demand is the most real workloads requested.
	DemandCPU    float64 `json:"demand_cpu_millis"`
	DemandMemory float64 `json:"demand_memory_bytes"`
	DemandPods   float64 `json:"demand_pods"`
	// Allocatable is the least the schedulable nodes offered.
	AllocatableCPU    float64 `json:"allocatable_cpu_millis"`
	AllocatableMemory float64 `json:"allocatable_memory_bytes"`
	// System is what daemons took (most).
	SystemCPU    float64 `json:"system_cpu_millis"`
	SystemMemory float64 `json:"system_memory_bytes"`
	// Headroom is what placeholder pods held (last).
	HeadroomCPU    float64 `json:"headroom_cpu_millis"`
	HeadroomMemory float64 `json:"headroom_memory_bytes"`
	Nodes          float64 `json:"nodes"`
	// Pending is the most that Pending pods asked for, cluster-wide.
	PendingCPU    float64 `json:"pending_cpu_millis"`
	PendingMemory float64 `json:"pending_memory_bytes"`
	// Used is the most real use, NaN when metrics-server is missing.
	UsedCPU    float64 `json:"used_cpu_millis"`
	UsedMemory float64 `json:"used_memory_bytes"`
}

// EmptySample is a step with nothing known.
func EmptySample(at time.Time) Sample {
	n := math.NaN()
	return Sample{At: at, DemandCPU: n, DemandMemory: n, DemandPods: n, AllocatableCPU: n, AllocatableMemory: n,
		SystemCPU: n, SystemMemory: n, HeadroomCPU: n, HeadroomMemory: n, Nodes: n, PendingCPU: n, PendingMemory: n,
		UsedCPU: n, UsedMemory: n}
}

// Observe folds one snapshot of the pool into the sample.
func (s *Sample) Observe(p Pool, pendingCPU, pendingMemory int64) {
	most := func(cur *float64, v float64) {
		if math.IsNaN(*cur) || v > *cur {
			*cur = v
		}
	}
	least := func(cur *float64, v float64) {
		if math.IsNaN(*cur) || v < *cur {
			*cur = v
		}
	}
	most(&s.DemandCPU, float64(p.Demand.CPUMillis))
	most(&s.DemandMemory, float64(p.Demand.MemoryBytes))
	most(&s.DemandPods, float64(p.Demand.Pods))
	least(&s.AllocatableCPU, float64(p.Allocatable.CPUMillis))
	least(&s.AllocatableMemory, float64(p.Allocatable.MemoryBytes))
	most(&s.SystemCPU, float64(p.System.CPUMillis))
	most(&s.SystemMemory, float64(p.System.MemoryBytes))
	s.HeadroomCPU = float64(p.Headroom.CPUMillis)
	s.HeadroomMemory = float64(p.Headroom.MemoryBytes)
	s.Nodes = float64(p.Nodes)
	most(&s.PendingCPU, float64(pendingCPU))
	most(&s.PendingMemory, float64(pendingMemory))
	if p.Used != nil {
		most(&s.UsedCPU, float64(p.Used.CPUMillis))
		most(&s.UsedMemory, float64(p.Used.MemoryBytes))
	}
}

// Resource names a forecast series.
type Resource string

const (
	CPU    Resource = "cpu"
	Memory Resource = "memory"
)

// Resources Plimsoll forecasts.
var Forecasted = []Resource{CPU, Memory}

// Demand returns the sample's demand for r.
func (s Sample) Demand(r Resource) float64 {
	if r == CPU {
		return s.DemandCPU
	}
	return s.DemandMemory
}

// PoolKey names a pool across clusters.
type PoolKey struct {
	Cluster string `json:"cluster"`
	Pool    string `json:"pool"`
}

func (k PoolKey) String() string { return k.Cluster + "/" + k.Pool }

// ForecastRecord is a forecast made for one step, kept to measure coverage
// once the step's actual demand is known.
type ForecastRecord struct {
	PoolKey
	Resource Resource  `json:"resource"`
	Target   time.Time `json:"target"`
	MadeAt   time.Time `json:"made_at"`
	Model    string    `json:"model"`
	P50      float64   `json:"p50"`
	P90      float64   `json:"p90"`
	P99      float64   `json:"p99"`
	// Actual is nil until the step has passed.
	Actual *float64 `json:"actual,omitempty"`
}

// Coverage is how often actual demand stayed at or under the p90.
type Coverage struct {
	Resource Resource `json:"resource"`
	Covered  int      `json:"covered"`
	Total    int      `json:"total"`
}

// Ratio is Covered/Total, NaN with no data.
func (c Coverage) Ratio() float64 {
	if c.Total == 0 {
		return math.NaN()
	}
	return float64(c.Covered) / float64(c.Total)
}
