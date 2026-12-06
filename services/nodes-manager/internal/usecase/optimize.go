package usecase

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/repository"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/service"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// OptimizeUseCase handles the cluster optimization logic
type OptimizeUseCase struct {
	binPackingService service.BinPackingService
	headroomService   service.HeadroomService
	nodeRepository    repository.NodeRepository
	podRepository     repository.PodRepository
	metricsRepository repository.MetricsRepository
	logger            logger.Logger
}

// NewOptimizeUseCase creates a new OptimizeUseCase
func NewOptimizeUseCase(
	binPackingService service.BinPackingService,
	headroomService service.HeadroomService,
	nodeRepository repository.NodeRepository,
	podRepository repository.PodRepository,
	metricsRepository repository.MetricsRepository,
	logger logger.Logger,
) *OptimizeUseCase {
	return &OptimizeUseCase{
		binPackingService: binPackingService,
		headroomService:   headroomService,
		nodeRepository:    nodeRepository,
		podRepository:     podRepository,
		metricsRepository: metricsRepository,
		logger:            logger,
	}
}

// Execute performs the optimization use case
func (u *OptimizeUseCase) Execute(ctx context.Context, clusterID string, clusterConfig *entity.ClusterConfig) error {
	u.logger.Info(fmt.Sprintf("Starting optimization use case for cluster: %s", clusterID))

	// Get all nodes and pods
	nodes, err := u.nodeRepository.GetAll(ctx)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to get nodes: %v", err))
		return err
	}

	pods, err := u.podRepository.GetAll(ctx)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to get pods: %v", err))
		return err
	}

	// Get pending pods
	pendingPods, err := u.podRepository.GetPending(ctx)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to get pending pods: %v", err))
		return err
	}

	// Analyze current state
	analysis := u.analyzeClusterState(ctx, nodes, pods, pendingPods, clusterConfig)
	u.logger.Info(fmt.Sprintf("Cluster analysis: %+v", analysis))

	// Generate optimization recommendations
	recommendations := u.generateRecommendations(ctx, analysis, nodes, pendingPods, clusterConfig)
	u.logger.Info(fmt.Sprintf("Generated %d optimization recommendations", len(recommendations)))

	// Apply recommendations if in optimize mode
	if !clusterConfig.DryRunMode {
		for _, rec := range recommendations {
			u.logger.Info(fmt.Sprintf("Applying recommendation: %s (reason: %s)", rec.Action, rec.Reason))
			// TODO: Apply recommendations based on action type
		}
	} else {
		u.logger.Info("Dry run mode enabled - not applying recommendations")
	}

	return nil
}

// ClusterStateAnalysis represents the analysis of cluster state
type ClusterStateAnalysis struct {
	TotalNodes             int
	ReadyNodes             int
	PendingPods            int
	RunningPods            int
	FailedPods             int
	AverageNodeUtilization float64
	MaxNodeUtilization     float64
	MinNodeUtilization     float64
	WastedResources        entity.ResourceAllocation
	Fragmentation          float64
	CanConsolidate         bool
	CanSpareNodes          int
}

// analyzeClusterState analyzes the current state of the cluster
func (u *OptimizeUseCase) analyzeClusterState(
	ctx context.Context,
	nodes []*entity.Node,
	pods []*entity.Pod,
	pendingPods []*entity.Pod,
	clusterConfig *entity.ClusterConfig,
) ClusterStateAnalysis {
	analysis := ClusterStateAnalysis{
		TotalNodes:  len(nodes),
		PendingPods: len(pendingPods),
	}

	// Count ready nodes
	for _, node := range nodes {
		if node.State == entity.NodeStateReady {
			analysis.ReadyNodes++
		}
	}

	// Count pods by status
	for _, pod := range pods {
		switch pod.Status {
		case entity.PodStatusRunning:
			analysis.RunningPods++
		case entity.PodStatusFailed:
			analysis.FailedPods++
		}
	}

	// Calculate utilization metrics
	var totalUtilization float64
	for _, node := range nodes {
		metrics, err := u.metricsRepository.GetNodeMetrics(ctx, node.ID)
		if err != nil {
			u.logger.Warn(fmt.Sprintf("Failed to get metrics for node %s: %v", node.ID, err))
			continue
		}

		util := metrics.GetUtilizationPercentage()
		totalUtilization += util

		if util > analysis.MaxNodeUtilization {
			analysis.MaxNodeUtilization = util
		}
		if analysis.MinNodeUtilization == 0 || util < analysis.MinNodeUtilization {
			analysis.MinNodeUtilization = util
		}
	}

	if len(nodes) > 0 {
		analysis.AverageNodeUtilization = totalUtilization / float64(len(nodes))
	}

	return analysis
}

// generateRecommendations generates optimization recommendations
func (u *OptimizeUseCase) generateRecommendations(
	ctx context.Context,
	analysis ClusterStateAnalysis,
	nodes []*entity.Node,
	pendingPods []*entity.Pod,
	clusterConfig *entity.ClusterConfig,
) []service.PackingRecommendation {
	recommendations := make([]service.PackingRecommendation, 0)

	// Recommendation 1: Consolidate pods if fragmentation is high
	if analysis.Fragmentation > 0.5 {
		recommendations = append(recommendations, service.PackingRecommendation{
			Action: "CONSOLIDATE",
			Reason: "High fragmentation detected - consolidate pods to reduce node count",
		})
	}

	// Recommendation 2: Scale down if minimum utilization is too low
	if analysis.AverageNodeUtilization < clusterConfig.ScaleDownThreshold {
		recommendations = append(recommendations, service.PackingRecommendation{
			Action: "SCALE_DOWN",
			Reason: fmt.Sprintf("Cluster utilization (%.2f%%) below scale-down threshold (%.2f%%)",
				analysis.AverageNodeUtilization, clusterConfig.ScaleDownThreshold),
		})
	}

	// Recommendation 3: Scale up if pending pods exist
	if analysis.PendingPods > 0 && analysis.AverageNodeUtilization > clusterConfig.ScaleUpThreshold {
		recommendations = append(recommendations, service.PackingRecommendation{
			Action: "SCALE_UP",
			Reason: fmt.Sprintf("Pending pods (%d) and high utilization (%.2f%%) detected",
				analysis.PendingPods, analysis.AverageNodeUtilization),
		})
	}

	return recommendations
}

// OptimizeResult represents the result of an optimization operation
type OptimizeResult struct {
	Success              bool
	RecommendationsCount int
	ConsolidatedPods     int
	PotentialSavings     float64
	Error                string
}
