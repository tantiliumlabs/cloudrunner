package usecase

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/repository"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/service"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// ScaleUpUseCase handles the scale-up logic
type ScaleUpUseCase struct {
	provisionerService service.ProvisionerService
	binPackingService  service.BinPackingService
	headroomService    service.HeadroomService
	nodeRepository     repository.NodeRepository
	podRepository      repository.PodRepository
	metricsRepository  repository.MetricsRepository
	logger             logger.Logger
}

// NewScaleUpUseCase creates a new ScaleUpUseCase
func NewScaleUpUseCase(
	provisionerService service.ProvisionerService,
	binPackingService service.BinPackingService,
	headroomService service.HeadroomService,
	nodeRepository repository.NodeRepository,
	podRepository repository.PodRepository,
	metricsRepository repository.MetricsRepository,
	logger logger.Logger,
) *ScaleUpUseCase {
	return &ScaleUpUseCase{
		provisionerService: provisionerService,
		binPackingService:  binPackingService,
		headroomService:    headroomService,
		nodeRepository:     nodeRepository,
		podRepository:      podRepository,
		metricsRepository:  metricsRepository,
		logger:             logger,
	}
}

// Execute performs the scale-up use case
func (u *ScaleUpUseCase) Execute(ctx context.Context, clusterID string, clusterConfig *entity.ClusterConfig) error {
	u.logger.Info(fmt.Sprintf("Starting scale-up use case for cluster: %s", clusterID))

	// Get all pending pods
	pendingPods, err := u.podRepository.GetPending(ctx)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to get pending pods: %v", err))
		return err
	}

	if len(pendingPods) == 0 {
		u.logger.Info("No pending pods found, scale-up not required")
		return nil
	}

	u.logger.Info(fmt.Sprintf("Found %d pending pods", len(pendingPods)))

	// Get all nodes
	nodes, err := u.nodeRepository.GetAll(ctx)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to get nodes: %v", err))
		return err
	}

	// Check if scale-up is required
	requiresScaleUp, analysis, err := u.headroomService.RequiresScaleUp(ctx, pendingPods, nodes, clusterConfig)
	if err != nil {
		u.logger.Error(fmt.Sprintf("Failed to analyze scale-up requirement: %v", err))
		return err
	}

	if !requiresScaleUp {
		u.logger.Info("Scale-up not required based on headroom analysis")
		return nil
	}

	u.logger.Info(fmt.Sprintf("Scale-up required. Analysis: %+v", analysis))

	// Check if we've reached max nodes
	if len(nodes)+analysis.RequiredInstances > clusterConfig.MaxNodes {
		u.logger.Warn(fmt.Sprintf("Cannot scale up: would exceed max nodes (%d). Current: %d, Required: %d",
			clusterConfig.MaxNodes, len(nodes), analysis.RequiredInstances))
		return fmt.Errorf("scale-up would exceed max nodes limit")
	}

	// Provision new nodes
	newNodes := make([]*entity.Node, 0, analysis.RequiredInstances)
	for i := 0; i < analysis.RequiredInstances; i++ {
		config := service.NodeProvisioningConfig{
			InstanceType: clusterConfig.PreferredInstanceType[entity.CloudProviderAWS],
			Zone:         "us-east-1a", // TODO: Make this configurable
		}

		node, err := u.provisionerService.ProvisionNode(ctx, clusterID, config)
		if err != nil {
			u.logger.Error(fmt.Sprintf("Failed to provision node %d: %v", i+1, err))
			// Continue trying to provision other nodes
			continue
		}

		newNodes = append(newNodes, node)
		u.logger.Info(fmt.Sprintf("Provisioned node: %s (instance: %s)", node.Name, node.InstanceID))

		// Save node to repository
		if err := u.nodeRepository.Create(ctx, node); err != nil {
			u.logger.Error(fmt.Sprintf("Failed to save node %s: %v", node.Name, err))
		}
	}

	u.logger.Info(fmt.Sprintf("Scale-up completed. Provisioned %d nodes out of %d required",
		len(newNodes), analysis.RequiredInstances))

	return nil
}

// ScaleUpResult represents the result of a scale-up operation
type ScaleUpResult struct {
	Success            bool
	NodesProvisioned   int
	NodesRequired      int
	PendingPodsCount   int
	ScheduledPodsCount int
	Error              string
}
