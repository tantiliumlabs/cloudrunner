package nodes

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

func TestPendingPodsNameThePoolsTheyCouldUse(t *testing.T) {
	buildTaint := corev1.Taint{Key: "kubeopera.io/builds", Value: "true", Effect: corev1.TaintEffectNoSchedule}
	in := CapacityInput{Cloud: "aws", Karpenter: fakeKarpenter{pools: []entity.NodePool{
		{Name: "general", Requirements: []entity.NodeRequirement{{Key: "topology.kubernetes.io/zone", Operator: "In", Values: []string{"a"}}}},
		{Name: "builds", Labels: map[string]string{"kubeopera.io/pool": "builds"},
			Taints: []entity.NodePoolTaint{{Key: buildTaint.Key, Value: "true", Effect: "NoSchedule"}}},
	}}}
	sel := func(k, v string) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{k: v} }
	}
	tolerant := func(p *corev1.Pod) {
		p.Spec.Tolerations = []corev1.Toleration{{Key: buildTaint.Key, Operator: corev1.TolerationOpExists}}
	}
	affinity := func(op corev1.NodeSelectorOperator, key string, vals ...string) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: key, Operator: op, Values: vals}}}}}}}
		}
	}
	want := map[string][]string{
		"plain":       {"general", "workers"},
		"build":       {"builds"},
		"zone-a":      {"general"},
		"zone-b":      {},
		"instance":    {"general"}, // Karpenter sets it: can't be ruled out
		"disk":        {"workers"},
		"not-workers": {"general"},
		"nowhere":     {},
	}
	s := snapshot(t, "v1.31.0", "31", in,
		// A cordoned, not-ready node is still what the group is made of.
		capNode("w1", map[string]string{"eks.amazonaws.com/nodegroup": "workers", "disk": "ssd"}, func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "node.kubernetes.io/unschedulable", Effect: corev1.TaintEffectNoSchedule}}
		}),
		capPod("plain", ""),
		capPod("build", "", tolerant, sel("kubeopera.io/pool", "builds")),
		capPod("zone-a", "", sel("topology.kubernetes.io/zone", "a")),
		capPod("zone-b", "", sel("topology.kubernetes.io/zone", "b")),
		capPod("instance", "", sel("node.kubernetes.io/instance-type", "m7i.large")),
		capPod("disk", "", affinity(corev1.NodeSelectorOpIn, "disk", "ssd")),
		capPod("not-workers", "", affinity(corev1.NodeSelectorOpDoesNotExist, "disk")),
		capPod("nowhere", "", sel("gpu", "yes")),
	)
	if len(s.Pending) != len(want) {
		t.Fatalf("%d pending", len(s.Pending))
	}
	for _, p := range s.Pending {
		if p.Pools == nil || !slices.Equal(p.Pools, want[p.Name]) {
			t.Errorf("%s: %v, want %v", p.Name, p.Pools, want[p.Name])
		}
	}
}
