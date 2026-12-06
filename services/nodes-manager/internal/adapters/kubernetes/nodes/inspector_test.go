package nodes

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

func node(name string, labels map[string]string, taints ...corev1.Taint) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec:       corev1.NodeSpec{ProviderID: "aws:///eu-north-1a/i-" + name, Taints: taints},
		Status: corev1.NodeStatus{
			Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("4Gi")},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1930m"), corev1.ResourceMemory: resource.MustParse("3036Mi")},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
}

type podOpt func(*corev1.Pod)

func pod(ns, name, nodeName, cpu, mem string, opts ...podOpt) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"app": name}},
		Spec: corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{
			Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem),
			}},
		}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	for _, o := range opts {
		o(p)
	}
	return p
}

func ownedBy(kind string) podOpt {
	return func(p *corev1.Pod) {
		yes := true
		p.OwnerReferences = []metav1.OwnerReference{{Kind: kind, Name: "owner", Controller: &yes, APIVersion: "apps/v1"}}
	}
}

func TestListSumsRequestsLikeKubectl(t *testing.T) {
	init := pod("a", "with-init", "w1", "100m", "100Mi", ownedBy("ReplicaSet"))
	init.Spec.InitContainers = []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("50Mi")},
	}}}
	done := pod("a", "finished", "w1", "1", "1Gi")
	done.Status.Phase = corev1.PodSucceeded

	kube := fake.NewClientset(
		node("w1", map[string]string{"node.kubernetes.io/instance-type": "t3.medium", "kubeopera.io/lifecycle": "spot"}),
		node("cp", map[string]string{"node-role.kubernetes.io/control-plane": ""}),
		pod("a", "web", "w1", "250m", "512Mi", ownedBy("ReplicaSet")),
		init, done,
	)
	list, err := NewInspector(kube, nil).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "cp" || list[0].Protected == "" {
		t.Fatalf("want the control plane first and marked protected: %+v", list)
	}
	w := list[1]
	// web 250m + with-init max(100m, 500m init) = 750m; finished pod excluded.
	if w.CPU.Requested != 750 {
		t.Errorf("cpu requested = %dm, want 750m", w.CPU.Requested)
	}
	if want := int64(512+100) << 20; w.Memory.Requested != want {
		t.Errorf("memory requested = %d, want %d", w.Memory.Requested, want)
	}
	if w.PodCount != 2 || w.CapacityType != "spot" || w.InstanceType != "t3.medium" || w.InstanceID != "i-w1" {
		t.Errorf("summary = %+v", w)
	}
	if w.Memory.Used != nil {
		t.Error("usage must be nil without metrics")
	}
}

func TestCapacityTypeFallbacks(t *testing.T) {
	for labels, want := range map[string]string{
		"karpenter.sh/capacity-type=spot":            "spot",
		"eks.amazonaws.com/capacityType=ON_DEMAND":   "on-demand",
		"cloud.google.com/gke-spot=true":             "spot",
		"kubernetes.azure.com/scalesetpriority=spot": "spot",
		"kubeopera.io/lifecycle=on-demand":           "on-demand",
		"unrelated=label":                            "",
	} {
		k, v, _ := cut(labels, "=")
		if got := capacityType(map[string]string{k: v}); got != want {
			t.Errorf("%s -> %q, want %q", labels, got, want)
		}
	}
}

func cut(s, sep string) (string, string, bool) {
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i:i+len(sep)] == sep {
			return s[:i], s[i+len(sep):], true
		}
	}
	return s, "", false
}

func TestPlanDrainClassifiesPods(t *testing.T) {
	mirror := pod("kube-system", "static", "w1", "10m", "10Mi")
	mirror.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "x"}
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-pdb"},
		Spec:       policyv1.PodDisruptionBudgetSpec{MinAvailable: &intstr.IntOrString{IntVal: 1}, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "pg"}}},
		Status:     policyv1.PodDisruptionBudgetStatus{DisruptionsAllowed: 0},
	}
	kube := fake.NewClientset(
		node("w1", nil, corev1.Taint{Key: entity.DedicatedTaintKey, Value: "database", Effect: corev1.TaintEffectNoSchedule}),
		node("w2", nil),
		node("cp", map[string]string{"node-role.kubernetes.io/control-plane": ""}),
		pod("a", "web", "w1", "100m", "100Mi", ownedBy("ReplicaSet")),
		pod("kube-system", "calico", "w1", "100m", "100Mi", ownedBy("DaemonSet")),
		pod("db", "pg", "w1", "100m", "100Mi", ownedBy("StatefulSet")),
		pod("a", "orphan", "w1", "10m", "10Mi"),
		mirror, pdb,
	)
	f, err := NewInspector(kube, nil).PlanDrain(context.Background(), "w1")
	if err != nil {
		t.Fatal(err)
	}
	if !f.Exists || f.Dedicated != "database" || f.SchedulableLeft != 1 || f.InstanceID != "i-w1" {
		t.Errorf("facts = %+v", f)
	}
	got := map[string]string{}
	for _, p := range f.Pods {
		got[p.Name] = p.Action
	}
	want := map[string]string{"web": "evict", "calico": "skip", "pg": "blocked", "orphan": "evict", "static": "skip"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s, want %s", k, got[k], v)
		}
	}

	missing, err := NewInspector(kube, nil).PlanDrain(context.Background(), "nope")
	if err != nil || missing.Exists {
		t.Errorf("missing node: %+v, %v", missing, err)
	}
}

func TestEvictMapsAPIErrors(t *testing.T) {
	kube := fake.NewClientset()
	kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		switch a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction).Name {
		case "blocked":
			return true, nil, apierrors.NewTooManyRequests("pdb", 10)
		case "gone":
			return true, nil, apierrors.NewNotFound(corev1.Resource("pods"), "gone")
		}
		return true, nil, nil
	})
	in := NewInspector(kube, nil)
	if err := in.Evict(context.Background(), "a", "blocked", nil); !errors.Is(err, port.ErrEvictionBlocked) {
		t.Errorf("429: %v", err)
	}
	if err := in.Evict(context.Background(), "a", "gone", nil); !errors.Is(err, port.ErrPodGone) {
		t.Errorf("404: %v", err)
	}
	if err := in.Evict(context.Background(), "a", "fine", nil); err != nil {
		t.Errorf("ok: %v", err)
	}
}

func TestCordon(t *testing.T) {
	kube := fake.NewClientset(node("w1", nil))
	in := NewInspector(kube, nil)
	if err := in.Cordon(context.Background(), "w1", true); err != nil {
		t.Fatal(err)
	}
	n, _ := kube.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if !n.Spec.Unschedulable {
		t.Error("not cordoned")
	}
	if got := n.Annotations[entity.CordonedByAnnotation]; got != entity.CordonedByNodesManager {
		t.Errorf("cordon annotation = %q, want %q (auto-uncordon would reverse the cordon)", got, entity.CordonedByNodesManager)
	}
	if err := in.Cordon(context.Background(), "w1", false); err != nil {
		t.Fatal(err)
	}
	n, _ = kube.CoreV1().Nodes().Get(context.Background(), "w1", metav1.GetOptions{})
	if n.Spec.Unschedulable {
		t.Error("still cordoned")
	}
	if _, ok := n.Annotations[entity.CordonedByAnnotation]; ok {
		t.Error("uncordon left the cordon annotation behind")
	}
	if err := in.Cordon(context.Background(), "missing", true); !errors.Is(err, port.ErrNodeNotFound) {
		t.Errorf("missing node: %v", err)
	}
}

func TestSetTaintIsIdempotentAndDeleteNode(t *testing.T) {
	kube := fake.NewClientset(node("w1", nil, corev1.Taint{Key: "other", Effect: corev1.TaintEffectNoSchedule}))
	in := NewInspector(kube, nil)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := in.SetTaint(ctx, "w1", entity.PressureTaintKey, "memory", true); err != nil {
			t.Fatal(err)
		}
	}
	n, _ := kube.CoreV1().Nodes().Get(ctx, "w1", metav1.GetOptions{})
	if len(n.Spec.Taints) != 2 || n.Spec.Taints[1].Key != entity.PressureTaintKey || n.Spec.Taints[1].Value != "memory" {
		t.Fatalf("taints = %+v", n.Spec.Taints)
	}
	list, _ := in.List(ctx)
	if len(list) != 1 || len(list[0].TaintKeys) != 2 {
		t.Errorf("summary taint keys = %v", list[0].TaintKeys)
	}
	if err := in.SetTaint(ctx, "w1", entity.PressureTaintKey, "", false); err != nil {
		t.Fatal(err)
	}
	n, _ = kube.CoreV1().Nodes().Get(ctx, "w1", metav1.GetOptions{})
	if len(n.Spec.Taints) != 1 || n.Spec.Taints[0].Key != "other" {
		t.Errorf("after removal taints = %+v; the other taint must stay", n.Spec.Taints)
	}
	if err := in.DeleteNode(ctx, "w1"); err != nil {
		t.Fatal(err)
	}
	if err := in.DeleteNode(ctx, "w1"); err != nil {
		t.Errorf("deleting a node that's already gone: %v", err)
	}
}
