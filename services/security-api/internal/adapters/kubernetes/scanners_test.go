package kubernetes

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func int32p(v int32) *int32 { return &v }

func objects() (*appsv1.Deployment, *appsv1.DaemonSet) {
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "trivy-operator", Namespace: "trivy-system"},
		Spec:       appsv1.DeploymentSpec{Replicas: int32p(2)},
	}
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: "falco", Namespace: "falco"},
	}
	ds.Spec.Template.Spec.NodeSelector = map[string]string{"node-role.kubernetes.io/worker": "true"}
	return d, ds
}

func targets(t *testing.T) []Target {
	ts, err := ParseTargets("Trivy=deployment:trivy-system/trivy-operator,Falco=daemonset:falco/falco,Missing=deployment:kyverno/kyverno-reports-controller")
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestApply_PausesAndResumes(t *testing.T) {
	ctx := context.Background()
	d, ds := objects()
	client := fake.NewSimpleClientset(d, ds)
	s := NewScanners(client, targets(t))

	if err := s.Apply(ctx, false); err != nil {
		t.Fatalf("pause: %v", err)
	}
	gotD, _ := client.AppsV1().Deployments("trivy-system").Get(ctx, "trivy-operator", metav1.GetOptions{})
	if *gotD.Spec.Replicas != 0 || gotD.Annotations[ReplicasAnnotation] != "2" {
		t.Fatalf("deployment not paused: replicas=%d annotations=%v", *gotD.Spec.Replicas, gotD.Annotations)
	}
	gotDS, _ := client.AppsV1().DaemonSets("falco").Get(ctx, "falco", metav1.GetOptions{})
	sel := gotDS.Spec.Template.Spec.NodeSelector
	if sel[PauseNodeSelector] != "true" || sel["node-role.kubernetes.io/worker"] != "true" {
		t.Fatalf("daemonset not paused, or its own selector lost: %v", sel)
	}

	states := s.States(ctx)
	if !states[0].Paused || !states[1].Paused || states[2].Error != "not installed" {
		t.Fatalf("states after pause: %+v", states)
	}

	if err := s.Apply(ctx, true); err != nil {
		t.Fatalf("resume: %v", err)
	}
	gotD, _ = client.AppsV1().Deployments("trivy-system").Get(ctx, "trivy-operator", metav1.GetOptions{})
	if *gotD.Spec.Replicas != 2 {
		t.Fatalf("deployment should come back at its own 2 replicas, got %d", *gotD.Spec.Replicas)
	}
	if _, ok := gotD.Annotations[ReplicasAnnotation]; ok {
		t.Fatalf("replicas annotation should be cleared")
	}
	gotDS, _ = client.AppsV1().DaemonSets("falco").Get(ctx, "falco", metav1.GetOptions{})
	if _, ok := gotDS.Spec.Template.Spec.NodeSelector[PauseNodeSelector]; ok {
		t.Fatalf("pause selector should be removed: %v", gotDS.Spec.Template.Spec.NodeSelector)
	}
}

func TestApply_NoChangeMeansNoPatch(t *testing.T) {
	ctx := context.Background()
	d, ds := objects()
	client := fake.NewSimpleClientset(d, ds)
	s := NewScanners(client, targets(t))
	if err := s.Apply(ctx, true); err != nil {
		t.Fatal(err)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "patch" {
			t.Fatalf("running scanners told to run should not be patched: %v", a)
		}
	}
}

func TestParseTargets(t *testing.T) {
	ts, err := ParseTargets(DefaultTargets)
	if err != nil || len(ts) != 4 || ts[1].Kind != "daemonset" || ts[2].Name != "Kyverno background scans" {
		t.Fatalf("default targets: %+v %v", ts, err)
	}
	for _, bad := range []string{"", "Trivy", "Trivy=statefulset:a/b", "Trivy=deployment:a", "Trivy=deployment:/b"} {
		if _, err := ParseTargets(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
