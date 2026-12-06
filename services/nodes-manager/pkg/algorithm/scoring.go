package algorithm

import (
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// Scorer defines the interface for scoring algorithms
type Scorer interface {
	Score(pod *entity.Pod, node *entity.Node) float64
}

// MostRequestedResourcesScorer scores based on most requested resources
type MostRequestedResourcesScorer struct{}

// Score calculates a score based on most requested resources
func (mrs *MostRequestedResourcesScorer) Score(pod *entity.Pod, node *entity.Node) float64 {
	podResources := pod.GetTotalRequestedResources()
	available := node.TotalResources.Available(node.AllocatedResources)

	cpuScore := float64(podResources.CPUMillis) / float64(available.CPUMillis)
	memScore := float64(podResources.MemoryBytes) / float64(available.MemoryBytes)

	// Return the maximum score (most constrained resource)
	if cpuScore > memScore {
		return cpuScore
	}
	return memScore
}

// LeastRequestedResourcesScorer scores based on least requested resources
type LeastRequestedResourcesScorer struct{}

// Score calculates a score based on least requested resources
func (lrs *LeastRequestedResourcesScorer) Score(pod *entity.Pod, node *entity.Node) float64 {
	podResources := pod.GetTotalRequestedResources()
	available := node.TotalResources.Available(node.AllocatedResources)

	cpuScore := float64(podResources.CPUMillis) / float64(available.CPUMillis)
	memScore := float64(podResources.MemoryBytes) / float64(available.MemoryBytes)

	// Return the minimum score (least constrained resource)
	if cpuScore < memScore {
		return cpuScore
	}
	return memScore
}

// BalancedResourceAllocationScorer balances all resources
type BalancedResourceAllocationScorer struct{}

// Score calculates a balanced score across all resources
func (bra *BalancedResourceAllocationScorer) Score(pod *entity.Pod, node *entity.Node) float64 {
	podResources := pod.GetTotalRequestedResources()
	available := node.TotalResources.Available(node.AllocatedResources)

	cpuScore := float64(podResources.CPUMillis) / float64(available.CPUMillis)
	memScore := float64(podResources.MemoryBytes) / float64(available.MemoryBytes)

	// Return the average score
	return (cpuScore + memScore) / 2
}

// PriorityScorer scores based on pod priority
type PriorityScorer struct{}

// Score calculates a score based on pod priority
func (ps *PriorityScorer) Score(pod *entity.Pod, node *entity.Node) float64 {
	// Higher priority pods get higher scores
	return float64(pod.Priority) / 1000.0
}

// GetScorer returns a scorer based on strategy
func GetScorer(strategy string) Scorer {
	switch strategy {
	case "most_requested":
		return &MostRequestedResourcesScorer{}
	case "least_requested":
		return &LeastRequestedResourcesScorer{}
	case "balanced":
		return &BalancedResourceAllocationScorer{}
	case "priority":
		return &PriorityScorer{}
	default:
		return &BalancedResourceAllocationScorer{}
	}
}
