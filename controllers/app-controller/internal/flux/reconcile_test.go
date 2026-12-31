package flux

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/api/v1alpha1"
)

// Each new generation asks Flux to fetch once; running again for the same one
// asks nothing new, and other annotations survive.
func TestGitRepositoryAsksForAFetchPerGeneration(t *testing.T) {
	k8s := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	c, ctx := NewClient(k8s), context.Background()
	app := &v1alpha1.KubeOperaApp{}
	app.Name, app.Generation = "shop", 1
	get := func() *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(gitRepoGVK)
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: fluxNamespace, Name: "shop"}, u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	ensure := func() *unstructured.Unstructured {
		if err := c.EnsureGitRepository(ctx, app); err != nil {
			t.Fatal(err)
		}
		return get()
	}

	first := ensure()
	if first.GetAnnotations()[reconcileRequestAnnotation] != "generation-1" {
		t.Fatalf("annotations %v", first.GetAnnotations())
	}
	a := first.GetAnnotations()
	a["other"] = "kept"
	first.SetAnnotations(a)
	if err := k8s.Update(ctx, first); err != nil {
		t.Fatal(err)
	}
	before := get().GetResourceVersion()
	if ensure().GetResourceVersion() != before {
		t.Fatal("the same generation changed the GitRepository")
	}
	app.Generation = 2
	if got := ensure().GetAnnotations(); got[reconcileRequestAnnotation] != "generation-2" || got["other"] != "kept" {
		t.Fatalf("annotations %v", got)
	}
}
