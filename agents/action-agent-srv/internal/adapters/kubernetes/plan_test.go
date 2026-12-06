package kubernetes

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func pod(ns, name, node, ownerKind string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, OwnerReferences: []metav1.OwnerReference{{Kind: ownerKind, Name: name + "-owner"}}},
		Spec:       corev1.PodSpec{NodeName: node},
	}
}

func TestPlanDrainChangesNothing(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}}}
	client := fake.NewSimpleClientset(node,
		pod("web", "api-1", "n1", "ReplicaSet"),
		pod("kube-system", "fluentbit-x", "n1", "DaemonSet"),
		pod("web", "elsewhere", "n2", "ReplicaSet"))
	e := &Executor{client: client}

	plan, err := e.PlanDrain(context.Background(), "n1")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ready || plan.Unschedulable || len(plan.Skipped) != 1 || !strings.Contains(plan.Summary, "Cordon node n1") {
		t.Fatalf("plan %+v", plan)
	}
	// The fake client ignores field selectors, so pods on n2 can appear; the
	// real API filters them. What matters: nothing was changed.
	for _, a := range client.Actions() {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Fatalf("dry run made a %s call", a.GetVerb())
		}
	}
}

func TestPlanRollbackDescribesARestart(t *testing.T) {
	replicas := int32(3)
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "web", Name: "api", Annotations: map[string]string{"deployment.kubernetes.io/revision": "7"}},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Image: "ghcr.io/acme/api:1.4"}}}}},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 2},
	}
	client := fake.NewSimpleClientset(d)
	plan, err := (&Executor{client: client}).PlanRollback(context.Background(), "web", "api")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Replicas != 3 || plan.ReadyReplicas != 2 || plan.Revision != "7" || plan.Images[0] != "ghcr.io/acme/api:1.4" || !strings.Contains(plan.Summary, "do not change") {
		t.Fatalf("plan %+v", plan)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() != "get" {
			t.Fatalf("dry run made a %s call", a.GetVerb())
		}
	}
}
