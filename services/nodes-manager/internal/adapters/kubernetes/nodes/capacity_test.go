package nodes

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

type fakeKarpenter struct {
	pools  []entity.NodePool
	claims []entity.NodeClaim
	err    error
}

func (f fakeKarpenter) ListNodePools(context.Context) ([]entity.NodePool, error) {
	return f.pools, f.err
}
func (f fakeKarpenter) ListNodeClaims(context.Context, string) ([]entity.NodeClaim, error) {
	return f.claims, f.err
}

func capNode(name string, labels map[string]string, change ...func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("4Gi"), corev1.ResourcePods: resource.MustParse("110"),
			},
		},
	}
	for _, f := range change {
		f(n)
	}
	return n
}

func capPod(name, node string, change ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop"},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("1Gi")},
		}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	if node == "" {
		p.Status.Phase = corev1.PodPending
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes"}}
	}
	for _, f := range change {
		f(p)
	}
	return p
}

func asHeadroom(p *corev1.Pod) {
	p.Labels = map[string]string{entity.HeadroomLabel: "true", entity.HeadroomPoolLabel: "general"}
}

func snapshot(t *testing.T, gitVersion, minor string, in CapacityInput, objs ...runtime.Object) *entity.CapacitySnapshot {
	t.Helper()
	kube := fake.NewClientset(objs...)
	kube.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{Major: "1", Minor: minor, GitVersion: gitVersion}
	s, err := NewInspector(kube, nil).Snapshot(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func findPool(t *testing.T, s *entity.CapacitySnapshot, name string) entity.CapacityPool {
	t.Helper()
	for _, p := range s.Pools {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no pool %q in %+v", name, s.Pools)
	return entity.CapacityPool{}
}

func TestSnapshotSeparatesDemandFromHeadroomAndDaemons(t *testing.T) {
	general := map[string]string{"karpenter.sh/nodepool": "general", "karpenter.sh/capacity-type": "spot"}
	s := snapshot(t, "v1.31.0", "31", CapacityInput{Cloud: "aws", TKS: true, Karpenter: fakeKarpenter{
		pools: []entity.NodePool{
			{Name: "general", ManagedBy: "flux", Limits: map[string]string{"cpu": "16"}},
			{Name: "empty"},
		},
		claims: []entity.NodeClaim{
			{Name: "a", NodePool: "general", Phase: "Ready", BootSeconds: 123},
			{Name: "b", NodePool: "general", Phase: "Registering"},
		},
	}},
		capNode("cp", map[string]string{"node-role.kubernetes.io/control-plane": ""}),
		capNode("w1", general),
		capNode("w2", general, func(n *corev1.Node) { n.Spec.Unschedulable = true }),
		capPod("on-cp", "cp"),
		capPod("app", "w1"),
		capPod("app2", "w2"),
		capPod("done", "w1", func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }),
		capPod("agent", "w1", func(p *corev1.Pod) { p.OwnerReferences = []metav1.OwnerReference{{Kind: "DaemonSet", Name: "agent"}} }),
		capPod("spare", "w1", asHeadroom),
		capPod("spare-waiting", "", asHeadroom),
		capPod("stuck", ""),
		capPod("leaving", "", func(p *corev1.Pod) {
			now := metav1.Now()
			p.DeletionTimestamp, p.Finalizers = &now, []string{"x/y"}
		}),
	)

	if !s.Complete {
		t.Fatalf("incomplete: %v", s.Warnings)
	}
	if len(s.Pools) != 2 {
		t.Fatalf("the control plane must not be a pool: %+v", s.Pools)
	}
	p := findPool(t, s, "general")
	one := entity.ResourceVector{CPUMillis: 500, MemoryBytes: 1 << 30, Pods: 1}
	two := entity.ResourceVector{CPUMillis: 1000, MemoryBytes: 2 << 30, Pods: 2}
	if p.Demand != two || p.System != one || p.Headroom != one {
		t.Errorf("demand %+v system %+v headroom %+v", p.Demand, p.System, p.Headroom)
	}
	// A cordoned node takes no new pods, so it isn't supply.
	if p.Nodes != 2 || p.SchedulableNodes != 1 || p.Allocatable.CPUMillis != 2000 {
		t.Errorf("nodes %d schedulable %d allocatable %+v", p.Nodes, p.SchedulableNodes, p.Allocatable)
	}
	if p.LaunchingNodes != 1 || p.SpotNodes != 2 || p.HeadroomPending != 1 || p.ManagedBy != "flux" || p.Limits["cpu"] != "16" {
		t.Errorf("pool = %+v", p)
	}
	if len(p.BootSeconds) != 1 || p.BootSeconds[0] != 123 {
		t.Errorf("boot = %v", p.BootSeconds)
	}
	if p.Used != nil {
		t.Error("use must be unknown without metrics-server, not zero")
	}
	if e := findPool(t, s, "empty"); e.Kind != entity.PoolKarpenter || e.Nodes != 0 {
		t.Errorf("a pool with no nodes can still grow: %+v", e)
	}
	if len(s.Pending) != 1 || s.Pending[0].Name != "stuck" || s.Pending[0].Request != one {
		t.Errorf("pending = %+v", s.Pending)
	}
	if c := s.Capabilities; c.Engine != entity.EngineKarpenter || !c.Spot || c.InPlaceResize || c.Cloud != "aws" {
		t.Errorf("capabilities = %+v", c)
	}
}

func TestDistributions(t *testing.T) {
	aks := capNode("n", map[string]string{"kubernetes.azure.com/cluster": "x", "kubernetes.azure.com/agentpool": "np"})
	for _, c := range []struct {
		name, gitVersion, minor, want string
		tks, inPlace                  bool
		node                          *corev1.Node
	}{
		{"tks", "v1.31.0", "31", "tks", true, false, capNode("n", nil)},
		{"eks", "v1.33.1-eks-abc123", "33+", "eks", false, true, capNode("n", nil)},
		// A tenant's EKS isn't TKS even if its row says so.
		{"eks marked tks", "v1.33.1-eks-abc123", "33+", "eks", true, true, capNode("n", nil)},
		{"gke", "v1.34.0-gke.100", "34", "gke", false, true, capNode("n", nil)},
		{"aks", "v1.32.5", "32", "aks", false, false, aks},
		{"other", "v1.35.0+k3s1", "35", "kubernetes", false, true, capNode("n", nil)},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := snapshot(t, c.gitVersion, c.minor, CapacityInput{TKS: c.tks}, c.node).Capabilities
			if got.Distribution != c.want || got.InPlaceResize != c.inPlace {
				t.Errorf("got %s, in place %t", got.Distribution, got.InPlaceResize)
			}
		})
	}
}

func TestNodeGroupPoolsOnEachCloud(t *testing.T) {
	s := snapshot(t, "v1.33.0", "33", CapacityInput{GroupsSupported: true, Groups: map[string]string{"i-1": "workers"}},
		capNode("eks", map[string]string{"eks.amazonaws.com/nodegroup": "eks-ng"}),
		capNode("gke", map[string]string{"cloud.google.com/gke-nodepool": "gke-np"}),
		capNode("aks", map[string]string{"kubernetes.azure.com/agentpool": "aks-np"}),
		capNode("tks", nil, func(n *corev1.Node) { n.Spec.ProviderID = "aws:///eu-north-1a/i-1" }),
		capNode("unknown", nil),
	)
	for _, name := range []string{"eks-ng", "gke-np", "aks-np", "workers"} {
		if p := findPool(t, s, name); p.Kind != entity.PoolNodeGroup || p.Nodes != 1 {
			t.Errorf("%s = %+v", name, p)
		}
	}
	if findPool(t, s, "other").Nodes != 1 || s.Capabilities.Engine != entity.EngineNone {
		t.Errorf("%+v", s)
	}
}

func TestAutoscalerIsFoundByItsStatus(t *testing.T) {
	cm := func(at time.Time) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "cluster-autoscaler-status",
			Annotations: map[string]string{caLastUpdated: at.UTC().String()}}}
	}
	if s := snapshot(t, "v1.33.0", "33", CapacityInput{}, cm(time.Now())); s.Capabilities.Engine != entity.EngineClusterAutoscaler {
		t.Errorf("running: %+v", s.Capabilities)
	}
	if s := snapshot(t, "v1.33.0", "33", CapacityInput{}, cm(time.Now().Add(-time.Hour))); s.Capabilities.ClusterAutoscaler {
		t.Error("one that stopped an hour ago counts as running")
	}
}

func TestSnapshotSaysWhenItIsIncomplete(t *testing.T) {
	for name, in := range map[string]CapacityInput{
		"karpenter":   {Karpenter: fakeKarpenter{err: errors.New("boom")}},
		"node groups": {GroupsSupported: true, GroupsErr: errors.New("denied")},
	} {
		if s := snapshot(t, "v1.33.0", "33", in); s.Complete || len(s.Warnings) != 1 {
			t.Errorf("%s: complete %t, warnings %v", name, s.Complete, s.Warnings)
		}
	}
	for name, in := range map[string]CapacityInput{
		"no karpenter":       {Karpenter: fakeKarpenter{err: karpenter.ErrNotInstalled}},
		"unsupported groups": {GroupsErr: errors.New("not supported")},
	} {
		if s := snapshot(t, "v1.33.0", "33", in); !s.Complete {
			t.Errorf("%s is normal, but: %v", name, s.Warnings)
		}
	}
}
