package nodes

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

var ng = map[string]string{"eks.amazonaws.com/nodegroup": "web"}

func noted(kv map[string]string) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Annotations = kv }
}

func asking(cpu, mem string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Containers = []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}}}}
	}
}

func TestScaleDownHoldLeavesOthersProtectionAlone(t *testing.T) {
	ctx, now := context.Background(), time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	kube := fake.NewClientset(capNode("a", ng), capNode("theirs", ng, noted(map[string]string{caScaleDownDisabled: "true"})),
		capNode("other", map[string]string{"eks.amazonaws.com/nodegroup": "db"}))
	i := NewInspector(kube, nil)
	get := func(name string) map[string]string {
		n, err := kube.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return n.Annotations
	}
	until, err := i.HoldScaleDown(ctx, "web", nil, now, 2*time.Hour)
	if err != nil || !until.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("%v %v", until, err)
	}
	if a := get("a"); a[caScaleDownDisabled] != "true" || a[holdUntil] == "" {
		t.Errorf("a: %v", a)
	}
	if len(get("other")) != 0 || get("theirs")[holdUntil] != "" {
		t.Errorf("touched nodes it shouldn't: %v %v", get("other"), get("theirs"))
	}
	if u, _ := i.HoldScaleDown(ctx, "web", nil, now.Add(30*time.Minute), 2*time.Hour); !u.Equal(until) {
		t.Errorf("early renewal moved the hold to %v", u)
	}
	// Plimsoll stops: the hold ends by itself, and only then.
	if ok, err := i.ReleaseExpiredHolds(ctx, now.Add(time.Hour)); ok || err != nil {
		t.Errorf("released early: %v %v", ok, err)
	}
	if ok, err := i.ReleaseExpiredHolds(ctx, now.Add(2*time.Hour)); !ok || err != nil {
		t.Errorf("not released: %v %v", ok, err)
	}
	if a := get("a"); a[caScaleDownDisabled] != "" || a[holdUntil] != "" {
		t.Errorf("a after: %v", a)
	}
	if get("theirs")[caScaleDownDisabled] != "true" {
		t.Error("someone else's protection was removed")
	}
}

func TestRemovalCandidates(t *testing.T) {
	ctx := context.Background()
	names := func(nodes []*corev1.Node, pods ...*corev1.Pod) []string {
		kube := fake.NewClientset()
		for _, n := range nodes {
			_ = kube.Tracker().Add(n)
		}
		for _, p := range pods {
			_ = kube.Tracker().Add(p)
		}
		cs, err := NewInspector(kube, nil).RemovalCandidates(ctx, "web", nil)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, c := range cs {
			out = append(out, c.Node)
		}
		return out
	}
	same := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: %v, want %v", name, got, want)
			return
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%s: %v, want %v", name, got, want)
			}
		}
	}
	a, b := capNode("a", ng, instance("i-a")), capNode("b", ng, instance("i-b")) // 2 CPU, 4Gi each

	same("least used first", names([]*corev1.Node{a, b}, capPod("p1", "a", asking("500m", "1Gi")), capPod("p2", "b", asking("200m", "1Gi"))), "b", "a")
	same("too full to empty either", names([]*corev1.Node{a, b}, capPod("p1", "a", asking("1500m", "1Gi")), capPod("p2", "b", asking("1500m", "1Gi"))))
	same("placeholders give way", names([]*corev1.Node{a, b}, capPod("p1", "a", asking("1500m", "1Gi")), capPod("h", "b", asking("1500m", "1Gi"), asHeadroom)), "b", "a")
	same("the last node stays", names([]*corev1.Node{a}, capPod("p1", "a", asking("100m", "1Gi"))))

	cordoned := capNode("c", ng, instance("i-c"), func(n *corev1.Node) { n.Spec.Unschedulable = true })
	same("a person's cordon is left alone", names([]*corev1.Node{a, b, cordoned}), "a", "b")
	resumed := capNode("c", ng, instance("i-c"), noted(map[string]string{removingAnnotation: "true"}),
		func(n *corev1.Node) { n.Spec.Unschedulable = true })
	same("a removal cut off is finished first", names([]*corev1.Node{a, b, resumed}), "c", "a", "b")
}
