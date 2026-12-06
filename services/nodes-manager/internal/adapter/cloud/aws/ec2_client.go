package aws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapter/cloud"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/infrastructure/logger"
)

// EC2Client represents an AWS EC2 client wrapper
type EC2Client struct {
	client *ec2.Client
	region string
	logger logger.Logger
}

// NewEC2Client creates a new EC2Client
func NewEC2Client(region string, logger logger.Logger) (*EC2Client, error) {
	cfg, err := config.LoadDefaultConfig(context.Background(), config.WithRegion(region))
	if err != nil {
		logger.Error("Failed to load AWS config")
		return nil, err
	}

	return &EC2Client{
		client: ec2.NewFromConfig(cfg),
		region: region,
		logger: logger,
	}, nil
}

// DescribeInstances describes EC2 instances
func (ec *EC2Client) DescribeInstances(ctx context.Context, instanceIDs []string) ([]*cloud.InstanceInfo, error) {
	input := &ec2.DescribeInstancesInput{}

	if len(instanceIDs) > 0 {
		input.InstanceIds = instanceIDs
	}

	result, err := ec.client.DescribeInstances(ctx, input)
	if err != nil {
		ec.logger.Error("Failed to describe instances")
		return nil, err
	}

	instances := make([]*cloud.InstanceInfo, 0)
	for _, reservation := range result.Reservations {
		for _, instance := range reservation.Instances {
			info := &cloud.InstanceInfo{
				InstanceID:       aws.ToString(instance.InstanceId),
				State:            cloud.InstanceStatus(instance.State.Name),
				PublicIP:         aws.ToString(instance.PublicIpAddress),
				PrivateIP:        aws.ToString(instance.PrivateIpAddress),
				InstanceType:     string(instance.InstanceType),
				LaunchTime:       instance.LaunchTime.String(),
				AvailabilityZone: aws.ToString(instance.Placement.AvailabilityZone),
				Tags:             convertTags(instance.Tags),
			}
			instances = append(instances, info)
		}
	}

	return instances, nil
}

// GetInstanceStatus gets the status of an EC2 instance
func (ec *EC2Client) GetInstanceStatus(ctx context.Context, instanceID string) (cloud.InstanceStatus, error) {
	instances, err := ec.DescribeInstances(ctx, []string{instanceID})
	if err != nil {
		return cloud.InstanceStatusUnknown, err
	}

	if len(instances) == 0 {
		return cloud.InstanceStatusUnknown, nil
	}

	return instances[0].State, nil
}

// TerminateInstances terminates EC2 instances
func (ec *EC2Client) TerminateInstances(ctx context.Context, instanceIDs []string) error {
	if len(instanceIDs) == 0 {
		return nil
	}

	_, err := ec.client.TerminateInstances(ctx, &ec2.TerminateInstancesInput{
		InstanceIds: instanceIDs,
	})

	if err != nil {
		ec.logger.Error("Failed to terminate instances")
		return err
	}

	return nil
}

// CreateTags adds tags to EC2 instances
func (ec *EC2Client) CreateTags(ctx context.Context, resourceIDs []string, tags map[string]string) error {
	if len(resourceIDs) == 0 || len(tags) == 0 {
		return nil
	}

	tagList := make([]types.Tag, 0, len(tags))
	for k, v := range tags {
		key := k
		value := v
		tagList = append(tagList, types.Tag{
			Key:   &key,
			Value: &value,
		})
	}

	_, err := ec.client.CreateTags(ctx, &ec2.CreateTagsInput{
		Resources: resourceIDs,
		Tags:      tagList,
	})

	if err != nil {
		ec.logger.Error("Failed to create tags")
		return err
	}

	return nil
}

// DeleteTags removes tags from EC2 instances
func (ec *EC2Client) DeleteTags(ctx context.Context, resourceIDs []string, tagKeys []string) error {
	if len(resourceIDs) == 0 || len(tagKeys) == 0 {
		return nil
	}

	tags := make([]types.Tag, 0, len(tagKeys))
	for _, key := range tagKeys {
		k := key
		tags = append(tags, types.Tag{
			Key: &k,
		})
	}

	_, err := ec.client.DeleteTags(ctx, &ec2.DeleteTagsInput{
		Resources: resourceIDs,
		Tags:      tags,
	})

	if err != nil {
		ec.logger.Error("Failed to delete tags")
		return err
	}

	return nil
}

// convertTags converts EC2 tags to a map
func convertTags(tags []types.Tag) map[string]string {
	result := make(map[string]string)
	for _, tag := range tags {
		if tag.Key != nil && tag.Value != nil {
			result[*tag.Key] = *tag.Value
		}
	}
	return result
}
