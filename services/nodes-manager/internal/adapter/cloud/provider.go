package cloud

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/service"
)

// CloudProvider defines the interface for cloud providers
type CloudProvider interface {
	// ProvisionInstance provisions a new instance
	ProvisionInstance(ctx context.Context, config InstanceConfig) (*ProvisionedInstance, error)

	// TerminateInstance terminates an instance
	TerminateInstance(ctx context.Context, instanceID string) error

	// GetInstanceStatus gets the status of an instance
	GetInstanceStatus(ctx context.Context, instanceID string) (InstanceStatus, error)

	// ListInstances lists all instances
	ListInstances(ctx context.Context, tags map[string]string) ([]*InstanceInfo, error)

	// GetInstanceType gets information about an instance type
	GetInstanceType(ctx context.Context, instanceType string) (*service.InstanceTypeSpec, error)

	// ListInstanceTypes lists available instance types
	ListInstanceTypes(ctx context.Context) ([]service.InstanceTypeSpec, error)

	// AddTags adds tags to an instance
	AddTags(ctx context.Context, instanceID string, tags map[string]string) error

	// RemoveTags removes tags from an instance
	RemoveTags(ctx context.Context, instanceID string, tagKeys []string) error

	// CreateSecurityGroup creates a security group
	CreateSecurityGroup(ctx context.Context, name, description string) (string, error)

	// DeleteSecurityGroup deletes a security group
	DeleteSecurityGroup(ctx context.Context, groupID string) error

	// GetAvailabilityZones gets available zones in the region
	GetAvailabilityZones(ctx context.Context) ([]string, error)

	// EstimateCost estimates the cost for a configuration
	EstimateCost(ctx context.Context, config InstanceConfig, durationHours int) (float64, error)
}

// InstanceConfig represents the configuration for provisioning an instance
type InstanceConfig struct {
	InstanceType      string
	ImageID           string
	KeyPairName       string
	Zone              string
	SubnetID          string
	SecurityGroupIDs  []string
	UserData          string
	Tags              map[string]string
	RootVolumeSize    int // GB
	RootVolumeType    string
	IamInstanceRole   string
	MonitoringEnabled bool
	InstanceCount     int
}

// ProvisionedInstance represents a provisioned instance
type ProvisionedInstance struct {
	InstanceID       string
	State            InstanceStatus
	PublicIP         string
	PrivateIP        string
	InstanceType     string
	LaunchTime       string
	AvailabilityZone string
	Tags             map[string]string
}

// InstanceInfo represents information about an instance
type InstanceInfo struct {
	InstanceID       string
	State            InstanceStatus
	PublicIP         string
	PrivateIP        string
	InstanceType     string
	LaunchTime       string
	AvailabilityZone string
	Tags             map[string]string
	CPUCount         int
	MemoryGB         int
}

// InstanceStatus represents the status of an instance
type InstanceStatus string

const (
	InstanceStatusPending     InstanceStatus = "PENDING"
	InstanceStatusRunning     InstanceStatus = "RUNNING"
	InstanceStatusStopping    InstanceStatus = "STOPPING"
	InstanceStatusStopped     InstanceStatus = "STOPPED"
	InstanceStatusTerminating InstanceStatus = "TERMINATING"
	InstanceStatusTerminated  InstanceStatus = "TERMINATED"
	InstanceStatusRebooting   InstanceStatus = "REBOOTING"
	InstanceStatusUnknown     InstanceStatus = "UNKNOWN"
)

// ProviderConfig represents configuration for a cloud provider
type ProviderConfig struct {
	Provider        entity.CloudProvider
	Region          string
	CredentialsPath string
	ProjectID       string // For GCP
	AssumeRoleARN   string // For AWS
	SubnetID        string
	SecurityGroupID string
	KeyPairName     string
	ImageID         string
	VpcID           string
}

// ConvertToEntity converts cloud instance to domain entity
func ConvertToEntity(instance *ProvisionedInstance, provider entity.CloudProvider) *entity.Node {
	node := &entity.Node{
		InstanceID:    instance.InstanceID,
		InstanceType:  instance.InstanceType,
		CloudProvider: provider,
		Zone:          instance.AvailabilityZone,
		Labels:        make(map[string]string),
		Taints:        make([]entity.Taint, 0),
		Pods:          make([]string, 0),
	}

	// Map tags to labels
	for k, v := range instance.Tags {
		node.Labels[k] = v
	}

	return node
}
