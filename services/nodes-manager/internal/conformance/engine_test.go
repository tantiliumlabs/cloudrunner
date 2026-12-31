package conformance

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/headroom"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// spec is one kind of cluster.
type spec struct {
	distribution, cloud, version string
	kind, pool                   string
	labels                       map[string]string // on the pool's nodes
	providerID                   func(n int) string
	karpenter                    bool
	// autoscaler: the Cluster Autoscaler runs, and publishes its status.
	autoscaler bool
	status     string
	// autoscaled: it manages this pool. otherPool: it manages another.
	autoscaled, otherPool bool
	noLimits              bool
	tenant                bool
}

// engine is a small cluster with its cloud: step does one round of what the
// Deployment controller, the scheduler, the autoscaler and the cloud do.
type engine struct {
	t    *testing.T
	s    spec
	kube *fake.Clientset
	dyn  *fakedynamic.FakeDynamicClient
	kc   *karpenter.Client

	mu      sync.Mutex
	n       int // nodes and pods made so far
	desired int
	empty   bool // the cloud has no capacity
	evicted []*corev1.Pod
}

const startNodes = 3

var (
	podsGVR     = corev1.SchemeGroupVersion.WithResource("pods")
	nodePoolGVR = schema.GroupVersionResource{Group: "karpenter.sh", Version: "v1", Resource: "nodepools"}
)

func newEngine(t *testing.T, s spec) *engine {
	e := &engine{t: t, s: s, kube: fake.NewClientset(), desired: startNodes}
	e.kube.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{Major: "1", Minor: "33", GitVersion: s.version}
	e.kube.PrependReactor("create", "pods", e.evict)
	e.kube.PrependReactor("list", "pods", e.listOnNode)

	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}}
	var objs []runtime.Object
	if s.karpenter {
		disc.Resources = []*metav1.APIResourceList{{GroupVersion: "karpenter.sh/v1", APIResources: []metav1.APIResource{
			{Name: "nodepools", Kind: "NodePool"}, {Name: "nodeclaims", Kind: "NodeClaim"}}}}
		objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "karpenter.sh/v1", "kind": "NodePool", "metadata": map[string]any{"name": s.pool},
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{}}},
		}})
	}
	e.dyn = fakedynamic.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		nodePoolGVR: "NodePoolList", {Group: "karpenter.sh", Version: "v1", Resource: "nodeclaims"}: "NodeClaimList",
	}, objs...)
	e.kc = karpenter.NewClientFrom(e.dyn, disc)

	if s.autoscaler {
		e.must(e.kube.CoreV1().ConfigMaps("kube-system").Create(t.Context(), &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-autoscaler-status", Annotations: map[string]string{
				"cluster-autoscaler.kubernetes.io/last-updated": time.Now().UTC().Format("2006-01-02 15:04:05.999999999 -0700 MST")}},
			Data: map[string]string{"status": s.status},
		}, metav1.CreateOptions{}))
	}
	for i := range startNodes {
		node := e.addNode()
		e.addPod(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: fmt.Sprintf("web-%d", i),
			OwnerReferences: ownedBy("ReplicaSet", "web")}, Spec: podSpec("500m", "1Gi", node)})
	}
	return e
}

func (e *engine) must(_ any, err error) {
	if err != nil {
		e.t.Helper()
		e.t.Error(err)
	}
}

func podSpec(cpu, memory, node string) corev1.PodSpec {
	return corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory)}}}}}
}

func (e *engine) addNode() string {
	e.n++
	labels := map[string]string{}
	for k, v := range e.s.labels {
		labels[k] = v
	}
	name := fmt.Sprintf("node-%d", e.n)
	room := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("16Gi"), corev1.ResourcePods: resource.MustParse("110")}
	e.must(e.kube.CoreV1().Nodes().Create(context.Background(), &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, CreationTimestamp: metav1.Now()},
		Spec:       corev1.NodeSpec{ProviderID: e.s.providerID(e.n)},
		Status: corev1.NodeStatus{Capacity: room, Allocatable: room,
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	}, metav1.CreateOptions{}))
	e.addPod(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "proxy-" + name,
		OwnerReferences: ownedBy("DaemonSet", "proxy")}, Spec: podSpec("100m", "128Mi", name)})
	return name
}

func (e *engine) addPod(p *corev1.Pod) {
	p.Status = corev1.PodStatus{Phase: corev1.PodRunning}
	if p.Spec.NodeName == "" {
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled,
			Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.Now()}}}
	}
	e.must(e.kube.CoreV1().Pods(p.Namespace).Create(context.Background(), p, metav1.CreateOptions{}))
}

// evict removes an evicted pod at once; step brings its replacement.
func (e *engine) evict(a clienttesting.Action) (bool, runtime.Object, error) {
	if a.GetSubresource() != "eviction" {
		return false, nil, nil
	}
	ev := a.(clienttesting.CreateAction).GetObject().(metav1.Object)
	obj, err := e.kube.Tracker().Get(podsGVR, a.GetNamespace(), ev.GetName())
	if err != nil {
		return true, nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if p := obj.(*corev1.Pod); p.Labels[entity.HeadroomLabel] != "true" {
		e.evicted = append(e.evicted, p.DeepCopy())
	}
	return true, nil, e.kube.Tracker().Delete(podsGVR, a.GetNamespace(), ev.GetName())
}

// listOnNode honours "pods on this node", which the fake API server ignores.
func (e *engine) listOnNode(a clienttesting.Action) (bool, runtime.Object, error) {
	node, ok := a.(clienttesting.ListAction).GetListRestrictions().Fields.RequiresExactMatch("spec.nodeName")
	if !ok {
		return false, nil, nil
	}
	obj, err := e.kube.Tracker().List(podsGVR, corev1.SchemeGroupVersion.WithKind("Pod"), a.GetNamespace())
	if err != nil {
		return true, nil, err
	}
	l := obj.(*corev1.PodList).DeepCopy()
	l.Items = slices.DeleteFunc(l.Items, func(p corev1.Pod) bool { return p.Spec.NodeName != node })
	return true, l, nil
}

func ownedBy(kind, name string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{Kind: kind, Name: name, Controller: new(true)}}
}

func cpuOf(p *corev1.Pod) (n int64) {
	for _, c := range p.Spec.Containers {
		n += c.Resources.Requests.Cpu().MilliValue()
	}
	return n
}

func (e *engine) step() {
	ctx := context.Background()
	e.mu.Lock()
	back := e.evicted
	e.evicted = nil
	e.mu.Unlock()
	for _, p := range back {
		e.n++
		e.addPod(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: fmt.Sprintf("web-again-%d", e.n),
			OwnerReferences: p.OwnerReferences}, Spec: podSpec("500m", "1Gi", "")})
	}
	e.placeholders(ctx)

	// Schedule what fits, then have the autoscaler add a node for the rest.
	nodes, pods := e.list(ctx)
	waiting := 0
	for i := range pods {
		p := &pods[i]
		if p.Spec.NodeName != "" {
			continue
		}
		at := slices.IndexFunc(nodes, func(n corev1.Node) bool {
			free := n.Status.Allocatable.Cpu().MilliValue()
			for j := range pods {
				if pods[j].Spec.NodeName == n.Name {
					free -= cpuOf(&pods[j])
				}
			}
			for k, v := range p.Spec.NodeSelector {
				if n.Labels[k] != v {
					return false
				}
			}
			return !n.Spec.Unschedulable && free >= cpuOf(p)
		})
		if at < 0 {
			waiting++
			continue
		}
		p.Spec.NodeName, p.Status = nodes[at].Name, corev1.PodStatus{Phase: corev1.PodRunning}
		e.must(e.kube.CoreV1().Pods(p.Namespace).Update(ctx, p, metav1.UpdateOptions{}))
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	scales := e.s.karpenter || e.s.autoscaled
	if scales && waiting > 0 {
		e.desired = len(nodes) + 1
	}
	if !e.empty && len(nodes) < e.desired {
		e.addNode()
		return
	}
	if !scales || waiting > 0 || len(nodes) <= startNodes || e.held(ctx, nodes) {
		return
	}
	for i := range nodes {
		used := slices.ContainsFunc(pods, func(p corev1.Pod) bool {
			return p.Spec.NodeName == nodes[i].Name && p.OwnerReferences != nil && p.OwnerReferences[0].Kind != "DaemonSet"
		})
		if !used {
			e.desired--
			e.deleteNode(ctx, nodes[i].Name)
			return
		}
	}
}

func (e *engine) list(ctx context.Context) ([]corev1.Node, []corev1.Pod) {
	nodes, err := e.kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	e.must(nil, err)
	pods, err := e.kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	e.must(nil, err)
	return nodes.Items, pods.Items
}

func (e *engine) deleteNode(ctx context.Context, name string) {
	_, pods := e.list(ctx)
	for _, p := range pods {
		if p.Spec.NodeName == name {
			e.must(nil, e.kube.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{}))
		}
	}
	e.must(nil, e.kube.CoreV1().Nodes().Delete(ctx, name, metav1.DeleteOptions{}))
}

// held reads the hold where each autoscaler would.
func (e *engine) held(ctx context.Context, nodes []corev1.Node) bool {
	if !e.s.karpenter {
		return slices.ContainsFunc(nodes, func(n corev1.Node) bool {
			return n.Annotations["cluster-autoscaler.kubernetes.io/scale-down-disabled"] == "true"
		})
	}
	np, err := e.dyn.Resource(nodePoolGVR).Get(ctx, e.s.pool, metav1.GetOptions{})
	e.must(nil, err)
	budgets, _, _ := unstructured.NestedSlice(np.Object, "spec", "disruption", "budgets")
	return slices.ContainsFunc(budgets, func(b any) bool { return b.(map[string]any)["nodes"] == "0" })
}

// placeholders is the Deployment controller, for the placeholders only.
func (e *engine) placeholders(ctx context.Context) {
	deps, err := e.kube.AppsV1().Deployments(headroom.Namespace).List(ctx, metav1.ListOptions{})
	e.must(nil, err)
	for _, d := range deps.Items {
		pods, err := e.kube.CoreV1().Pods(d.Namespace).List(ctx, metav1.ListOptions{})
		e.must(nil, err)
		have := len(pods.Items)
		for ; have > int(*d.Spec.Replicas); have-- {
			e.must(nil, e.kube.CoreV1().Pods(d.Namespace).Delete(ctx, pods.Items[have-1].Name, metav1.DeleteOptions{}))
		}
		for ; have < int(*d.Spec.Replicas); have++ {
			e.n++
			e.addPod(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace, Name: fmt.Sprintf("placeholder-%d", e.n),
				Labels: d.Spec.Template.Labels, OwnerReferences: ownedBy("ReplicaSet", d.Name)}, Spec: d.Spec.Template.Spec})
		}
	}
}

func (e *engine) noCapacity(on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.empty = on
}

// The cloud's node groups (port.NodeGroupProvider).

func (e *engine) Provider() string { return e.s.cloud }

func (e *engine) List(ctx context.Context, scope port.ClusterScope) ([]entity.NodeGroup, error) {
	if e.s.kind != entity.PoolNodeGroup {
		return []entity.NodeGroup{}, nil
	}
	g, err := e.Get(ctx, scope, e.s.pool)
	if err != nil {
		return nil, err
	}
	out := []entity.NodeGroup{*g}
	if e.s.otherPool {
		out = append(out, entity.NodeGroup{ID: "other", Name: "other", Max: 5, AutoscalerManaged: true})
	}
	return out, nil
}

func (e *engine) Get(ctx context.Context, _ port.ClusterScope, id string) (*entity.NodeGroup, error) {
	if id != e.s.pool {
		return nil, port.ErrNodeGroupNotFound
	}
	nodes, _ := e.list(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	g := &entity.NodeGroup{ID: id, Name: id, Provider: e.s.cloud, Min: 1, Max: 8, Desired: e.desired,
		Current: len(nodes), AutoscalerManaged: e.s.autoscaled, NoLimits: e.s.noLimits}
	for _, n := range nodes {
		// As a cloud gives it: the providerID's end, in Azure all of it.
		pid := n.Spec.ProviderID
		iid := pid[strings.LastIndex(pid, "/")+1:]
		if e.s.cloud == "azure" {
			iid = strings.ToLower(strings.TrimPrefix(pid, "azure://"))
		}
		g.Instances = append(g.Instances, entity.NodeGroupInstance{ID: iid, NodeName: n.Name})
	}
	return g, nil
}

func (e *engine) SetSize(_ context.Context, _ port.ClusterScope, _ string, c entity.SizeChange) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.desired = *c.Desired
	return nil
}

func (e *engine) RemoveInstance(ctx context.Context, scope port.ClusterScope, id, instance string) error {
	g, err := e.Get(ctx, scope, id)
	if err != nil {
		return err
	}
	for _, i := range g.Instances {
		if i.ID == instance {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.desired--
			e.deleteNode(ctx, i.NodeName)
			return nil
		}
	}
	return port.ErrInvalid
}

func (e *engine) ReplaceInstance(context.Context, port.ClusterScope, string, string) error {
	return port.ErrNotSupported
}
