package service

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// HeadroomService defines the interface for headroom management
type HeadroomService interface {
	// CalculateRequiredHeadroom calculates the required headroom for the cluster
	CalculateRequiredHeadroom(ctx context.Context, clusterConfig *entity.ClusterConfig) (entity.ResourceAllocation, error)

	// CalculateAvailableHeadroom calculates the available headroom in the cluster
	CalculateAvailableHeadroom(ctx context.Context, nodes []*entity.Node, clusterConfig *entity.ClusterConfig) (entity.ResourceAllocation, error)

	// HasSufficientHeadroom checks if the cluster has sufficient headroom
	HasSufficientHeadroom(ctx context.Context, nodes []*entity.Node, clusterConfig *entity.ClusterConfig) (bool, HeadroomAnalysis, error)

	// RequiresScaleUp determines if the cluster requires scaling up
	RequiresScaleUp(ctx context.Context, pendingPods []*entity.Pod, nodes []*entity.Node, clusterConfig *entity.ClusterConfig) (bool, ScaleUpAnalysis, error)

	// CalculateScaleUpRequirements calculates how many nodes are needed to fulfill pending pods
	CalculateScaleUpRequirements(ctx context.Context, pendingPods []*entity.Pod, instanceSpec InstanceTypeSpec, clusterConfig *entity.ClusterConfig) (ScaleUpRequirements, error)

	// RequiresScaleDown determines if the cluster requires scaling down
	RequiresScaleDown(ctx context.Context, nodes []*entity.Node, pods []*entity.Pod, clusterConfig *entity.ClusterConfig) (bool, ScaleDownAnalysis, error)

	// IdentifyNodesForRemoval identifies nodes that can be safely removed
	IdentifyNodesForRemoval(ctx context.Context, nodes []*entity.Node, pods []*entity.Pod, clusterConfig *entity.ClusterConfig) ([]string, error)

	// CalculateHeadroomUtilization calculates how much of the headroom is being used
	CalculateHeadroomUtilization(ctx context.Context, nodes []*entity.Node, clusterConfig *entity.ClusterConfig) (float64, error)
}

// HeadroomAnalysis represents the result of a headroom analysis
type HeadroomAnalysis struct {
	HasSufficient      bool
	RequiredHeadroom   entity.ResourceAllocation
	AvailableHeadroom  entity.ResourceAllocation
	HeadroomGap        entity.ResourceAllocation
	UtilizationPercent float64
	Message            string
}

// ScaleUpAnalysis represents the result of a scale-up analysis
type ScaleUpAnalysis struct {
	RequiresScaleUp   bool
	PendingPods       int
	RequiredInstances int
	RequiredResources entity.ResourceAllocation
	EstimatedCost     float64
	RecommendedAction string
	TimeToSchedule    string // Estimated time to schedule pending pods
}

// ScaleUpRequirements represents the requirements for scaling up
type ScaleUpRequirements struct {
	NodeCount         int
	ResourcesPerNode  entity.ResourceAllocation
	TotalResources    entity.ResourceAllocation
	EstimatedCost     float64
	TimeToProvisioned string
	InstanceType      string
}

// ScaleDownAnalysis represents the result of a scale-down analysis
type ScaleDownAnalysis struct {
	RequiresScaleDown     bool
	UnderutilizedNodes    []string
	ConsolidationPossible bool
	PotentialNodeCount    int
	PotentialSavings      float64
	RiskLevel             RiskLevel
	RecommendedAction     string
}

// RiskLevel represents the risk level of an operation
type RiskLevel string

const (
	RiskLevelLow      RiskLevel = "LOW"
	RiskLevelMedium   RiskLevel = "MEDIUM"
	RiskLevelHigh     RiskLevel = "HIGH"
	RiskLevelCritical RiskLevel = "CRITICAL"
)
