// Package nodes reads and acts on one cluster's nodes through the
// Kubernetes API. Everything here is cloud-neutral: the same code serves
// AWS, GCP and Azure clusters.
package nodes

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// Inspector serves one cluster. Metrics may be nil.
type Inspector struct {
	kube    kubernetes.Interface
	metrics metricsclient.Interface
}

func NewInspector(kube kubernetes.Interface, metrics metricsclient.Interface) *Inspector {
	return &Inspector{kube: kube, metrics: metrics}
}

// List returns every node with its requested and used resources.
func (i *Inspector) List(ctx context.Context) ([]entity.NodeSummary, error) {
	nodes, err := i.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	pods, err := i.kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	byNode := map[string][]corev1.Pod{}
	for _, p := range pods.Items {
		if p.Spec.NodeName != "" && !finished(&p) {
			byNode[p.Spec.NodeName] = append(byNode[p.Spec.NodeName], p)
		}
	}
	usage := i.nodeUsage(ctx)

	out := make([]entity.NodeSummary, 0, len(nodes.Items))
	for idx := range nodes.Items {
		n := &nodes.Items[idx]
		out = append(out, summarize(n, byNode[n.Name], usage[n.Name]))
	}
	sort.Slice(out, func(a, b int) bool {
		ra, rb := isControlPlane(out[a].Roles), isControlPlane(out[b].Roles)
		if ra != rb {
			return ra
		}
		return out[a].Name < out[b].Name
	})
	return out, nil
}

// Get returns one node's full detail.
func (i *Inspector) Get(ctx context.Context, name string) (*entity.NodeDetail, error) {
	n, err := i.kube.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, port.ErrNodeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get node: %w", err)
	}
	pods, err := i.podsOn(ctx, name)
	if err != nil {
		return nil, err
	}
	usage := i.nodeUsage(ctx)[name]
	d := &entity.NodeDetail{
		NodeSummary:      summarize(n, pods, usage),
		Labels:           n.Labels,
		Annotations:      n.Annotations,
		Addresses:        map[string]string{},
		ProviderID:       n.Spec.ProviderID,
		OSImage:          n.Status.NodeInfo.OSImage,
		KernelVersion:    n.Status.NodeInfo.KernelVersion,
		ContainerRuntime: n.Status.NodeInfo.ContainerRuntimeVersion,
		Architecture:     n.Status.NodeInfo.Architecture,
	}
	for _, c := range n.Status.Conditions {
		d.Conditions = append(d.Conditions, entity.LiveNodeCondition{
			Type: string(c.Type), Status: string(c.Status), Reason: c.Reason, Message: c.Message,
			LastTransitionTime: c.LastTransitionTime.Time, LastHeartbeatTime: c.LastHeartbeatTime.Time,
		})
	}
	for _, t := range n.Spec.Taints {
		d.Taints = append(d.Taints, entity.NodeTaint{Key: t.Key, Value: t.Value, Effect: string(t.Effect)})
	}
	for _, a := range n.Status.Addresses {
		d.Addresses[string(a.Type)] = a.Address
	}
	d.EphemeralStorage = entity.ResourceUse{
		Capacity:    qty(n.Status.Capacity, corev1.ResourceEphemeralStorage, false),
		Allocatable: qty(n.Status.Allocatable, corev1.ResourceEphemeralStorage, false),
	}
	d.Pods = entity.ResourceUse{
		Capacity:    qty(n.Status.Capacity, corev1.ResourcePods, false),
		Allocatable: qty(n.Status.Allocatable, corev1.ResourcePods, false),
		Requested:   int64(len(pods)),
	}
	for _, p := range pods {
		r, _ := podResources(&p, corev1.ResourceEphemeralStorage)
		d.EphemeralStorage.Requested += r
	}
	return d, nil
}

// Pods lists the pods running on a node, with their PDB coverage and live
// usage.
func (i *Inspector) Pods(ctx context.Context, node string) ([]entity.NodePod, error) {
	if _, err := i.kube.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		return nil, port.ErrNodeNotFound
	}
	pods, err := i.podsOn(ctx, node)
	if err != nil {
		return nil, err
	}
	pdbs := i.pdbsByNamespace(ctx, pods)
	usage := i.podUsage(ctx, pods)

	out := make([]entity.NodePod, 0, len(pods))
	for idx := range pods {
		p := &pods[idx]
		np := entity.NodePod{
			Namespace: p.Namespace, Name: p.Name, Phase: string(p.Status.Phase),
			Ready: podReady(p), PriorityClass: p.Spec.PriorityClassName,
			CreatedAt: p.CreationTimestamp.Time, Mirror: isMirror(p), LocalStorage: hasEmptyDir(p),
		}
		for _, cs := range p.Status.ContainerStatuses {
			np.Restarts += cs.RestartCount
		}
		if ref := metav1.GetControllerOf(p); ref != nil {
			np.OwnerKind, np.OwnerName = ref.Kind, ref.Name
			np.DaemonSet = ref.Kind == "DaemonSet"
		}
		np.CPURequest, np.CPULimit = podResources(p, corev1.ResourceCPU)
		np.MemoryRequest, np.MemoryLimit = podResources(p, corev1.ResourceMemory)
		if u, ok := usage[p.Namespace+"/"+p.Name]; ok {
			cpu, mem := u[0], u[1]
			np.CPUUsed, np.MemoryUsed = &cpu, &mem
		}
		if pdb := matchingPDB(p, pdbs[p.Namespace]); pdb != nil {
			np.PDB = pdb.Name
		}
		out = append(out, np)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].MemoryRequest > out[b].MemoryRequest })
	return out, nil
}

// Events returns events about the node, plus Warning events for its pods
// in the last hour, newest first.
func (i *Inspector) Events(ctx context.Context, node string) ([]entity.NodeEvent, error) {
	nodeEvents, err := i.kube.CoreV1().Events("").List(ctx, metav1.ListOptions{
		FieldSelector: fields.Set{"involvedObject.kind": "Node", "involvedObject.name": node}.AsSelector().String(),
	})
	if err != nil {
		return nil, fmt.Errorf("list node events: %w", err)
	}
	out := make([]entity.NodeEvent, 0, len(nodeEvents.Items))
	for _, e := range nodeEvents.Items {
		out = append(out, toEvent(&e, "Node/"+node))
	}

	pods, err := i.podsOn(ctx, node)
	if err == nil && len(pods) > 0 {
		onNode := map[string]bool{}
		for _, p := range pods {
			onNode[p.Namespace+"/"+p.Name] = true
		}
		warn, err := i.kube.CoreV1().Events("").List(ctx, metav1.ListOptions{
			FieldSelector: fields.Set{"involvedObject.kind": "Pod", "type": corev1.EventTypeWarning}.AsSelector().String(),
		})
		if err == nil {
			cutoff := time.Now().Add(-time.Hour)
			for _, e := range warn.Items {
				key := e.InvolvedObject.Namespace + "/" + e.InvolvedObject.Name
				if onNode[key] && eventTime(&e).After(cutoff) {
					out = append(out, toEvent(&e, "Pod/"+key))
				}
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].LastSeen.After(out[b].LastSeen) })
	if len(out) > 200 {
		out = out[:200]
	}
	return out, nil
}

// --- drain support ---

// PlanDrain classifies the node's pods: evict, skip (DaemonSet, mirror,
// already finished) or blocked (a PDB that allows no disruption now).
func (i *Inspector) PlanDrain(ctx context.Context, node string) (*entity.DrainFacts, error) {
	n, err := i.kube.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &entity.DrainFacts{Node: node}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get node: %w", err)
	}
	f := &entity.DrainFacts{
		Node: node, Exists: true, ControlPlane: isControlPlane(roles(n)),
		Ready: nodeReady(n), Unschedulable: n.Spec.Unschedulable, InstanceID: instanceID(n.Spec.ProviderID),
	}
	for _, t := range n.Spec.Taints {
		if t.Key == entity.DedicatedTaintKey {
			f.Dedicated = t.Value
			if f.Dedicated == "" {
				f.Dedicated = "yes"
			}
		}
	}

	all, err := i.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	for idx := range all.Items {
		o := &all.Items[idx]
		if o.Name != node && nodeReady(o) && !o.Spec.Unschedulable && !isControlPlane(roles(o)) && !hasNoScheduleTaint(o) {
			f.SchedulableLeft++
		}
	}

	pods, err := i.podsOn(ctx, node)
	if err != nil {
		return nil, err
	}
	pdbs := i.pdbsByNamespace(ctx, pods)
	for idx := range pods {
		p := &pods[idx]
		plan := entity.DrainPodPlan{Namespace: p.Namespace, Name: p.Name, Action: "evict"}
		switch ref := metav1.GetControllerOf(p); {
		case isMirror(p):
			plan.Action, plan.Reason = "skip", "static (mirror) pod"
		case ref != nil && ref.Kind == "DaemonSet":
			plan.Action, plan.Reason = "skip", "DaemonSet pod"
		default:
			if pdb := matchingPDB(p, pdbs[p.Namespace]); pdb != nil && pdb.Status.DisruptionsAllowed < 1 {
				plan.Action = "blocked"
				plan.Reason = fmt.Sprintf("PodDisruptionBudget %s allows no disruption right now", pdb.Name)
			} else if ref == nil {
				plan.Reason = "no controller: it will not be recreated elsewhere"
			} else if hasEmptyDir(p) {
				plan.Reason = "emptyDir data is lost"
			}
		}
		f.Pods = append(f.Pods, plan)
	}
	return f, nil
}

// Cordon marks a node unschedulable (on=true) or schedulable again.
func (i *Inspector) Cordon(ctx context.Context, node string, on bool) error {
	// The annotation tells the auto-uncordon reconciler this cordon was
	// meant: without it, a cordon looks like the spot-rebalance cordons
	// that reconciler exists to undo, and it would reverse it after its
	// grace period. Uncordoning drops it (null deletes in a merge patch).
	mark := "null"
	if on {
		mark = fmt.Sprintf("%q", entity.CordonedByNodesManager)
	}
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%s}},"spec":{"unschedulable":%t}}`, entity.CordonedByAnnotation, mark, on)
	_, err := i.kube.CoreV1().Nodes().Patch(ctx, node, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return port.ErrNodeNotFound
	}
	return err
}

// SetTaint adds (on) or removes a NoSchedule taint with this key.
// Idempotent; retries on update conflicts.
func (i *Inspector) SetTaint(ctx context.Context, node, key, value string, on bool) error {
	for attempt := 0; ; attempt++ {
		n, err := i.kube.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return port.ErrNodeNotFound
		}
		if err != nil {
			return err
		}
		taints := make([]corev1.Taint, 0, len(n.Spec.Taints)+1)
		found := false
		for _, t := range n.Spec.Taints {
			if t.Key == key && t.Effect == corev1.TaintEffectNoSchedule {
				found = true
				if !on {
					continue
				}
			}
			taints = append(taints, t)
		}
		if found == on {
			return nil
		}
		if on {
			now := metav1.Now()
			taints = append(taints, corev1.Taint{Key: key, Value: value, Effect: corev1.TaintEffectNoSchedule, TimeAdded: &now})
		}
		n.Spec.Taints = taints
		_, err = i.kube.CoreV1().Nodes().Update(ctx, n, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) && attempt < 5 {
			continue
		}
		return err
	}
}

// DeleteNode removes a Node object, after its machine has been replaced.
// Pods still bound to it are then cleaned up by the pod garbage collector.
func (i *Inspector) DeleteNode(ctx context.Context, node string) error {
	err := i.kube.CoreV1().Nodes().Delete(ctx, node, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// DeletePod deletes a pod with its normal grace period. The autopilot uses
// it for Deployment pods on a NotReady node: they are already down, so
// their ReplicaSet should start replacements now.
func (i *Inspector) DeletePod(ctx context.Context, namespace, name string) error {
	err := i.kube.CoreV1().Pods(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return port.ErrPodGone
	}
	return err
}

// Evict asks the API to evict a pod, honouring PodDisruptionBudgets.
func (i *Inspector) Evict(ctx context.Context, namespace, name string, graceSeconds *int64) error {
	ev := &policyv1.Eviction{
		ObjectMeta:    metav1.ObjectMeta{Name: name, Namespace: namespace},
		DeleteOptions: &metav1.DeleteOptions{GracePeriodSeconds: graceSeconds},
	}
	err := i.kube.PolicyV1().Evictions(namespace).Evict(ctx, ev)
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err):
		return port.ErrPodGone
	case apierrors.IsTooManyRequests(err):
		return port.ErrEvictionBlocked
	default:
		return err
	}
}

// PodGone reports whether a pod has left the node (deleted, or replaced
// by a new pod with the same name elsewhere).
func (i *Inspector) PodGone(ctx context.Context, namespace, name, node string) (bool, error) {
	p, err := i.kube.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return p.Spec.NodeName != node || finished(p), nil
}

// ReadyNodes returns the names of Ready, schedulable worker nodes.
func (i *Inspector) ReadyNodes(ctx context.Context) (map[string]bool, error) {
	all, err := i.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for idx := range all.Items {
		n := &all.Items[idx]
		if nodeReady(n) && !n.Spec.Unschedulable && !isControlPlane(roles(n)) {
			out[n.Name] = true
		}
	}
	return out, nil
}

// --- helpers ---

func (i *Inspector) podsOn(ctx context.Context, node string) ([]corev1.Pod, error) {
	list, err := i.kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String(),
	})
	if err != nil {
		return nil, fmt.Errorf("list pods on %s: %w", node, err)
	}
	out := make([]corev1.Pod, 0, len(list.Items))
	for _, p := range list.Items {
		if !finished(&p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// nodeUsage returns [cpu millicores, memory bytes] per node, or an empty
// map when metrics-server can't be read.
func (i *Inspector) nodeUsage(ctx context.Context) map[string][2]int64 {
	out := map[string][2]int64{}
	if i.metrics == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	list, err := i.metrics.MetricsV1beta1().NodeMetricses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return out
	}
	for _, m := range list.Items {
		out[m.Name] = [2]int64{m.Usage.Cpu().MilliValue(), m.Usage.Memory().Value()}
	}
	return out
}

func (i *Inspector) podUsage(ctx context.Context, pods []corev1.Pod) map[string][2]int64 {
	out := map[string][2]int64{}
	if i.metrics == nil || len(pods) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	namespaces := map[string]bool{}
	for _, p := range pods {
		namespaces[p.Namespace] = true
	}
	for ns := range namespaces {
		list, err := i.metrics.MetricsV1beta1().PodMetricses(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return out
		}
		for _, m := range list.Items {
			var cpu, mem int64
			for _, c := range m.Containers {
				cpu += c.Usage.Cpu().MilliValue()
				mem += c.Usage.Memory().Value()
			}
			out[m.Namespace+"/"+m.Name] = [2]int64{cpu, mem}
		}
	}
	return out
}

func (i *Inspector) pdbsByNamespace(ctx context.Context, pods []corev1.Pod) map[string][]policyv1.PodDisruptionBudget {
	out := map[string][]policyv1.PodDisruptionBudget{}
	for _, p := range pods {
		if _, seen := out[p.Namespace]; seen {
			continue
		}
		list, err := i.kube.PolicyV1().PodDisruptionBudgets(p.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			out[p.Namespace] = nil
			continue
		}
		out[p.Namespace] = list.Items
	}
	return out
}

func matchingPDB(p *corev1.Pod, pdbs []policyv1.PodDisruptionBudget) *policyv1.PodDisruptionBudget {
	for idx := range pdbs {
		sel, err := metav1.LabelSelectorAsSelector(pdbs[idx].Spec.Selector)
		if err != nil || sel.Empty() {
			continue
		}
		if sel.Matches(labels.Set(p.Labels)) {
			return &pdbs[idx]
		}
	}
	return nil
}

func summarize(n *corev1.Node, pods []corev1.Pod, usage [2]int64) entity.NodeSummary {
	s := entity.NodeSummary{
		Name: n.Name, Roles: roles(n), Ready: nodeReady(n), Unschedulable: n.Spec.Unschedulable,
		InstanceType: firstLabel(n.Labels, "node.kubernetes.io/instance-type", "beta.kubernetes.io/instance-type"),
		Zone:         firstLabel(n.Labels, "topology.kubernetes.io/zone", "failure-domain.beta.kubernetes.io/zone"),
		CapacityType: capacityType(n.Labels),
		KarpenterPool: n.Labels["karpenter.sh/nodepool"],
		NodeGroup: firstLabel(n.Labels, "eks.amazonaws.com/nodegroup", "cloud.google.com/gke-nodepool",
			"kubernetes.azure.com/agentpool", "alpha.eksctl.io/nodegroup-name"),
		InstanceID:     instanceID(n.Spec.ProviderID),
		CreatedAt:      n.CreationTimestamp.Time,
		KubeletVersion: n.Status.NodeInfo.KubeletVersion,
		PodCount:       len(pods),
		TaintCount:     len(n.Spec.Taints),
		Pressure:       []string{},
	}
	s.CPU = entity.ResourceUse{
		Capacity:    qty(n.Status.Capacity, corev1.ResourceCPU, true),
		Allocatable: qty(n.Status.Allocatable, corev1.ResourceCPU, true),
	}
	s.Memory = entity.ResourceUse{
		Capacity:    qty(n.Status.Capacity, corev1.ResourceMemory, false),
		Allocatable: qty(n.Status.Allocatable, corev1.ResourceMemory, false),
	}
	for idx := range pods {
		r, l := podResources(&pods[idx], corev1.ResourceCPU)
		s.CPU.Requested += r
		s.CPU.Limits += l
		r, l = podResources(&pods[idx], corev1.ResourceMemory)
		s.Memory.Requested += r
		s.Memory.Limits += l
	}
	if usage != ([2]int64{}) {
		cpu, mem := usage[0], usage[1]
		s.CPU.Used, s.Memory.Used = &cpu, &mem
	}
	for _, t := range n.Spec.Taints {
		s.TaintKeys = append(s.TaintKeys, t.Key)
	}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			s.ReadyChangedAt = c.LastTransitionTime.Time
		}
		if c.Type != corev1.NodeReady && c.Status == corev1.ConditionTrue {
			s.Pressure = append(s.Pressure, string(c.Type))
		}
	}
	if isControlPlane(s.Roles) {
		s.Protected = "control-plane node"
	}
	for _, t := range n.Spec.Taints {
		if t.Key == entity.DedicatedTaintKey {
			s.Protected = "dedicated node (" + t.Key + "=" + t.Value + ")"
		}
	}
	return s
}

// podResources returns a pod's effective request and limit for one
// resource, the way the scheduler counts it (and kubectl describe node
// shows it): the larger of the containers' sum and the largest init
// container, plus pod overhead.
func podResources(p *corev1.Pod, name corev1.ResourceName) (request, limit int64) {
	milli := name == corev1.ResourceCPU
	var sumReq, sumLim, initReq, initLim int64
	for _, c := range p.Spec.Containers {
		sumReq += qty(c.Resources.Requests, name, milli)
		sumLim += qty(c.Resources.Limits, name, milli)
	}
	for _, c := range p.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			// Sidecar: runs alongside the app containers.
			sumReq += qty(c.Resources.Requests, name, milli)
			sumLim += qty(c.Resources.Limits, name, milli)
			continue
		}
		initReq = max(initReq, qty(c.Resources.Requests, name, milli))
		initLim = max(initLim, qty(c.Resources.Limits, name, milli))
	}
	request, limit = max(sumReq, initReq), max(sumLim, initLim)
	request += qty(p.Spec.Overhead, name, milli)
	limit += qty(p.Spec.Overhead, name, milli)
	return request, limit
}

func qty(list corev1.ResourceList, name corev1.ResourceName, milli bool) int64 {
	q, ok := list[name]
	if !ok {
		return 0
	}
	if milli {
		return q.MilliValue()
	}
	return q.Value()
}


func roles(n *corev1.Node) []string {
	var out []string
	for k := range n.Labels {
		if r, ok := strings.CutPrefix(k, "node-role.kubernetes.io/"); ok && r != "" {
			out = append(out, r)
		}
	}
	if v := n.Labels["kubernetes.io/role"]; v != "" && !contains(out, v) {
		out = append(out, v)
	}
	sort.Strings(out)
	if len(out) == 0 {
		out = []string{"worker"}
	}
	return out
}

func isControlPlane(roles []string) bool {
	return contains(roles, "control-plane") || contains(roles, "master")
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// capacityType reads spot/on-demand from whichever label the cluster's
// provisioner sets.
func capacityType(l map[string]string) string {
	switch v := strings.ToLower(firstLabel(l, "kubeopera.io/lifecycle", "karpenter.sh/capacity-type",
		"eks.amazonaws.com/capacityType", "node.kubernetes.io/lifecycle")); v {
	case "spot":
		return "spot"
	case "on-demand", "on_demand", "ondemand", "normal":
		return "on-demand"
	}
	if l["cloud.google.com/gke-spot"] == "true" || l["cloud.google.com/gke-preemptible"] == "true" {
		return "spot"
	}
	if strings.EqualFold(l["kubernetes.azure.com/scalesetpriority"], "spot") {
		return "spot"
	}
	return ""
}

func firstLabel(l map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := l[k]; v != "" {
			return v
		}
	}
	return ""
}

// instanceID extracts the cloud instance ID from a ProviderID:
// aws:///eu-north-1a/i-0abc -> i-0abc, gce://proj/zone/name -> name,
// azure:///.../virtualMachineScaleSets/x/virtualMachines/3 -> the full path.
func instanceID(providerID string) string {
	switch {
	case strings.HasPrefix(providerID, "aws://"), strings.HasPrefix(providerID, "gce://"):
		parts := strings.Split(providerID, "/")
		return parts[len(parts)-1]
	case strings.HasPrefix(providerID, "azure://"):
		// Azure spells the same ID in different case in different places.
		return strings.ToLower(strings.TrimPrefix(providerID, "azure://"))
	}
	return ""
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func hasNoScheduleTaint(n *corev1.Node) bool {
	for _, t := range n.Spec.Taints {
		if t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute {
			return true
		}
	}
	return false
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func finished(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

func isMirror(p *corev1.Pod) bool {
	_, ok := p.Annotations[corev1.MirrorPodAnnotationKey]
	return ok
}

func hasEmptyDir(p *corev1.Pod) bool {
	for _, v := range p.Spec.Volumes {
		if v.EmptyDir != nil {
			return true
		}
	}
	return false
}

func eventTime(e *corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	default:
		return e.CreationTimestamp.Time
	}
}

func toEvent(e *corev1.Event, object string) entity.NodeEvent {
	first := e.FirstTimestamp.Time
	if first.IsZero() {
		first = eventTime(e)
	}
	count := e.Count
	if count == 0 {
		count = 1
	}
	return entity.NodeEvent{
		Type: e.Type, Reason: e.Reason, Message: e.Message, Object: object,
		Count: count, FirstSeen: first, LastSeen: eventTime(e),
	}
}
