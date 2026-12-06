package kube

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newTestClient(t *testing.T, objs ...runtime.Object) *SecretClient {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return &SecretClient{k8s: fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).Build()}
}

func namespaceLabels(t *testing.T, s *SecretClient, name string) map[string]string {
	t.Helper()
	var ns corev1.Namespace
	if err := s.k8s.Get(context.Background(), types.NamespacedName{Name: name}, &ns); err != nil {
		t.Fatal(err)
	}
	return ns.Labels
}

func TestEnsureNamespaceCreatesWithPodSecurity(t *testing.T) {
	s := newTestClient(t)
	if err := s.EnsureNamespace(context.Background(), "vcluster-new"); err != nil {
		t.Fatal(err)
	}
	labels := namespaceLabels(t, s, "vcluster-new")
	if labels["pod-security.kubernetes.io/enforce"] != "baseline" || labels["pod-security.kubernetes.io/warn"] != "restricted" {
		t.Fatalf("labels = %v", labels)
	}
}

func TestEnsureNamespaceLabelsExistingAndKeepsOthers(t *testing.T) {
	existing := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "vcluster-old", Labels: map[string]string{"team": "a"}}}
	s := newTestClient(t, existing)
	if err := s.EnsureNamespace(context.Background(), "vcluster-old"); err != nil {
		t.Fatal(err)
	}
	labels := namespaceLabels(t, s, "vcluster-old")
	if labels["team"] != "a" {
		t.Fatal("existing labels must be kept")
	}
	if !hasLabels(labels, PodSecurityLabels) {
		t.Fatalf("pod security labels missing: %v", labels)
	}
	// A second call is a no-op.
	if err := s.EnsureNamespace(context.Background(), "vcluster-old"); err != nil {
		t.Fatal(err)
	}
}
