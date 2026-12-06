package gcp

import (
	"context"
	"strconv"

	compute "cloud.google.com/go/compute/apiv1"
	computepb "cloud.google.com/go/compute/apiv1/computepb"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapter/cloud"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// ComputeClient represents a GCP Compute Engine client wrapper
type ComputeClient struct {
	client    *compute.InstancesClient
	projectID string
	region    string
	logger    logger.Logger
}

// NewComputeClient creates a new GCP Compute client
func NewComputeClient(ctx context.Context, projectID, region string, logger logger.Logger) (*ComputeClient, error) {
	client, err := compute.NewInstancesRESTClient(ctx)
	if err != nil {
		logger.Error("Failed to create GCP Compute client")
		return nil, err
	}

	return &ComputeClient{
		client:    client,
		projectID: projectID,
		region:    region,
		logger:    logger,
	}, nil
}

// ListInstances lists instances in a zone
func (gc *ComputeClient) ListInstances(ctx context.Context, zone string) ([]*cloud.InstanceInfo, error) {
	req := &computepb.ListInstancesRequest{
		Project: gc.projectID,
		Zone:    zone,
	}

	it := gc.client.List(ctx, req)
	instances := make([]*cloud.InstanceInfo, 0)

	for {
		instance, err := it.Next()
		if err != nil {
			break // End of iterator
		}

		info := &cloud.InstanceInfo{
			InstanceID:   strconv.FormatUint(*instance.Id, 10),
			State:        cloud.InstanceStatus(*instance.Status),
			InstanceType: *instance.MachineType,
			LaunchTime:   *instance.CreationTimestamp,
		}

		// Extract tags
		info.Tags = make(map[string]string)
		for k, v := range instance.Labels {
			info.Tags[k] = v
		}

		instances = append(instances, info)
	}

	return instances, nil
}

// GetInstanceStatus gets the status of an instance
func (gc *ComputeClient) GetInstanceStatus(ctx context.Context, zone, instanceName string) (cloud.InstanceStatus, error) {
	req := &computepb.GetInstanceRequest{
		Project:  gc.projectID,
		Zone:     zone,
		Instance: instanceName,
	}

	instance, err := gc.client.Get(ctx, req)
	if err != nil {
		gc.logger.Error("Failed to get instance status")
		return cloud.InstanceStatusUnknown, err
	}

	return cloud.InstanceStatus(*instance.Status), nil
}

// SetInstanceLabels sets labels on an instance
func (gc *ComputeClient) SetInstanceLabels(ctx context.Context, zone, instanceName string, labels map[string]string) error {
	// TODO: Implement using SetLabels method
	gc.logger.Info("Setting labels on instance")
	return nil
}

// Close closes the compute client
func (gc *ComputeClient) Close() error {
	return gc.client.Close()
}
