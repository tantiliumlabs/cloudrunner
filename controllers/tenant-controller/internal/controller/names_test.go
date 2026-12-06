package controller

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/api/v1alpha1"
)

func tenant(name, envName string, status v1alpha1.TenantStatus) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kubeopera-system"},
		Spec:       v1alpha1.TenantSpec{TenantName: envName},
		Status:     status,
	}
}

// Two cloudspaces with an environment called "dev" must not get the same
// vCluster namespace or kubeconfig Secret.
func TestNewTenantsWithTheSameEnvironmentNameGetTheirOwnNames(t *testing.T) {
	a := tenant("cs-ed90468e-dev", "dev", v1alpha1.TenantStatus{})
	b := tenant("cs-20804799-dev", "dev", v1alpha1.TenantStatus{})

	_, nsA := vClusterNames(a)
	_, nsB := vClusterNames(b)
	if nsA == nsB {
		t.Fatalf("both tenants got namespace %q", nsA)
	}
	if nsB != "vcluster-cs-20804799-dev" {
		t.Errorf("namespace = %q, want vcluster-cs-20804799-dev", nsB)
	}
	if kubeconfigSecretName(a) == kubeconfigSecretName(b) {
		t.Fatalf("both tenants got kubeconfig secret %q", kubeconfigSecretName(a))
	}
}

func TestExistingTenantsKeepTheirRecordedNames(t *testing.T) {
	old := tenant("cs-ed90468e-dev", "dev", v1alpha1.TenantStatus{
		VClusterName:     "vc-dev",
		Namespace:        "vcluster-dev",
		KubeconfigSecret: "tenant-ed90468e-a753-4dfc-a2a4-01a899506559-kubeconfig",
	})
	release, ns := vClusterNames(old)
	if release != "vc-dev" || ns != "vcluster-dev" {
		t.Errorf("names = %q, %q; want vc-dev, vcluster-dev", release, ns)
	}
	if got := kubeconfigSecretName(old); got != old.Status.KubeconfigSecret {
		t.Errorf("kubeconfig secret = %q, want %q", got, old.Status.KubeconfigSecret)
	}
}

func TestNamespaceIsAValidDNSLabel(t *testing.T) {
	long := tenant("cs-20804799-"+strings.Repeat("a", 29)+"-", "x", v1alpha1.TenantStatus{})
	_, ns := vClusterNames(long)
	if len(ns) > 63 || strings.HasSuffix(ns, "-") {
		t.Errorf("namespace %q is not a valid DNS label", ns)
	}
}

func TestOtherTenantUsingFindsASharedNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	shared := v1alpha1.TenantStatus{VClusterName: "vc-dev", Namespace: "vcluster-dev"}
	a := tenant("cs-ed90468e-dev", "dev", shared)
	b := tenant("cs-20804799-dev", "dev", shared)
	c := tenant("cs-11111111-prod", "prod", v1alpha1.TenantStatus{Namespace: "vcluster-cs-11111111-prod"})
	r := &TenantReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(a, b, c).Build()}

	onDev := func(t *v1alpha1.Tenant) bool { return t.Status.Namespace == "vcluster-dev" }
	got, err := r.otherTenantUsing(context.Background(), b, onDev)
	if err != nil {
		t.Fatal(err)
	}
	if got != "cs-ed90468e-dev" {
		t.Errorf("otherTenantUsing = %q, want cs-ed90468e-dev", got)
	}

	onProd := func(t *v1alpha1.Tenant) bool { return t.Status.Namespace == "vcluster-cs-11111111-prod" }
	if got, _ := r.otherTenantUsing(context.Background(), c, onProd); got != "" {
		t.Errorf("a tenant matched itself: %q", got)
	}
}
