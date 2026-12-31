// Package aws serves node groups backed by EC2 Auto Scaling groups.
package aws

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/smithy-go"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// API is the slice of the Auto Scaling client this adapter uses, so tests
// can stub it.
type API interface {
	DescribeAutoScalingGroups(ctx context.Context, in *autoscaling.DescribeAutoScalingGroupsInput, opts ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error)
	DescribeScalingActivities(ctx context.Context, in *autoscaling.DescribeScalingActivitiesInput, opts ...func(*autoscaling.Options)) (*autoscaling.DescribeScalingActivitiesOutput, error)
	UpdateAutoScalingGroup(ctx context.Context, in *autoscaling.UpdateAutoScalingGroupInput, opts ...func(*autoscaling.Options)) (*autoscaling.UpdateAutoScalingGroupOutput, error)
	TerminateInstanceInAutoScalingGroup(ctx context.Context, in *autoscaling.TerminateInstanceInAutoScalingGroupInput, opts ...func(*autoscaling.Options)) (*autoscaling.TerminateInstanceInAutoScalingGroupOutput, error)
}

// Tags that mark how a group is managed.
const (
	caTagPrefix     = "k8s.io/cluster-autoscaler/"
	caEnabledTag    = "k8s.io/cluster-autoscaler/enabled"
	clusterTag      = "kubeopera.io/cluster"
	managedByTag    = "ManagedBy"
	kubernetesTagKV = "kubernetes.io/cluster/" // kubernetes.io/cluster/<name> = owned
	// protectedTag = true makes a group read-only here; so does
	// Role=database (the dev database group predates the tag).
	protectedTag = "kubeopera.io/protected"
	roleTag      = "Role"
	// limitsTag names what owns min and max (e.g. night-mode).
	limitsTag = "kubeopera.io/limits-managed-by"
)

// Provider implements port.NodeGroupProvider for AWS. One client per
// region, created on first use with the default credential chain.
type Provider struct {
	defaultRegion string
	newClient     func(ctx context.Context, region string) (API, error)

	mu      sync.Mutex
	clients map[string]API
}

// New returns an AWS provider. defaultRegion is used when the cluster's
// region is unknown.
func New(defaultRegion string) *Provider {
	return &Provider{
		defaultRegion: defaultRegion,
		newClient: func(ctx context.Context, region string) (API, error) {
			cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
			if err != nil {
				return nil, err
			}
			return autoscaling.NewFromConfig(cfg), nil
		},
		clients: map[string]API{},
	}
}

// NewWithClient returns a provider using api for every region -- for tests.
func NewWithClient(api API) *Provider {
	return &Provider{
		newClient: func(context.Context, string) (API, error) { return api, nil },
		clients:   map[string]API{},
	}
}

func (p *Provider) Provider() string { return "aws" }

func (p *Provider) client(ctx context.Context, scope port.ClusterScope) (API, string, error) {
	region := scope.Region
	if region == "" {
		region = p.defaultRegion
	}
	if region == "" {
		return nil, "", fmt.Errorf("%w: the cluster's AWS region is unknown (set AWS_REGION)", port.ErrNotConfigured)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.clients[region]; ok {
		return c, region, nil
	}
	c, err := p.newClient(ctx, region)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", port.ErrNotConfigured, err)
	}
	p.clients[region] = c
	return c, region, nil
}

// List returns the Auto Scaling groups belonging to the cluster: tagged
// k8s.io/cluster-autoscaler/<cluster>, kubeopera.io/cluster=<cluster> or
// kubernetes.io/cluster/<cluster>.
func (p *Provider) List(ctx context.Context, scope port.ClusterScope) ([]entity.NodeGroup, error) {
	api, region, err := p.client(ctx, scope)
	if err != nil {
		return nil, err
	}
	groups, err := p.describe(ctx, api, nil)
	if err != nil {
		return nil, err
	}
	out := []entity.NodeGroup{}
	for idx := range groups {
		if belongsTo(&groups[idx], scope.ClusterName) {
			out = append(out, toNodeGroup(&groups[idx], region))
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// Get returns one group with its instances and recent scaling activity.
func (p *Provider) Get(ctx context.Context, scope port.ClusterScope, id string) (*entity.NodeGroup, error) {
	api, region, err := p.client(ctx, scope)
	if err != nil {
		return nil, err
	}
	g, err := p.one(ctx, api, scope, id)
	if err != nil {
		return nil, err
	}
	ng := toNodeGroup(g, region)
	act, err := api.DescribeScalingActivities(ctx, &autoscaling.DescribeScalingActivitiesInput{
		AutoScalingGroupName: aws.String(id), MaxRecords: aws.Int32(20),
	})
	if err == nil {
		for _, a := range act.Activities {
			sa := entity.ScalingActivity{
				Status:      string(a.StatusCode),
				Description: aws.ToString(a.Description),
				Cause:       aws.ToString(a.Cause),
			}
			if a.StartTime != nil {
				sa.Time = *a.StartTime
			}
			ng.Activity = append(ng.Activity, sa)
		}
	}
	return &ng, nil
}

// SetSize changes min/max/desired. Only those three fields are ever sent:
// the IAM policy for this service denies everything else on purpose.
func (p *Provider) SetSize(ctx context.Context, scope port.ClusterScope, id string, change entity.SizeChange) error {
	api, _, err := p.client(ctx, scope)
	if err != nil {
		return err
	}
	if _, err := p.one(ctx, api, scope, id); err != nil {
		return err
	}
	in := &autoscaling.UpdateAutoScalingGroupInput{AutoScalingGroupName: aws.String(id)}
	if change.Min != nil {
		in.MinSize = aws.Int32(int32(*change.Min))
	}
	if change.Max != nil {
		in.MaxSize = aws.Int32(int32(*change.Max))
	}
	if change.Desired != nil {
		in.DesiredCapacity = aws.Int32(int32(*change.Desired))
	}
	_, err = api.UpdateAutoScalingGroup(ctx, in)
	return mapError(err)
}

// ReplaceInstance terminates an instance of the group without lowering
// desired capacity, so the group launches a replacement. The instance must
// belong to the group.
func (p *Provider) ReplaceInstance(ctx context.Context, scope port.ClusterScope, id, instanceID string) error {
	return p.terminate(ctx, scope, id, instanceID, false)
}

// RemoveInstance terminates an instance of the group and lowers desired by
// one. AWS refuses it when that would go below the group's min.
func (p *Provider) RemoveInstance(ctx context.Context, scope port.ClusterScope, id, instanceID string) error {
	return p.terminate(ctx, scope, id, instanceID, true)
}

func (p *Provider) terminate(ctx context.Context, scope port.ClusterScope, id, instanceID string, decrement bool) error {
	api, _, err := p.client(ctx, scope)
	if err != nil {
		return err
	}
	g, err := p.one(ctx, api, scope, id)
	if err != nil {
		return err
	}
	member := false
	for _, i := range g.Instances {
		if aws.ToString(i.InstanceId) == instanceID {
			member = true
		}
	}
	if !member {
		return fmt.Errorf("%w: instance %s is not in %s", port.ErrInvalid, instanceID, id)
	}
	_, err = api.TerminateInstanceInAutoScalingGroup(ctx, &autoscaling.TerminateInstanceInAutoScalingGroupInput{
		InstanceId: aws.String(instanceID), ShouldDecrementDesiredCapacity: aws.Bool(decrement),
	})
	return mapError(err)
}

// one returns the named group, refusing groups that aren't the cluster's.
func (p *Provider) one(ctx context.Context, api API, scope port.ClusterScope, id string) (*astypes.AutoScalingGroup, error) {
	groups, err := p.describe(ctx, api, []string{id})
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 || !belongsTo(&groups[0], scope.ClusterName) {
		return nil, port.ErrNodeGroupNotFound
	}
	return &groups[0], nil
}

func (p *Provider) describe(ctx context.Context, api API, names []string) ([]astypes.AutoScalingGroup, error) {
	var out []astypes.AutoScalingGroup
	in := &autoscaling.DescribeAutoScalingGroupsInput{AutoScalingGroupNames: names}
	for {
		resp, err := api.DescribeAutoScalingGroups(ctx, in)
		if err != nil {
			return nil, mapError(err)
		}
		out = append(out, resp.AutoScalingGroups...)
		if resp.NextToken == nil || *resp.NextToken == "" {
			return out, nil
		}
		in.NextToken = resp.NextToken
	}
}

func belongsTo(g *astypes.AutoScalingGroup, cluster string) bool {
	if cluster == "" {
		return false
	}
	for _, t := range g.Tags {
		k, v := aws.ToString(t.Key), aws.ToString(t.Value)
		switch {
		case k == caTagPrefix+cluster, k == kubernetesTagKV+cluster:
			return true
		case k == clusterTag && v == cluster:
			return true
		}
	}
	return false
}

func toNodeGroup(g *astypes.AutoScalingGroup, region string) entity.NodeGroup {
	ng := entity.NodeGroup{
		ID: aws.ToString(g.AutoScalingGroupName), Name: aws.ToString(g.AutoScalingGroupName),
		Provider: "aws", Region: region, Zones: g.AvailabilityZones,
		Min: int(aws.ToInt32(g.MinSize)), Max: int(aws.ToInt32(g.MaxSize)), Desired: int(aws.ToInt32(g.DesiredCapacity)),
		InstanceTypes: []string{}, Instances: []entity.NodeGroupInstance{}, Details: map[string]any{},
	}
	for _, t := range g.Tags {
		k, v := aws.ToString(t.Key), aws.ToString(t.Value)
		if k == caEnabledTag && strings.EqualFold(v, "true") {
			ng.AutoscalerManaged = true
		}
		if k == managedByTag && strings.EqualFold(v, "terraform") {
			ng.TerraformManaged = true
		}
		if k == "Name" {
			ng.Details["name_tag"] = v
		}
		switch {
		case k == protectedTag && strings.EqualFold(v, "true"):
			ng.Protected, ng.ProtectedReason = true, "tagged "+protectedTag+"=true"
		case k == roleTag && strings.EqualFold(v, "database") && !ng.Protected:
			ng.Protected, ng.ProtectedReason = true, "it runs the database node"
		case k == limitsTag && v != "":
			ng.LimitsManagedBy = v
		}
	}
	if mip := g.MixedInstancesPolicy; mip != nil {
		if lt := mip.LaunchTemplate; lt != nil {
			for _, o := range lt.Overrides {
				if it := aws.ToString(o.InstanceType); it != "" {
					ng.InstanceTypes = append(ng.InstanceTypes, it)
				}
			}
			if spec := lt.LaunchTemplateSpecification; spec != nil {
				ng.Details["launch_template"] = aws.ToString(spec.LaunchTemplateName) + " v" + aws.ToString(spec.Version)
			}
		}
		if d := mip.InstancesDistribution; d != nil {
			ng.CapacityMix = &entity.CapacityMix{
				OnDemandBase:       int(aws.ToInt32(d.OnDemandBaseCapacity)),
				OnDemandPercentage: int(aws.ToInt32(d.OnDemandPercentageAboveBaseCapacity)),
				SpotStrategy:       aws.ToString(d.SpotAllocationStrategy),
			}
		}
	} else if lt := g.LaunchTemplate; lt != nil {
		ng.Details["launch_template"] = aws.ToString(lt.LaunchTemplateName) + " v" + aws.ToString(lt.Version)
	}
	if g.HealthCheckType != nil {
		ng.Details["health_check"] = aws.ToString(g.HealthCheckType)
	}
	if g.CapacityRebalance != nil {
		ng.Details["capacity_rebalance"] = *g.CapacityRebalance
	}
	// Without a mixed-instances override list, the types in use are the
	// instances' own.
	fromInstances := len(ng.InstanceTypes) == 0
	seenType := map[string]bool{}
	for _, i := range g.Instances {
		inst := entity.NodeGroupInstance{
			ID: aws.ToString(i.InstanceId), InstanceType: aws.ToString(i.InstanceType),
			Zone: aws.ToString(i.AvailabilityZone), State: string(i.LifecycleState), Health: aws.ToString(i.HealthStatus),
		}
		ng.Instances = append(ng.Instances, inst)
		if i.LifecycleState == astypes.LifecycleStateInService {
			ng.Current++
		}
		if fromInstances && inst.InstanceType != "" && !seenType[inst.InstanceType] {
			seenType[inst.InstanceType] = true
			ng.InstanceTypes = append(ng.InstanceTypes, inst.InstanceType)
		}
	}
	return ng
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "AccessDenied", "AccessDeniedException", "UnauthorizedOperation":
			return fmt.Errorf("%w: %s", port.ErrForbidden, apiErr.ErrorMessage())
		case "ScalingActivityInProgress", "ResourceInUse", "ResourceContention":
			return fmt.Errorf("%w: %s", port.ErrConflict, apiErr.ErrorMessage())
		case "ValidationError":
			return fmt.Errorf("%w: %s", port.ErrInvalid, apiErr.ErrorMessage())
		}
	}
	if strings.Contains(err.Error(), "no EC2 IMDS role found") || strings.Contains(err.Error(), "failed to refresh cached credentials") {
		return fmt.Errorf("%w: %v", port.ErrNotConfigured, err)
	}
	return err
}
