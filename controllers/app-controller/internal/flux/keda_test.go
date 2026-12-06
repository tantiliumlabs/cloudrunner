package flux

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEnsureKEDAInstallsAndWaitsForItsCRD(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	k8s := fake.NewClientBuilder().WithScheme(scheme).Build()
	c := NewClient(k8s)
	ctx := context.Background()

	ready, err := c.EnsureKEDA(ctx)
	if err != nil || ready {
		t.Fatalf("before the CRD: ready=%v err=%v", ready, err)
	}
	var release unstructured.Unstructured
	release.SetGroupVersionKind(helmReleaseGVK)
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: kedaNamespace, Name: kedaRelease}, &release); err != nil {
		t.Fatal(err)
	}
	version, _, _ := unstructured.NestedString(release.Object, "spec", "chart", "spec", "version")
	if version != kedaChartVersion {
		t.Fatalf("chart version %q", version)
	}

	// Doing it again changes nothing and doesn't fail.
	if _, err := c.EnsureKEDA(ctx); err != nil {
		t.Fatalf("second call: %v", err)
	}

	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	crd.SetName(kedaCRD)
	if err := k8s.Create(ctx, crd); err != nil {
		t.Fatal(err)
	}
	ready, err = c.EnsureKEDA(ctx)
	if err != nil || !ready {
		t.Fatalf("after the CRD: ready=%v err=%v", ready, err)
	}
	var ns corev1.Namespace
	if err := k8s.Get(ctx, client.ObjectKey{Name: kedaNamespace}, &ns); err != nil {
		t.Fatal(err)
	}
}
