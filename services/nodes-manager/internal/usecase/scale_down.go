package usecase

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/repository"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/service"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// ScaleDownUseCase handles the scale-down logic
type ScaleDownUseCase struct {
	provisionerService service.ProvisionerService
	headroomService    service.HeadroomService
	nodeRepository     repository.NodeRepository
	podRepository      repository.PodRepository
	metricsRepository  repository.MetricsRepository
	logger             logger.Logger
}

// NewScaleDownUseCase creates a new ScaleDownUseCase
func NewScaleDownUseCase(
	provisionerService service.ProvisionerService,
	headroomService service.HeadroomService,
	nodeRepository repository.NodeRepository,
	podRepository repository.PodRepository,
	metricsRepository repository.MetricsRepository,
	logger logger.Logger,
) *ScaleDownUseCase {
	return &ScaleDownUseCase{
		provisionerService: provisionerService,
		headroomService:    headroomService,
		nodeRepository:     nodeRepository,
		podRepository:      podRepository,
		metricsRepository:  metricsRepository,
		logger:             logger,
	}
}

// Execute performs the scale-down use case
func (u *ScaleDownUseCase) Execute(ctx context.Context, clusterID string, clusterConfig *entity.ClusterConfig) error {
	u.logger.Info(fmt.Sprintf("Starting scale-down use case for cluster: %s", clusterID))

	// Get all nodes
	nodes, err := u.nodeRepository.GetAll(ctx)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to get nodes: %v", err))
		return err
	}

	// Get all pods
	pods, err := u.podRepository.GetAll(ctx)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to get pods: %v", err))
		return err
	}

	// Check if scale-down is required
	requiresScaleDown, analysis, err := u.headroomService.RequiresScaleDown(ctx, nodes, pods, clusterConfig)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to analyze scale-down requirement: %v", err))
		return err
	}

	if !requiresScaleDown {
		u.logger.Info("Scale-down not required based on utilization analysis")
		return nil
	}

	u.logger.Info(fmt.Sprintf("Scale-down required. Analysis: %+v", analysis))

	// Check if we've reached min nodes
	if len(nodes)-len(analysis.UnderutilizedNodes) < clusterConfig.MinNodes {
		u.logger.Warn(fmt.Sprintf("Cannot scale down: would go below min nodes (%d)", clusterConfig.MinNodes))
		return fmt.Errorf("scale-down would go below min nodes limit")
	}

	// Identify nodes for removal
	nodesToRemove, err := u.headroomService.IdentifyNodesForRemoval(ctx, nodes, pods, clusterConfig)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to identify nodes for removal: %v", err))
		return err
	}

	if len(nodesToRemove) == 0 {
		u.logger.Info("No nodes identified for safe removal")
		return nil
	}

	u.logger.Info(fmt.Sprintf("Identified %d nodes for removal", len(nodesToRemove)))

	// Deprovision nodes
	removedCount := 0
	for _, nodeID := range nodesToRemove {
		node, err := u.nodeRepository.GetByID(ctx, nodeID)
		if err != nil {
			u.logger.Error(fmt.Sprintf("Failed to get node %s: %v", nodeID, err))
			continue
		}

		// Drain node (move pods to other nodes) - would be handled by drain logic
		u.logger.Info(fmt.Sprintf("Draining node: %s", node.Name))

		// Deprovision node
		if err := u.provisionerService.DeprovisionNode(ctx, node); err != nil {
			u.logger.Error(fmt.Sprintf("Failed to deprovision node %s: %v", node.Name, err))
			continue
		}

		// Update node state
		if err := u.nodeRepository.Update(ctx, node); err != nil {
			u.logger.Error(fmt.Sprintf("Failed to update node %s: %v", node.Name, err))
		}

		removedCount++
		u.logger.Info(fmt.Sprintf("Deprovisioned node: %s", node.Name))
	}

	u.logger.Info(fmt.Sprintf("Scale-down completed. Deprovisioned %d nodes out of %d identified",
		removedCount, len(nodesToRemove)))

	return nil
}

// ScaleDownResult represents the result of a scale-down operation
type ScaleDownResult struct {
	Success          bool
	NodesRemoved     int
	NodesIdentified  int
	ConsolidatedPods int
	Error            string
}
