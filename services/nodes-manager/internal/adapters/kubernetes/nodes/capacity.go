package nodes

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// KarpenterReader is what the snapshot needs from Karpenter.
type KarpenterReader interface {
	ListNodePools(ctx context.Context) ([]entity.NodePool, error)
	ListNodeClaims(ctx context.Context, nodePool string) ([]entity.NodeClaim, error)
}

// CapacityInput is what is already known about the cluster.
type CapacityInput struct {
	Cloud string
	// TKS: the cluster is Tantilium's own (unless it proves to be a cloud's
	// managed Kubernetes).
	TKS       bool
	Karpenter KarpenterReader // nil: not available
	// Groups maps instance ID to node group name, for nodes that carry no
	// node group label. GroupsErr is why it couldn't be read; GroupsSupported
	// is false on clouds whose node groups can't be managed yet.
	Groups map[string]string
	// Autoscaled says which node groups their cloud autoscales. Used on AKS
	// and GKE only: elsewhere it is a tag, which doesn't prove one runs.
	Autoscaled      map[string]bool
	GroupsErr       error
	GroupsSupported bool
}

const (
	// Self-hosted cluster-autoscaler, GKE's and AKS's all publish their
	// state here, so one read finds any of them.
	caStatusNamespace = "kube-system"
	caStatusConfigMap = "cluster-autoscaler-status"
	// A status older than this belongs to an autoscaler that has stopped.
	caStatusMaxAge = 10 * time.Minute
	caLastUpdated  = "cluster-autoscaler.kubernetes.io/last-updated"

	capacityTypeKey = "karpenter.sh/capacity-type"
)

// Snapshot reads the cluster's capacity. It fails only when nodes or pods
// can't be listed; anything else missing makes the snapshot incomplete.
func (i *Inspector) Snapshot(ctx context.Context, in CapacityInput) (*entity.CapacitySnapshot, error) {
	// ResourceVersion 0 is served from the API server's cache: this runs
	// every minute on every cluster and needn't reach etcd.
	opts := metav1.ListOptions{ResourceVersion: "0"}
	nodeList, err := i.kube.CoreV1().Nodes().List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	podList, err := i.kube.CoreV1().Pods("").List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}

	s := &entity.CapacitySnapshot{TakenAt: time.Now().UTC(), Complete: true,
		Pools: []entity.CapacityPool{}, Pending: []entity.PendingPod{}, Warnings: []string{}}
	warn := func(format string, args ...any) {
		s.Complete = false
		s.Warnings = append(s.Warnings, fmt.Sprintf(format, args...))
	}

	var karpenterPools []entity.NodePool
	var claims []entity.NodeClaim
	hasKarpenter := false
	if in.Karpenter != nil {
		karpenterPools, err = in.Karpenter.ListNodePools(ctx)
		if err == nil {
			claims, err = in.Karpenter.ListNodeClaims(ctx, "")
		}
		switch {
		case err == nil:
			hasKarpenter = true
		case errors.Is(err, karpenter.ErrNotInstalled):
		default:
			warn("Karpenter could not be read: %v", err)
		}
	}
	if in.GroupsSupported && in.GroupsErr != nil {
		warn("node groups could not be read: %v", in.GroupsErr)
	}

	var caStatus string
	s.Capabilities, caStatus = i.capabilities(ctx, in, nodeList.Items, karpenterPools, hasKarpenter, warn)
	i.buildPools(ctx, s, in, nodeList.Items, podList.Items, karpenterPools, claims)
	setAutoscaled(s, in, nodeList.Items, caStatus)
	s.Pending = pendingPods(podList.Items)
	specs := make(map[string]*corev1.Pod, len(s.Pending))
	for idx := range podList.Items {
		if p := &podList.Items[idx]; p.Spec.NodeName == "" {
			specs[p.Namespace+"/"+p.Name] = p
		}
	}
	setPendingPools(s, specs, nodeList.Items, in.Groups, karpenterPools)
	return s, nil
}

func (i *Inspector) capabilities(ctx context.Context, in CapacityInput, nodes []corev1.Node,
	pools []entity.NodePool, hasKarpenter bool, warn func(string, ...any)) (entity.ClusterCapabilities, string) {
	c := entity.ClusterCapabilities{Cloud: in.Cloud, Karpenter: hasKarpenter,
		NodeGroups: in.GroupsSupported && in.GroupsErr == nil}

	major, minor := 0, 0
	if v, err := i.kube.Discovery().ServerVersion(); err != nil {
		warn("the Kubernetes version could not be read: %v", err)
	} else {
		c.KubernetesVersion = v.GitVersion
		major, minor = versionNumber(v.Major), versionNumber(v.Minor)
	}
	c.InPlaceResize = major > 1 || (major == 1 && minor >= 33)
	c.Distribution = distribution(c.KubernetesVersion, nodes, in.TKS)

	running, status, err := i.autoscalerRunning(ctx)
	if err != nil {
		warn("whether a cluster autoscaler runs could not be read: %v", err)
	}
	// AKS and GKE run the autoscaler themselves, so a pool that has it on is
	// proof enough.
	if managedNodePools(c.Distribution) {
		for _, on := range in.Autoscaled {
			running = running || on
		}
	}
	c.ClusterAutoscaler = running

	switch {
	case hasKarpenter && len(pools) > 0:
		c.Engine = entity.EngineKarpenter
	case running:
		c.Engine = entity.EngineClusterAutoscaler
	default:
		c.Engine = entity.EngineNone
	}

	for _, p := range pools {
		for _, r := range p.Requirements {
			if r.Key == capacityTypeKey && r.Operator == "In" && contains(r.Values, "spot") {
				c.Spot = true
			}
		}
	}
	for idx := range nodes {
		c.Spot = c.Spot || capacityType(nodes[idx].Labels) == "spot"
	}
	return c, status
}

// distribution is read from what the cluster itself says, because the
// registered provider is often just the cloud.
func distribution(version string, nodes []corev1.Node, tks bool) string {
	switch {
	case strings.Contains(version, "-eks-"):
		return entity.DistributionEKS
	case strings.Contains(version, "-gke."):
		return entity.DistributionGKE
	}
	for idx := range nodes {
		if nodes[idx].Labels["kubernetes.azure.com/cluster"] != "" {
			return entity.DistributionAKS
		}
	}
	if tks {
		return entity.DistributionTKS
	}
	return entity.DistributionKubernetes
}

// versionNumber reads "33" or "33+" (managed clouds add the plus).
func versionNumber(s string) int {
	n, _ := strconv.Atoi(strings.TrimRight(s, "+"))
	return n
}

// autoscalerRunning also returns the status the autoscaler last wrote.
func (i *Inspector) autoscalerRunning(ctx context.Context) (bool, string, error) {
	cm, err := i.kube.CoreV1().ConfigMaps(caStatusNamespace).Get(ctx, caStatusConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	// "2026-12-11 18:09:23.1 +0000 UTC"; an unreadable stamp counts as running.
	stamp := strings.TrimSuffix(cm.Annotations[caLastUpdated], " UTC")
	at, err := time.Parse("2006-01-02 15:04:05.999999999 -0700", stamp)
	return err != nil || time.Since(at) < caStatusMaxAge, cm.Data["status"], nil
}

type poolKey struct{ kind, name string }

// poolOf says which pool a node belongs to.
func poolOf(n *corev1.Node, groups map[string]string) poolKey {
	s := summarize(n, nil, [2]int64{})
	switch {
	case s.KarpenterPool != "":
		return poolKey{entity.PoolKarpenter, s.KarpenterPool}
	case s.NodeGroup != "":
		return poolKey{entity.PoolNodeGroup, s.NodeGroup}
	case s.InstanceID != "" && groups[s.InstanceID] != "":
		return poolKey{entity.PoolNodeGroup, groups[s.InstanceID]}
	}
	return poolKey{entity.PoolOther, entity.PoolOther}
}

func (i *Inspector) buildPools(ctx context.Context, s *entity.CapacitySnapshot, in CapacityInput,
	nodes []corev1.Node, pods []corev1.Pod, karpenterPools []entity.NodePool, claims []entity.NodeClaim) {
	pools := map[poolKey]*entity.CapacityPool{}
	pool := func(k poolKey) *entity.CapacityPool {
		if pools[k] == nil {
			pools[k] = &entity.CapacityPool{Name: k.name, Kind: k.kind, BootSeconds: []float64{}}
		}
		return pools[k]
	}

	// A Karpenter pool with no nodes yet is still a pool that can grow.
	for _, p := range karpenterPools {
		cp := pool(poolKey{entity.PoolKarpenter, p.Name})
		cp.Limits, cp.InUse, cp.ManagedBy = p.Limits, p.Resources, p.ManagedBy
		cp.GPUCapable = gpuCapable(p)
	}
	for _, c := range claims {
		if c.NodePool == "" {
			continue
		}
		cp := pool(poolKey{entity.PoolKarpenter, c.NodePool})
		switch c.Phase {
		case "Launching", "Registering", "Initializing":
			cp.LaunchingNodes++
		}
		if c.BootSeconds > 0 {
			cp.BootSeconds = append(cp.BootSeconds, c.BootSeconds)
		}
	}

	usage := i.nodeUsage(ctx)
	byNode := map[string]poolKey{}
	noUsage := map[poolKey]bool{}
	for idx := range nodes {
		n := &nodes[idx]
		if isControlPlane(roles(n)) {
			continue
		}
		k := poolOf(n, in.Groups)
		byNode[n.Name] = k
		cp := pool(k)
		cp.Nodes++
		cp.Machines = append(cp.Machines, machineOf(n))
		addGPU(cp, gpuOf(n))
		if capacityType(n.Labels) == "spot" {
			cp.SpotNodes++
		}
		if nodeReady(n) && !n.Spec.Unschedulable {
			cp.SchedulableNodes++
			cp.Allocatable.Add(entity.ResourceVector{
				CPUMillis:   qty(n.Status.Allocatable, corev1.ResourceCPU, true),
				MemoryBytes: qty(n.Status.Allocatable, corev1.ResourceMemory, false),
				Pods:        qty(n.Status.Allocatable, corev1.ResourcePods, false),
				GPUs:        gpusIn(n.Status.Allocatable),
			})
		}
		if u, ok := usage[n.Name]; ok {
			if cp.Used == nil {
				cp.Used = &entity.ResourceVector{}
			}
			cp.Used.Add(entity.ResourceVector{CPUMillis: u[0], MemoryBytes: u[1]})
		} else if nodeReady(n) {
			noUsage[k] = true
		}
	}
	for k := range noUsage {
		pools[k].Used = nil // a partial sum would read as low use
	}

	for idx := range pods {
		p := &pods[idx]
		if finished(p) {
			continue
		}
		headroom := p.Labels[entity.HeadroomLabel] == "true"
		if p.Spec.NodeName == "" {
			if name := p.Labels[entity.HeadroomPoolLabel]; headroom && name != "" && p.DeletionTimestamp == nil {
				for _, kind := range []string{entity.PoolKarpenter, entity.PoolNodeGroup} {
					if cp := pools[poolKey{kind, name}]; cp != nil {
						cp.HeadroomPending++
						break
					}
				}
			}
			continue
		}
		k, ok := byNode[p.Spec.NodeName]
		if !ok {
			continue // control plane, or a node that has just gone
		}
		cp, r := pools[k], requestOf(p)
		switch {
		case headroom:
			cp.Headroom.Add(r)
		case isMirror(p) || ownedByDaemonSet(p):
			cp.System.Add(r)
		default:
			cp.Demand.Add(r)
		}
	}

	for _, cp := range pools {
		cp.GPUCapable = cp.GPUCapable || len(cp.GPUModels) > 0
		s.Capabilities.GPUs = s.Capabilities.GPUs || cp.Allocatable.GPUs > 0
		s.Pools = append(s.Pools, *cp)
	}
	sort.Slice(s.Pools, func(a, b int) bool {
		if s.Pools[a].Kind != s.Pools[b].Kind {
			return s.Pools[a].Kind < s.Pools[b].Kind
		}
		return s.Pools[a].Name < s.Pools[b].Name
	})
}

func requestOf(p *corev1.Pod) entity.ResourceVector {
	cpu, _ := podResources(p, corev1.ResourceCPU)
	mem, _ := podResources(p, corev1.ResourceMemory)
	return entity.ResourceVector{CPUMillis: cpu, MemoryBytes: mem, Pods: 1, GPUs: podGPUs(p)}
}

func ownedByDaemonSet(p *corev1.Pod) bool {
	for _, o := range p.OwnerReferences {
		if o.Kind == "DaemonSet" {
			return true
		}
	}
	return false
}

// pendingPods are the real pods the scheduler has tried and can't place.
func pendingPods(pods []corev1.Pod) []entity.PendingPod {
	out := []entity.PendingPod{}
	for idx := range pods {
		p := &pods[idx]
		if p.Spec.NodeName != "" || p.Status.Phase != corev1.PodPending || p.DeletionTimestamp != nil ||
			p.Labels[entity.HeadroomLabel] == "true" {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type != corev1.PodScheduled || c.Status != corev1.ConditionFalse || c.Reason != corev1.PodReasonUnschedulable {
				continue
			}
			since := c.LastTransitionTime.Time
			if since.IsZero() {
				since = p.CreationTimestamp.Time
			}
			out = append(out, entity.PendingPod{Namespace: p.Namespace, Name: p.Name, Request: requestOf(p),
				NodeSelector: p.Spec.NodeSelector, Since: since, Reason: c.Message})
			break
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Since.Before(out[b].Since) })
	return out
}

// machineOf is the node as a price list sees it.
func machineOf(n *corev1.Node) entity.Machine {
	g := gpuOf(n)
	return entity.Machine{
		Region:       firstLabel(n.Labels, "topology.kubernetes.io/region", "failure-domain.beta.kubernetes.io/region"),
		Zone:         firstLabel(n.Labels, "topology.kubernetes.io/zone", "failure-domain.beta.kubernetes.io/zone"),
		InstanceType: firstLabel(n.Labels, "node.kubernetes.io/instance-type", "beta.kubernetes.io/instance-type"),
		Spot:         capacityType(n.Labels) == "spot",
		CPUMillis:    qty(n.Status.Capacity, corev1.ResourceCPU, true),
		MemoryBytes:  qty(n.Status.Capacity, corev1.ResourceMemory, false),
		GPUs:         g.count,
		GPUModel:     g.priceName(),
	}
}
