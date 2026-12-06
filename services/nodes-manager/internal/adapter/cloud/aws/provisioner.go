package aws

import (
	"context"
	"fmt"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapter/cloud"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/service"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// Provisioner represents an AWS EC2 provisioner
type Provisioner struct {
	ec2Client *EC2Client
	config    *cloud.ProviderConfig
	logger    logger.Logger
}

// NewProvisioner creates a new AWS provisioner
func NewProvisioner(ec2Client *EC2Client, config *cloud.ProviderConfig, logger logger.Logger) *Provisioner {
	return &Provisioner{
		ec2Client: ec2Client,
		config:    config,
		logger:    logger,
	}
}

// ProvisionInstance provisions an EC2 instance via RunInstances
func (p *Provisioner) ProvisionInstance(ctx context.Context, cfg cloud.InstanceConfig) (*cloud.ProvisionedInstance, error) {
	p.logger.Info(fmt.Sprintf("Provisioning EC2 instance type=%s zone=%s", cfg.InstanceType, cfg.Zone))

	count := int32(1)
	if cfg.InstanceCount > 1 {
		count = int32(cfg.InstanceCount)
	}

	tagSpecs := buildTagSpecs(cfg.Tags)

	input := &ec2.RunInstancesInput{
		ImageId:      awssdk.String(p.config.ImageID),
		InstanceType: ec2types.InstanceType(cfg.InstanceType),
		MinCount:     awssdk.Int32(count),
		MaxCount:     awssdk.Int32(count),
		SubnetId:     awssdk.String(p.config.SubnetID),
		SecurityGroupIds: []string{p.config.SecurityGroupID},
		KeyName:      awssdk.String(p.config.KeyPairName),
		TagSpecifications: tagSpecs,
	}

	if cfg.Zone != "" {
		input.Placement = &ec2types.Placement{
			AvailabilityZone: awssdk.String(cfg.Zone),
		}
	}

	if cfg.UserData != "" {
		input.UserData = awssdk.String(cfg.UserData)
	}

	result, err := p.ec2Client.client.RunInstances(ctx, input)
	if err != nil {
		p.logger.Error(fmt.Sprintf("Failed to run instances: %v", err))
		return nil, fmt.Errorf("RunInstances failed: %w", err)
	}

	if len(result.Instances) == 0 {
		return nil, fmt.Errorf("RunInstances returned no instances")
	}

	inst := result.Instances[0]
	return &cloud.ProvisionedInstance{
		InstanceID:       awssdk.ToString(inst.InstanceId),
		State:            cloud.InstanceStatusPending,
		PrivateIP:        awssdk.ToString(inst.PrivateIpAddress),
		PublicIP:         awssdk.ToString(inst.PublicIpAddress),
		InstanceType:     string(inst.InstanceType),
		LaunchTime:       time.Now().UTC().Format(time.RFC3339),
		AvailabilityZone: awssdk.ToString(inst.Placement.AvailabilityZone),
		Tags:             cfg.Tags,
	}, nil
}

// TerminateInstance terminates an EC2 instance
func (p *Provisioner) TerminateInstance(ctx context.Context, instanceID string) error {
	p.logger.Info(fmt.Sprintf("Terminating EC2 instance %s", instanceID))
	return p.ec2Client.TerminateInstances(ctx, []string{instanceID})
}

// GetInstanceStatus gets the status of an instance
func (p *Provisioner) GetInstanceStatus(ctx context.Context, instanceID string) (cloud.InstanceStatus, error) {
	return p.ec2Client.GetInstanceStatus(ctx, instanceID)
}

// ListInstances lists all instances with optional tag filters
func (p *Provisioner) ListInstances(ctx context.Context, tags map[string]string) ([]*cloud.InstanceInfo, error) {
	filters := make([]ec2types.Filter, 0, len(tags))
	for k, v := range tags {
		key := "tag:" + k
		val := v
		filters = append(filters, ec2types.Filter{
			Name:   &key,
			Values: []string{val},
		})
	}

	result, err := p.ec2Client.client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
		Filters: filters,
	})
	if err != nil {
		return nil, err
	}

	instances := make([]*cloud.InstanceInfo, 0)
	for _, res := range result.Reservations {
		for _, inst := range res.Instances {
			instances = append(instances, &cloud.InstanceInfo{
				InstanceID:       awssdk.ToString(inst.InstanceId),
				State:            cloud.InstanceStatus(inst.State.Name),
				PublicIP:         awssdk.ToString(inst.PublicIpAddress),
				PrivateIP:        awssdk.ToString(inst.PrivateIpAddress),
				InstanceType:     string(inst.InstanceType),
				LaunchTime:       inst.LaunchTime.String(),
				AvailabilityZone: awssdk.ToString(inst.Placement.AvailabilityZone),
				Tags:             convertTags(inst.Tags),
			})
		}
	}
	return instances, nil
}

// GetInstanceType retrieves spec for a given instance type
func (p *Provisioner) GetInstanceType(ctx context.Context, instanceType string) (*service.InstanceTypeSpec, error) {
	result, err := p.ec2Client.client.DescribeInstanceTypes(ctx, &ec2.DescribeInstanceTypesInput{
		InstanceTypes: []ec2types.InstanceType{ec2types.InstanceType(instanceType)},
	})
	if err != nil {
		return nil, fmt.Errorf("DescribeInstanceTypes failed: %w", err)
	}

	if len(result.InstanceTypes) == 0 {
		return nil, fmt.Errorf("instance type %s not found", instanceType)
	}

	return convertInstanceType(result.InstanceTypes[0]), nil
}

// ListInstanceTypes lists all available instance types for the region
func (p *Provisioner) ListInstanceTypes(ctx context.Context) ([]service.InstanceTypeSpec, error) {
	var types []service.InstanceTypeSpec
	var nextToken *string

	for {
		result, err := p.ec2Client.client.DescribeInstanceTypes(ctx, &ec2.DescribeInstanceTypesInput{
			NextToken: nextToken,
		})
		if err != nil {
			return nil, fmt.Errorf("DescribeInstanceTypes failed: %w", err)
		}

		for _, it := range result.InstanceTypes {
			types = append(types, *convertInstanceType(it))
		}

		if result.NextToken == nil {
			break
		}
		nextToken = result.NextToken
	}

	return types, nil
}

// GetAvailabilityZones returns available AZs in the configured region
func (p *Provisioner) GetAvailabilityZones(ctx context.Context) ([]string, error) {
	result, err := p.ec2Client.client.DescribeAvailabilityZones(ctx, &ec2.DescribeAvailabilityZonesInput{})
	if err != nil {
		return nil, fmt.Errorf("DescribeAvailabilityZones failed: %w", err)
	}

	zones := make([]string, 0, len(result.AvailabilityZones))
	for _, az := range result.AvailabilityZones {
		if az.State == ec2types.AvailabilityZoneStateAvailable {
			zones = append(zones, awssdk.ToString(az.ZoneName))
		}
	}
	return zones, nil
}

// AddTags adds tags to an instance
func (p *Provisioner) AddTags(ctx context.Context, instanceID string, tags map[string]string) error {
	return p.ec2Client.CreateTags(ctx, []string{instanceID}, tags)
}

// RemoveTags removes tags from an instance
func (p *Provisioner) RemoveTags(ctx context.Context, instanceID string, tagKeys []string) error {
	return p.ec2Client.DeleteTags(ctx, []string{instanceID}, tagKeys)
}

// CreateSecurityGroup creates a security group
func (p *Provisioner) CreateSecurityGroup(ctx context.Context, name, description string) (string, error) {
	result, err := p.ec2Client.client.CreateSecurityGroup(ctx, &ec2.CreateSecurityGroupInput{
		GroupName:   awssdk.String(name),
		Description: awssdk.String(description),
		VpcId:       awssdk.String(p.config.VpcID),
	})
	if err != nil {
		return "", fmt.Errorf("CreateSecurityGroup failed: %w", err)
	}
	return awssdk.ToString(result.GroupId), nil
}

// DeleteSecurityGroup deletes a security group
func (p *Provisioner) DeleteSecurityGroup(ctx context.Context, groupID string) error {
	_, err := p.ec2Client.client.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{
		GroupId: awssdk.String(groupID),
	})
	return err
}

// EstimateCost estimates hourly cost (uses instance type pricing heuristic — no Pricing API dependency)
func (p *Provisioner) EstimateCost(ctx context.Context, cfg cloud.InstanceConfig, durationHours int) (float64, error) {
	spec, err := p.GetInstanceType(ctx, cfg.InstanceType)
	if err != nil {
		return 0, err
	}
	return spec.HourlyPrice * float64(durationHours), nil
}

// convertInstanceType maps EC2 InstanceTypeInfo to domain InstanceTypeSpec
func convertInstanceType(it ec2types.InstanceTypeInfo) *service.InstanceTypeSpec {
	spec := &service.InstanceTypeSpec{
		InstanceType: string(it.InstanceType),
	}

	if it.VCpuInfo != nil && it.VCpuInfo.DefaultVCpus != nil {
		spec.CPU = int64(*it.VCpuInfo.DefaultVCpus)
	}
	if it.MemoryInfo != nil && it.MemoryInfo.SizeInMiB != nil {
		spec.MemoryGB = *it.MemoryInfo.SizeInMiB / 1024
	}
	if it.InstanceStorageInfo != nil && it.InstanceStorageInfo.TotalSizeInGB != nil {
		spec.StorageGB = *it.InstanceStorageInfo.TotalSizeInGB
	}
	if it.GpuInfo != nil && len(it.GpuInfo.Gpus) > 0 {
		var total int32
		for _, g := range it.GpuInfo.Gpus {
			if g.Count != nil {
				total += *g.Count
			}
		}
		spec.GPU = total
	}
	if it.NetworkInfo != nil && it.NetworkInfo.NetworkPerformance != nil {
		// parse rough bandwidth from string like "Up to 10 Gigabit"
		spec.NetworkMbps = 0
	}

	return spec
}

func buildTagSpecs(tags map[string]string) []ec2types.TagSpecification {
	if len(tags) == 0 {
		return nil
	}
	t := make([]ec2types.Tag, 0, len(tags))
	for k, v := range tags {
		key, val := k, v
		t = append(t, ec2types.Tag{Key: &key, Value: &val})
	}
	return []ec2types.TagSpecification{
		{ResourceType: ec2types.ResourceTypeInstance, Tags: t},
	}
}
