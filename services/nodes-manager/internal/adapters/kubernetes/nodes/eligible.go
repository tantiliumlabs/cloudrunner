package nodes

import (
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// Which pools a Pending pod could run on, by its node selector, required
// node affinity and tolerations. It leans towards yes: a pool is left out
// only when the pod certainly can't go there. Size isn't looked at, because
// the question is whose shortage this is, not whether a node fits today.

// setPendingPools fills in Pools on every pending pod.
func setPendingPools(s *entity.CapacitySnapshot, specs map[string]*corev1.Pod, nodes []corev1.Node,
	groups map[string]string, karpenterPools []entity.NodePool) {
	byPool := map[poolKey][]*corev1.Node{}
	for i := range nodes {
		k := poolOf(&nodes[i], groups)
		byPool[k] = append(byPool[k], &nodes[i])
	}
	templates := map[string]*entity.NodePool{}
	for i := range karpenterPools {
		templates[karpenterPools[i].Name] = &karpenterPools[i]
	}
	for i := range s.Pending {
		p := &s.Pending[i]
		pod := specs[p.Namespace+"/"+p.Name]
		p.Pools = []string{}
		for _, pool := range s.Pools {
			may := true
			if pool.Kind == entity.PoolKarpenter {
				if t := templates[pool.Name]; t != nil {
					may = fitsTemplate(pod, t)
				}
			} else if ns := byPool[poolKey{pool.Kind, pool.Name}]; len(ns) > 0 {
				may = slices.ContainsFunc(ns, func(n *corev1.Node) bool { return fitsNode(pod, n) })
			}
			if may && !slices.Contains(p.Pools, pool.Name) {
				p.Pools = append(p.Pools, pool.Name)
			}
		}
		sort.Strings(p.Pools)
	}
}

func fitsNode(pod *corev1.Pod, n *corev1.Node) bool {
	for i := range n.Spec.Taints {
		if !passing(n.Spec.Taints[i].Key) && !tolerates(pod, n.Spec.Taints[i]) {
			return false
		}
	}
	return selects(pod, func(key string) ([]string, bool) {
		v, ok := n.Labels[key]
		return []string{v}, ok
	}, func(string) bool { return false })
}

// fitsTemplate judges the nodes Karpenter would make for the pool.
func fitsTemplate(pod *corev1.Pod, np *entity.NodePool) bool {
	for _, t := range np.Taints {
		if !tolerates(pod, corev1.Taint{Key: t.Key, Value: t.Value, Effect: corev1.TaintEffect(t.Effect)}) {
			return false
		}
	}
	return selects(pod, func(key string) ([]string, bool) {
		if key == "karpenter.sh/nodepool" {
			return []string{np.Name}, true
		}
		if v, ok := np.Labels[key]; ok {
			return []string{v}, true
		}
		for _, r := range np.Requirements {
			if r.Key == key && r.Operator == "In" {
				return r.Values, true
			}
		}
		return nil, false
	}, func(key string) bool {
		// Karpenter and the cloud set these on the node itself; any other
		// label has to be in the pool, or Karpenter won't use it.
		if slices.ContainsFunc(np.Requirements, func(r entity.NodeRequirement) bool { return r.Key == key }) {
			return true
		}
		host, _, _ := strings.Cut(key, "/")
		return slices.ContainsFunc([]string{"kubernetes.io", "k8s.io", "karpenter.sh", "k8s.aws", "azure.com", "google.com"},
			func(d string) bool { return host == d || strings.HasSuffix(host, "."+d) })
	})
}

// selects says whether the pod's selector and required affinity can hold.
// values returns what a label may be; unknown says a missing label might
// still be set.
func selects(pod *corev1.Pod, values func(string) ([]string, bool), unknown func(string) bool) bool {
	holds := func(r corev1.NodeSelectorRequirement) bool {
		vs, ok := values(r.Key)
		if !ok && unknown(r.Key) {
			return true
		}
		switch r.Operator {
		case corev1.NodeSelectorOpIn:
			return ok && slices.ContainsFunc(vs, func(v string) bool { return slices.Contains(r.Values, v) })
		case corev1.NodeSelectorOpNotIn:
			return !ok || slices.ContainsFunc(vs, func(v string) bool { return !slices.Contains(r.Values, v) })
		case corev1.NodeSelectorOpDoesNotExist:
			return !ok
		}
		return ok // Exists; Gt and Lt aren't compared
	}
	for k, v := range pod.Spec.NodeSelector {
		if !holds(corev1.NodeSelectorRequirement{Key: k, Operator: corev1.NodeSelectorOpIn, Values: []string{v}}) {
			return false
		}
	}
	a := pod.Spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return true
	}
	// Any one term is enough.
	return slices.ContainsFunc(a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms, func(t corev1.NodeSelectorTerm) bool {
		return !slices.ContainsFunc(t.MatchExpressions, func(r corev1.NodeSelectorRequirement) bool { return !holds(r) })
	})
}

func tolerates(pod *corev1.Pod, t corev1.Taint) bool {
	if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
		return true
	}
	return slices.ContainsFunc(pod.Spec.Tolerations, func(o corev1.Toleration) bool {
		switch {
		case o.Effect != "" && o.Effect != t.Effect, o.Key != "" && o.Key != t.Key:
			return false
		case o.Operator == corev1.TolerationOpExists:
			return true
		}
		return o.Key != "" && o.Value == t.Value
	})
}

// passing taints come and go with a node's state and say nothing about
// who the pool is for.
func passing(key string) bool {
	host, _, _ := strings.Cut(key, "/")
	return host == "node.kubernetes.io" || host == "node.cloudprovider.kubernetes.io" || host == "karpenter.sh" ||
		key == "ToBeDeletedByClusterAutoscaler" || key == "DeletionCandidateOfClusterAutoscaler"
}
