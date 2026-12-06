package kubernetes

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
)

// Live on dev: an "mpayer" in one environment held the CR mpayer/mpayer, and
// a second "mpayer" deployed into another environment was saved but never
// deployed. Deleting the second one would have removed the first one's CR
// and namespace, and updating it would have rewritten the first one's spec.
func TestKubeOperaAppCRBelongsToOneApp(t *testing.T) {
	ctx := context.Background()
	const owner = "app-dev-mpayer"
	setup := func(t *testing.T, labels map[string]interface{}) (*CRClient, *dynamicfake.FakeDynamicClient) {
		t.Helper()
		client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			kubeOperaAppGVR: "KubeOperaAppList",
			namespaceGVR:    "NamespaceList",
			secretGVR:       "SecretList",
		})
		ns := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]interface{}{"name": "mpayer", "labels": map[string]interface{}{"app.kubernetes.io/managed-by": "kubeopera"}},
		}}
		if _, err := client.Resource(namespaceGVR).Create(ctx, ns, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		meta := map[string]interface{}{"name": "mpayer", "namespace": "mpayer"}
		if labels != nil {
			meta["labels"] = labels
		}
		cr := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "kubeopera.io/v1alpha1", "kind": "KubeOperaApp", "metadata": meta,
			"spec":   map[string]interface{}{"marker": "first"},
			"status": map[string]interface{}{"phase": "Ready"},
		}}
		if _, err := client.Resource(kubeOperaAppGVR).Namespace("mpayer").Create(ctx, cr, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		return &CRClient{dynamic: client, cfg: &config.Config{FluxTargetNamespace: "production"}}, client
	}
	owned := map[string]interface{}{labelAppID: owner}
	other := &models.App{ID: "app-demo-mpayer", Name: "mpayer", Namespace: "mpayer", TenantID: "t1", Image: "nginx"}
	untouched := func(t *testing.T, client *dynamicfake.FakeDynamicClient) {
		t.Helper()
		cr, err := client.Resource(kubeOperaAppGVR).Namespace("mpayer").Get(ctx, "mpayer", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("the first app's CR is gone: %v", err)
		}
		if marker, _, _ := unstructured.NestedString(cr.Object, "spec", "marker"); marker != "first" {
			t.Fatalf("the first app's spec was rewritten: %v", cr.Object["spec"])
		}
		if _, err := client.Resource(namespaceGVR).Get(ctx, "mpayer", metav1.GetOptions{}); err != nil {
			t.Fatalf("the first app's namespace is gone: %v", err)
		}
	}

	t.Run("the name is free only when no other app holds it", func(t *testing.T) {
		c, _ := setup(t, owned)
		if err := c.CheckAppNameFree(ctx, other); !errors.Is(err, ports.ErrAppNameTaken) {
			t.Fatalf("another app's CR: %v", err)
		}
		if err := c.CheckAppNameFree(ctx, &models.App{ID: owner, Name: "mpayer", Namespace: "mpayer"}); err != nil {
			t.Fatalf("its own CR: %v", err)
		}
		if err := c.CheckAppNameFree(ctx, &models.App{ID: "x", Name: "fresh", Namespace: "fresh"}); err != nil {
			t.Fatalf("no CR: %v", err)
		}
		legacy, _ := setup(t, nil)
		if err := legacy.CheckAppNameFree(ctx, other); err != nil {
			t.Fatalf("a CR without the label predates it and counts as the caller's: %v", err)
		}
	})

	t.Run("create writes nothing into another app's namespace", func(t *testing.T) {
		c, client := setup(t, owned)
		creds := &ports.RegistryCredentials{Registry: "ghcr.io", Username: "u", Password: "p"}
		if err := c.CreateKubeOperaApp(ctx, other, creds); !errors.Is(err, ports.ErrAppNameTaken) {
			t.Fatalf("got %v", err)
		}
		if _, err := client.Resource(secretGVR).Namespace("mpayer").Get(ctx, "mpayer-registry-creds", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("a pull secret was written into the first app's namespace: %v", err)
		}
		untouched(t, client)
	})

	t.Run("update leaves another app's CR alone", func(t *testing.T) {
		c, client := setup(t, owned)
		if err := c.UpdateKubeOperaApp(ctx, other); !errors.Is(err, ports.ErrAppNameTaken) {
			t.Fatalf("got %v", err)
		}
		untouched(t, client)
	})

	t.Run("delete leaves another app's CR and namespace alone", func(t *testing.T) {
		c, client := setup(t, owned)
		if err := c.DeleteKubeOperaApp(ctx, "mpayer", "mpayer", other.ID); err != nil {
			t.Fatalf("got %v", err)
		}
		untouched(t, client)
	})

	t.Run("delete still removes its own CR", func(t *testing.T) {
		c, client := setup(t, owned)
		if err := c.DeleteKubeOperaApp(ctx, "mpayer", "mpayer", owner); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Resource(kubeOperaAppGVR).Namespace("mpayer").Get(ctx, "mpayer", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("its own CR survived: %v", err)
		}
	})

	t.Run("status isn't borrowed from another app", func(t *testing.T) {
		c, _ := setup(t, owned)
		if _, err := c.GetKubeOperaAppStatus(ctx, "mpayer", "mpayer", other.ID); !errors.Is(err, ports.ErrAppNameTaken) {
			t.Fatalf("got %v", err)
		}
		st, err := c.GetKubeOperaAppStatus(ctx, "mpayer", "mpayer", owner)
		if err != nil || st.Phase != "Ready" {
			t.Fatalf("its own status: %+v %v", st, err)
		}
	})
}
