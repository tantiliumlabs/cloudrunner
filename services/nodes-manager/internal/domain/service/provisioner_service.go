package service

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// ProvisionerService defines the interface for node provisioning operations
type ProvisionerService interface {
	// ProvisionNode provisions a new node on the cloud provider
	ProvisionNode(ctx context.Context, clusterID string, config NodeProvisioningConfig) (*entity.Node, error)

	// DeprovisionNode deprovisions a node from the cloud provider
	DeprovisionNode(ctx context.Context, node *entity.Node) error

	// UpdateNodeStatus updates the status of a node
	UpdateNodeStatus(ctx context.Context, nodeID string, state entity.NodeState) error

	// GetInstanceType retrieves instance type specifications
	GetInstanceType(ctx context.Context, provider entity.CloudProvider, instanceType string) (*InstanceTypeSpec, error)

	// ListAvailableInstanceTypes lists available instance types for a provider
	ListAvailableInstanceTypes(ctx context.Context, provider entity.CloudProvider) ([]InstanceTypeSpec, error)

	// GetProvisioningStatus gets the status of a provisioning node
	GetProvisioningStatus(ctx context.Context, nodeID string) (ProvisioningStatus, error)
}

// NodeProvisioningConfig represents the configuration for provisioning a node
type NodeProvisioningConfig struct {
	InstanceType      string
	Zone              string
	Labels            map[string]string
	Taints            []entity.Taint
	PreexistingLabels map[string]string
	PreexistingTaints []entity.Taint
}

// InstanceTypeSpec represents specifications of an instance type
type InstanceTypeSpec struct {
	InstanceType string
	CPU          int64
	MemoryGB     int64
	StorageGB    int64
	GPU          int32
	NetworkMbps  int64
	HourlyPrice  float64
	Provider     entity.CloudProvider
}

// ToResourceAllocation converts instance spec to resource allocation
func (its InstanceTypeSpec) ToResourceAllocation() entity.ResourceAllocation {
	return entity.ResourceAllocation{
		CPUMillis:    its.CPU * 1000, // Convert to millicores
		MemoryBytes:  its.MemoryGB * 1024 * 1024 * 1024,
		StorageBytes: its.StorageGB * 1024 * 1024 * 1024,
		GPUs:         its.GPU,
	}
}

// ProvisioningStatus represents the status of a provisioning operation
type ProvisioningStatus string

const (
	ProvisioningStatusPending    ProvisioningStatus = "PENDING"
	ProvisioningStatusInProgress ProvisioningStatus = "IN_PROGRESS"
	ProvisioningStatusCompleted  ProvisioningStatus = "COMPLETED"
	ProvisioningStatusFailed     ProvisioningStatus = "FAILED"
	ProvisioningStatusCancelled  ProvisioningStatus = "CANCELLED"
)

// ProvisioningError represents an error during provisioning
type ProvisioningError struct {
	NodeID  string
	Message string
	Code    string
	Err     error
}

func (pe ProvisioningError) Error() string {
	if pe.Err != nil {
		return fmt.Sprintf("provisioning error for node %s: %s (code: %s): %v", pe.NodeID, pe.Message, pe.Code, pe.Err)
	}
	return fmt.Sprintf("provisioning error for node %s: %s (code: %s)", pe.NodeID, pe.Message, pe.Code)
}

// IsRetryable determines if the error can be retried
func (pe ProvisioningError) IsRetryable() bool {
	retryableCodes := map[string]bool{
		"QUOTA_EXCEEDED":      true,
		"SERVICE_UNAVAILABLE": true,
		"INTERNAL_ERROR":      true,
		"DEADLINE_EXCEEDED":   true,
		"TEMPORARY_FAILURE":   true,
	}
	return retryableCodes[pe.Code]
}
