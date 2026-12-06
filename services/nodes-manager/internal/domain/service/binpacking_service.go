package service

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// BinPackingService defines the interface for bin packing operations
type BinPackingService interface {
	// FindBestNodeForPod finds the best node to schedule a pod
	FindBestNodeForPod(ctx context.Context, pod *entity.Pod, nodes []*entity.Node) (*entity.Node, error)

	// CanSchedulePodOnNode checks if a pod can be scheduled on a node
	CanSchedulePodOnNode(ctx context.Context, pod *entity.Pod, node *entity.Node) (bool, string)

	// PackPodsOnNodes packs pending pods on available nodes using a specific strategy
	PackPodsOnNodes(ctx context.Context, pendingPods []*entity.Pod, nodes []*entity.Node, strategy entity.BinPackingStrategy) (map[string][]*entity.Pod, error)

	// CalculateScore calculates a score for scheduling a pod on a node
	CalculateScore(ctx context.Context, pod *entity.Pod, node *entity.Node) (float64, error)

	// CalculateFitness calculates the fitness of a pod on a node
	CalculateFitness(ctx context.Context, pod *entity.Pod, node *entity.Node) (float64, error)

	// GetWastedResources calculates wasted resources on a node
	GetWastedResources(ctx context.Context, node *entity.Node) (entity.ResourceAllocation, error)

	// GetFragmentation calculates fragmentation percentage on a node
	GetFragmentation(ctx context.Context, node *entity.Node) (float64, error)

	// OptimizeNodePacking optimizes the packing of pods on a node
	OptimizeNodePacking(ctx context.Context, node *entity.Node, pods []*entity.Pod) ([]PackingRecommendation, error)
}

// PackingRecommendation represents a recommendation for pod packing
type PackingRecommendation struct {
	Action           string // "MOVE", "DELETE", "CONSOLIDATE"
	Reason           string
	SourceNode       string
	TargetNode       string
	PodsAffected     []string
	PotentialSavings float64 // Cost savings potential
}

// BinPackingResult represents the result of a bin packing operation
type BinPackingResult struct {
	Scheduled   map[string][]*entity.Pod // node -> pods
	Unscheduled []*entity.Pod
	Stats       BinPackingStats
}

// BinPackingStats represents statistics about bin packing
type BinPackingStats struct {
	ScheduledPodCount   int
	UnscheduledPodCount int
	AverageUtilization  float64
	MaxUtilization      float64
	MinUtilization      float64
	Fragmentation       float64
	WastedCPU           int64
	WastedMemory        int64
}
