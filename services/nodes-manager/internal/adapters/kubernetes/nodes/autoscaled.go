package nodes

import (
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// managedNodePools: the cloud runs the cluster autoscaler and turns it on
// pool by pool.
func managedNodePools(distribution string) bool {
	return distribution == entity.DistributionAKS || distribution == entity.DistributionGKE
}

// NotAutoscaled: the cloud says no autoscaler resizes this node group.
func (in CapacityInput) NotAutoscaled(distribution, group string) bool {
	on, known := in.Autoscaled[group]
	return managedNodePools(distribution) && known && !on
}

// setAutoscaled fills in Autoscaled on AKS's and GKE's pools: from the
// cloud's own answer, or, where we have no access to the cloud account (a
// tenant's), from the groups the autoscaler's status names.
func setAutoscaled(s *entity.CapacitySnapshot, in CapacityInput, nodes []corev1.Node, status string) {
	if !managedNodePools(s.Capabilities.Distribution) {
		return
	}
	byPool := map[string][]*corev1.Node{}
	for i := range nodes {
		if k := poolOf(&nodes[i], in.Groups); k.kind == entity.PoolNodeGroup {
			byPool[k.name] = append(byPool[k.name], &nodes[i])
		}
	}
	for i := range s.Pools {
		p := &s.Pools[i]
		if p.Kind != entity.PoolNodeGroup {
			continue
		}
		if on, ok := in.Autoscaled[p.Name]; ok {
			p.Autoscaled = &on
		} else {
			p.Autoscaled = inStatus(status, byPool[p.Name])
		}
	}
}

// inStatus says whether the autoscaler's status names one of the nodes'
// cloud groups; nil when it can't be told.
func inStatus(status string, nodes []*corev1.Node) *bool {
	known := false
	for _, n := range nodes {
		g := cloudGroup(n)
		if g == "" {
			continue
		}
		known = true
		if strings.Contains(strings.ToLower(status), g) {
			return new(true)
		}
	}
	// A status that names no group of this kind says nothing about this one.
	if !known || !strings.Contains(status, "-vmss") && !strings.Contains(status, "-grp") {
		return nil
	}
	return new(false)
}

// cloudGroup is the scale set (AKS) or managed instance group (GKE) a node
// is in, as the autoscaler names it. A GKE node is its group's name with a
// random end: gke-c-pool-1a2b3c4d-wxyz is in gke-c-pool-1a2b3c4d-grp.
func cloudGroup(n *corev1.Node) string {
	id := strings.ToLower(n.Spec.ProviderID)
	if _, rest, ok := strings.Cut(id, "/virtualmachinescalesets/"); ok {
		name, _, _ := strings.Cut(rest, "/")
		return name
	}
	if strings.HasPrefix(id, "gce://") {
		name := id[strings.LastIndex(id, "/")+1:]
		if cut := strings.LastIndex(name, "-"); cut > 0 {
			return name[:cut] + "-grp"
		}
	}
	return ""
}
