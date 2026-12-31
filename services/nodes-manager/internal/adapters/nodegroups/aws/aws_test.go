package aws

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/smithy-go"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

type stubAPI struct {
	groups  []astypes.AutoScalingGroup
	updates    []*autoscaling.UpdateAutoScalingGroupInput
	updErr     error
	terminated []*autoscaling.TerminateInstanceInAutoScalingGroupInput
}

func (s *stubAPI) TerminateInstanceInAutoScalingGroup(_ context.Context, in *autoscaling.TerminateInstanceInAutoScalingGroupInput, _ ...func(*autoscaling.Options)) (*autoscaling.TerminateInstanceInAutoScalingGroupOutput, error) {
	s.terminated = append(s.terminated, in)
	return &autoscaling.TerminateInstanceInAutoScalingGroupOutput{}, nil
}

func (s *stubAPI) DescribeAutoScalingGroups(_ context.Context, in *autoscaling.DescribeAutoScalingGroupsInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error) {
	if len(in.AutoScalingGroupNames) == 0 {
		return &autoscaling.DescribeAutoScalingGroupsOutput{AutoScalingGroups: s.groups}, nil
	}
	var out []astypes.AutoScalingGroup
	for _, g := range s.groups {
		for _, n := range in.AutoScalingGroupNames {
			if aws.ToString(g.AutoScalingGroupName) == n {
				out = append(out, g)
			}
		}
	}
	return &autoscaling.DescribeAutoScalingGroupsOutput{AutoScalingGroups: out}, nil
}

func (s *stubAPI) DescribeScalingActivities(context.Context, *autoscaling.DescribeScalingActivitiesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeScalingActivitiesOutput, error) {
	return &autoscaling.DescribeScalingActivitiesOutput{Activities: []astypes.Activity{{StatusCode: "Successful", Description: aws.String("Launching a new EC2 instance")}}}, nil
}

func (s *stubAPI) UpdateAutoScalingGroup(_ context.Context, in *autoscaling.UpdateAutoScalingGroupInput, _ ...func(*autoscaling.Options)) (*autoscaling.UpdateAutoScalingGroupOutput, error) {
	s.updates = append(s.updates, in)
	return &autoscaling.UpdateAutoScalingGroupOutput{}, s.updErr
}

func tag(k, v string) astypes.TagDescription { return astypes.TagDescription{Key: aws.String(k), Value: aws.String(v)} }

func fixture() *stubAPI {
	return &stubAPI{groups: []astypes.AutoScalingGroup{
		{
			AutoScalingGroupName: aws.String("dev-workers"), MinSize: aws.Int32(0), MaxSize: aws.Int32(9), DesiredCapacity: aws.Int32(6),
			AvailabilityZones: []string{"eu-north-1a"},
			Tags:              []astypes.TagDescription{tag("k8s.io/cluster-autoscaler/enabled", "true"), tag("k8s.io/cluster-autoscaler/dev-kubeopera", "owned"), tag("ManagedBy", "terraform"), tag("kubeopera.io/limits-managed-by", "night-mode")},
			MixedInstancesPolicy: &astypes.MixedInstancesPolicy{
				LaunchTemplate: &astypes.LaunchTemplate{Overrides: []astypes.LaunchTemplateOverrides{{InstanceType: aws.String("t3.medium")}, {InstanceType: aws.String("t3.large")}}},
				InstancesDistribution: &astypes.InstancesDistribution{OnDemandBaseCapacity: aws.Int32(1), OnDemandPercentageAboveBaseCapacity: aws.Int32(0), SpotAllocationStrategy: aws.String("price-capacity-optimized")},
			},
			Instances: []astypes.Instance{
				{InstanceId: aws.String("i-1"), LifecycleState: astypes.LifecycleStateInService, InstanceType: aws.String("t3.medium")},
				{InstanceId: aws.String("i-2"), LifecycleState: astypes.LifecycleStatePending, InstanceType: aws.String("t3.large")},
			},
		},
		{
			AutoScalingGroupName: aws.String("dev-database"), MinSize: aws.Int32(0), MaxSize: aws.Int32(1), DesiredCapacity: aws.Int32(1),
			Tags:      []astypes.TagDescription{tag("kubernetes.io/cluster/dev-kubeopera", "owned"), tag("Role", "database")},
			Instances: []astypes.Instance{{InstanceId: aws.String("i-db"), LifecycleState: astypes.LifecycleStateInService, InstanceType: aws.String("t3.medium")}},
		},
		{AutoScalingGroupName: aws.String("someone-elses"), MaxSize: aws.Int32(3), Tags: []astypes.TagDescription{tag("k8s.io/cluster-autoscaler/other", "owned")}},
	}}
}

var scope = port.ClusterScope{ClusterID: "c1", ClusterName: "dev-kubeopera", Provider: "aws", Region: "eu-north-1"}

func TestListOnlyTheClustersGroups(t *testing.T) {
	p := NewWithClient(fixture())
	groups, err := p.List(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].ID != "dev-database" || groups[1].ID != "dev-workers" {
		t.Fatalf("groups = %+v", groups)
	}
	w := groups[1]
	if w.Min != 0 || w.Max != 9 || w.Desired != 6 || w.Current != 1 || !w.AutoscalerManaged || !w.TerraformManaged {
		t.Errorf("workers = %+v", w)
	}
	if len(w.InstanceTypes) != 2 || w.CapacityMix == nil || w.CapacityMix.OnDemandBase != 1 {
		t.Errorf("types %v, mix %+v", w.InstanceTypes, w.CapacityMix)
	}
	if w.Protected || w.LimitsManagedBy != "night-mode" {
		t.Errorf("workers: protected %v, limits managed by %q; want false, night-mode", w.Protected, w.LimitsManagedBy)
	}
	if db := groups[0]; !db.Protected || db.ProtectedReason == "" {
		t.Errorf("database group must be protected (Role=database): %+v", db)
	}
	if db := groups[0]; len(db.InstanceTypes) != 1 || db.InstanceTypes[0] != "t3.medium" || db.AutoscalerManaged {
		t.Errorf("database = %+v", db)
	}
}

func TestSetSizeSendsOnlySizes(t *testing.T) {
	api := fixture()
	p := NewWithClient(api)
	max := 8
	if err := p.SetSize(context.Background(), scope, "dev-workers", entity.SizeChange{Max: &max}); err != nil {
		t.Fatal(err)
	}
	u := api.updates[0]
	if aws.ToInt32(u.MaxSize) != 8 || u.MinSize != nil || u.DesiredCapacity != nil || u.LaunchTemplate != nil || u.MixedInstancesPolicy != nil {
		t.Errorf("update = %+v", u)
	}
}

func TestRefusesOtherClustersGroups(t *testing.T) {
	api := fixture()
	p := NewWithClient(api)
	max := 5
	if err := p.SetSize(context.Background(), scope, "someone-elses", entity.SizeChange{Max: &max}); !errors.Is(err, port.ErrNodeGroupNotFound) {
		t.Fatalf("err = %v", err)
	}
	if len(api.updates) != 0 {
		t.Error("another cluster's group was updated")
	}
	if _, err := p.Get(context.Background(), scope, "someone-elses"); !errors.Is(err, port.ErrNodeGroupNotFound) {
		t.Errorf("get: %v", err)
	}
}

func TestMapsAWSErrors(t *testing.T) {
	api := fixture()
	api.updErr = &smithy.GenericAPIError{Code: "AccessDenied", Message: "not allowed"}
	p := NewWithClient(api)
	d := 7
	if err := p.SetSize(context.Background(), scope, "dev-workers", entity.SizeChange{Desired: &d}); !errors.Is(err, port.ErrForbidden) {
		t.Errorf("access denied: %v", err)
	}
	api.updErr = &smithy.GenericAPIError{Code: "ScalingActivityInProgress", Message: "busy"}
	if err := p.SetSize(context.Background(), scope, "dev-workers", entity.SizeChange{Desired: &d}); !errors.Is(err, port.ErrConflict) {
		t.Errorf("in progress: %v", err)
	}
}

func TestGetIncludesActivity(t *testing.T) {
	g, err := NewWithClient(fixture()).Get(context.Background(), scope, "dev-workers")
	if err != nil || len(g.Activity) != 1 || len(g.Instances) != 2 {
		t.Fatalf("group = %+v, %v", g, err)
	}
}

func TestNoRegion(t *testing.T) {
	p := New("")
	if _, err := p.List(context.Background(), port.ClusterScope{ClusterName: "x"}); !errors.Is(err, port.ErrNotConfigured) {
		t.Errorf("err = %v", err)
	}
}

func TestReplaceInstanceKeepsDesiredAndChecksMembership(t *testing.T) {
	api := fixture()
	p := NewWithClient(api)
	if err := p.ReplaceInstance(context.Background(), scope, "dev-workers", "i-1"); err != nil {
		t.Fatal(err)
	}
	if len(api.terminated) != 1 || aws.ToString(api.terminated[0].InstanceId) != "i-1" || aws.ToBool(api.terminated[0].ShouldDecrementDesiredCapacity) {
		t.Fatalf("terminate calls = %+v; want i-1 without decrementing desired", api.terminated)
	}
	if err := p.ReplaceInstance(context.Background(), scope, "dev-workers", "i-db"); !errors.Is(err, port.ErrInvalid) {
		t.Errorf("an instance of another group: err = %v, want ErrInvalid", err)
	}
	if len(api.terminated) != 1 {
		t.Error("terminated an instance that isn't in the group")
	}
}

func TestRemoveInstanceLowersDesired(t *testing.T) {
	api := fixture()
	p := NewWithClient(api)
	if err := p.RemoveInstance(context.Background(), scope, "dev-workers", "i-1"); err != nil {
		t.Fatal(err)
	}
	if len(api.terminated) != 1 || !aws.ToBool(api.terminated[0].ShouldDecrementDesiredCapacity) {
		t.Errorf("terminate calls = %+v; want desired lowered, or a replacement is launched", api.terminated)
	}
	if err := p.RemoveInstance(context.Background(), scope, "dev-workers", "i-db"); !errors.Is(err, port.ErrInvalid) {
		t.Errorf("another group's instance: %v", err)
	}
}
