package nodes

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/headroom"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// poolLabelKeys name a node's group on each distribution; the last is TKS's.
var poolLabelKeys = []string{
	"eks.amazonaws.com/nodegroup", "cloud.google.com/gke-nodepool",
	"kubernetes.azure.com/agentpool", "alpha.eksctl.io/nodegroup-name",
	"kubeopera.io/node-pool",
}

// emptyGroupLabel is the label a new node of a managed group will carry,
// for a group with no nodes yet.
var emptyGroupLabel = map[string]string{
	"aws": "eks.amazonaws.com/nodegroup", "gcp": "cloud.google.com/gke-nodepool", "azure": "kubernetes.azure.com/agentpool",
}

// HeadroomTarget says where a pool's placeholders must run so they land on
// that pool's nodes, and on a new node of that pool when they are pushed out.
func (i *Inspector) HeadroomTarget(ctx context.Context, in CapacityInput, kind, pool string) (headroom.Target, error) {
	if err := headroom.ValidPool(kind, pool); err != nil {
		return headroom.Target{}, err
	}
	t := headroom.Target{Kind: kind, Pool: pool}
	if kind == entity.PoolKarpenter {
		if in.Karpenter == nil {
			return t, fmt.Errorf("%w: Karpenter isn't available on this cluster", port.ErrNotSupported)
		}
		pools, err := in.Karpenter.ListNodePools(ctx)
		if errors.Is(err, karpenter.ErrNotInstalled) {
			return t, fmt.Errorf("%w: Karpenter isn't installed on this cluster", port.ErrNotSupported)
		}
		if err != nil {
			return t, err
		}
		for _, p := range pools {
			if p.Name != pool {
				continue
			}
			t.NodeSelector = map[string]string{"karpenter.sh/nodepool": pool}
			// Startup taints are left out: Karpenter expects them to clear.
			for _, tn := range p.Taints {
				t.Tolerations = append(t.Tolerations, toleration(tn.Key, tn.Value, corev1.TaintEffect(tn.Effect)))
			}
			return t, nil
		}
		return t, fmt.Errorf("%w: no Karpenter NodePool %q", port.ErrNodeGroupNotFound, pool)
	}

	list, err := i.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return t, fmt.Errorf("list nodes: %w", err)
	}
	var in1, out []*corev1.Node
	for idx := range list.Items {
		n := &list.Items[idx]
		if isControlPlane(roles(n)) {
			continue
		}
		if k := poolOf(n, in.Groups); k.kind == entity.PoolNodeGroup && k.name == pool {
			in1 = append(in1, n)
		} else {
			out = append(out, n)
		}
	}
	if len(in1) == 0 {
		key := emptyGroupLabel[in.Cloud]
		if in.TKS || key == "" {
			return t, fmt.Errorf("%w: node group %q has no nodes, so no label is known to place placeholders on it; set the group's size instead",
				port.ErrNotSupported, pool)
		}
		t.NodeSelector = map[string]string{key: pool}
		return t, nil
	}
	key, value := selectorFor(in1, out)
	if key == "" {
		return t, fmt.Errorf("%w: no node label picks out exactly node group %q's nodes, so placeholders can't be aimed at it; label them with kubeopera.io/node-pool, or set the group's size instead",
			port.ErrNotSupported, pool)
	}
	t.NodeSelector = map[string]string{key: value}
	t.Tolerations = poolTolerations(in1)
	return t, nil
}

// selectorFor finds a label every node of the pool has with one value, and
// no other node has with that value.
func selectorFor(pool, others []*corev1.Node) (string, string) {
next:
	for _, key := range poolLabelKeys {
		value := pool[0].Labels[key]
		if value == "" {
			continue
		}
		for _, n := range pool[1:] {
			if n.Labels[key] != value {
				continue next
			}
		}
		for _, n := range others {
			if n.Labels[key] == value {
				continue next
			}
		}
		return key, value
	}
	return "", ""
}

// poolTolerations tolerates the pool's own taints, not the passing ones
// that mark a node as unhealthy, leaving, or under pressure.
func poolTolerations(nodes []*corev1.Node) []corev1.Toleration {
	seen := map[string]corev1.Toleration{}
	for _, n := range nodes {
		for _, tn := range n.Spec.Taints {
			if transientTaint(tn.Key) {
				continue
			}
			tl := toleration(tn.Key, tn.Value, tn.Effect)
			seen[tl.Key+"="+tl.Value+":"+string(tl.Effect)] = tl
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]corev1.Toleration, 0, len(keys))
	for _, k := range keys {
		out = append(out, seen[k])
	}
	return out
}

func transientTaint(key string) bool {
	switch key {
	case "ToBeDeletedByClusterAutoscaler", "DeletionCandidateOfClusterAutoscaler",
		"karpenter.sh/disrupted", "karpenter.sh/unregistered", entity.PressureTaintKey:
		return true
	}
	return strings.HasPrefix(key, "node.kubernetes.io/") || strings.HasPrefix(key, "node.cloudprovider.kubernetes.io/")
}

func toleration(key, value string, effect corev1.TaintEffect) corev1.Toleration {
	if value == "" {
		return corev1.Toleration{Key: key, Operator: corev1.TolerationOpExists, Effect: effect}
	}
	return corev1.Toleration{Key: key, Operator: corev1.TolerationOpEqual, Value: value, Effect: effect}
}
