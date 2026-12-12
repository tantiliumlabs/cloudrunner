package nodes

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

func tainted(ts ...corev1.Taint) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Spec.Taints = append(n.Spec.Taints, ts...) }
}

func instance(id string) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Spec.ProviderID = "aws:///eu-north-1a/" + id }
}

func TestHeadroomTargetKarpenterUsesThePoolsTaints(t *testing.T) {
	kp := fakeKarpenter{pools: []entity.NodePool{{Name: "gpu",
		Taints:        []entity.NodePoolTaint{{Key: "nvidia.com/gpu", Value: "present", Effect: "NoSchedule"}},
		StartupTaints: []entity.NodePoolTaint{{Key: "cilium/agent-not-ready", Effect: "NoExecute"}}}}}
	in := CapacityInput{Karpenter: kp}
	tg, err := NewInspector(fake.NewClientset(), nil).HeadroomTarget(context.Background(), in, entity.PoolKarpenter, "gpu")
	if err != nil {
		t.Fatal(err)
	}
	if tg.NodeSelector["karpenter.sh/nodepool"] != "gpu" || len(tg.Tolerations) != 1 ||
		tg.Tolerations[0].Key != "nvidia.com/gpu" || tg.Tolerations[0].Value != "present" {
		t.Errorf("target = %+v", tg)
	}
	if _, err := NewInspector(fake.NewClientset(), nil).HeadroomTarget(context.Background(), in, entity.PoolKarpenter, "nope"); !errors.Is(err, port.ErrNodeGroupNotFound) {
		t.Errorf("missing pool: %v", err)
	}
	for _, in := range []CapacityInput{{}, {Karpenter: fakeKarpenter{err: karpenter.ErrNotInstalled}}} {
		if _, err := NewInspector(fake.NewClientset(), nil).HeadroomTarget(context.Background(), in, entity.PoolKarpenter, "gpu"); !errors.Is(err, port.ErrNotSupported) {
			t.Errorf("no Karpenter: %v", err)
		}
	}
}

func TestHeadroomTargetNodeGroupPicksALabelOnlyItsNodesHave(t *testing.T) {
	ctx := context.Background()
	gpuTaint := corev1.Taint{Key: "nvidia.com/gpu", Value: "present", Effect: corev1.TaintEffectNoSchedule}
	kube := fake.NewClientset(
		// TKS: groups found by instance ID, labelled with kubeopera.io/node-pool.
		capNode("g1", map[string]string{"kubeopera.io/node-pool": "gpu"}, tainted(gpuTaint,
			corev1.Taint{Key: "node.kubernetes.io/unreachable", Effect: corev1.TaintEffectNoExecute},
			corev1.Taint{Key: entity.PressureTaintKey, Effect: corev1.TaintEffectNoSchedule}), instance("i-1")),
		capNode("g2", map[string]string{"kubeopera.io/node-pool": "gpu"}, tainted(gpuTaint), instance("i-2")),
		capNode("w1", nil, instance("i-3")),
		capNode("cp", map[string]string{"node-role.kubernetes.io/control-plane": ""}),
	)
	in := CapacityInput{Cloud: "aws", TKS: true, Groups: map[string]string{"i-1": "dev-gpu-asg", "i-2": "dev-gpu-asg", "i-3": "dev-workers"}}
	i := NewInspector(kube, nil)

	tg, err := i.HeadroomTarget(ctx, in, entity.PoolNodeGroup, "dev-gpu-asg")
	if err != nil {
		t.Fatal(err)
	}
	if tg.NodeSelector["kubeopera.io/node-pool"] != "gpu" || len(tg.NodeSelector) != 1 {
		t.Errorf("selector = %v", tg.NodeSelector)
	}
	if len(tg.Tolerations) != 1 || tg.Tolerations[0].Key != "nvidia.com/gpu" {
		t.Errorf("tolerations = %+v: only the pool's own taint, not passing ones", tg.Tolerations)
	}

	// dev-workers carries no label of its own: placeholders can't be aimed.
	if _, err := i.HeadroomTarget(ctx, in, entity.PoolNodeGroup, "dev-workers"); !errors.Is(err, port.ErrNotSupported) {
		t.Errorf("unlabelled group: %v", err)
	}
	// An empty TKS group: no label is known.
	if _, err := i.HeadroomTarget(ctx, in, entity.PoolNodeGroup, "dev-empty"); !errors.Is(err, port.ErrNotSupported) {
		t.Errorf("empty TKS group: %v", err)
	}
	// An empty EKS managed group: new nodes will carry its label.
	tg, err = i.HeadroomTarget(ctx, CapacityInput{Cloud: "aws"}, entity.PoolNodeGroup, "eks-ng")
	if err != nil || tg.NodeSelector["eks.amazonaws.com/nodegroup"] != "eks-ng" {
		t.Errorf("empty EKS group: %+v %v", tg, err)
	}
}

func TestHeadroomTargetRefusesALabelSharedWithOtherNodes(t *testing.T) {
	kube := fake.NewClientset(
		capNode("a1", map[string]string{"eks.amazonaws.com/nodegroup": "a", "kubeopera.io/node-pool": "web"}),
		capNode("b1", map[string]string{"eks.amazonaws.com/nodegroup": "b", "kubeopera.io/node-pool": "web"}),
	)
	tg, err := NewInspector(kube, nil).HeadroomTarget(context.Background(), CapacityInput{Cloud: "aws"}, entity.PoolNodeGroup, "a")
	if err != nil || tg.NodeSelector["eks.amazonaws.com/nodegroup"] != "a" || len(tg.NodeSelector) != 1 {
		t.Errorf("target = %+v %v: kubeopera.io/node-pool=web would also pick group b", tg, err)
	}
}
