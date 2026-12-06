package kubernetes

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
)

func TestDeleteKubeOperaAppRemovesOnlyItsOwnNamespace(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, ns string, labels map[string]interface{}, apps ...string) (*CRClient, func() bool) {
		t.Helper()
		client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			kubeOperaAppGVR: "KubeOperaAppList",
			namespaceGVR:    "NamespaceList",
		})
		meta := map[string]interface{}{"name": ns}
		if labels != nil {
			meta["labels"] = labels
		}
		obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "Namespace", "metadata": meta}}
		if _, err := client.Resource(namespaceGVR).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, name := range apps {
			cr := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "kubeopera.io/v1alpha1", "kind": "KubeOperaApp",
				"metadata": map[string]interface{}{"name": name, "namespace": ns},
			}}
			if _, err := client.Resource(kubeOperaAppGVR).Namespace(ns).Create(ctx, cr, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return &CRClient{dynamic: client, cfg: &config.Config{FluxTargetNamespace: "production"}}, func() bool {
			_, err := client.Resource(namespaceGVR).Get(ctx, ns, metav1.GetOptions{})
			return !apierrors.IsNotFound(err)
		}
	}
	ours := map[string]interface{}{"app.kubernetes.io/managed-by": "kubeopera"}

	t.Run("its own namespace goes", func(t *testing.T) {
		c, exists := setup(t, "web", ours, "web")
		if err := c.DeleteKubeOperaApp(ctx, "web", "web", ""); err != nil {
			t.Fatal(err)
		}
		if exists() {
			t.Fatal("namespace left behind")
		}
	})
	t.Run("with no CR left, it still goes", func(t *testing.T) {
		c, exists := setup(t, "web", ours)
		if err := c.DeleteKubeOperaApp(ctx, "web", "web", ""); err != nil {
			t.Fatal(err)
		}
		if exists() {
			t.Fatal("namespace left behind")
		}
	})
	t.Run("a shared namespace stays", func(t *testing.T) {
		c, exists := setup(t, "production", ours, "web", "api")
		if err := c.DeleteKubeOperaApp(ctx, "web", "", ""); err != nil {
			t.Fatal(err)
		}
		if !exists() {
			t.Fatal("deleted the shared namespace")
		}
	})
	t.Run("one we didn't make stays", func(t *testing.T) {
		c, exists := setup(t, "web", nil, "web")
		if err := c.DeleteKubeOperaApp(ctx, "web", "web", ""); err != nil {
			t.Fatal(err)
		}
		if !exists() {
			t.Fatal("deleted a namespace we didn't make")
		}
	})
	t.Run("one with another app in it stays", func(t *testing.T) {
		c, exists := setup(t, "web", ours, "web", "other")
		if err := c.DeleteKubeOperaApp(ctx, "web", "web", ""); err != nil {
			t.Fatal(err)
		}
		if !exists() {
			t.Fatal("deleted a namespace with another app in it")
		}
	})
}
