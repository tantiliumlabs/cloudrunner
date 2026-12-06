package kubernetes

import (
	"context"
	"encoding/base64"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
)

func TestCopyAppPullSecret(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kubeOperaAppGVR: "KubeOperaAppList",
		secretGVR:       "SecretList",
	})
	c := &CRClient{dynamic: client, cfg: &config.Config{}}
	ctx := context.Background()

	cr := func(name string, spec map[string]interface{}) {
		t.Helper()
		obj := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "kubeopera.io/v1alpha1", "kind": "KubeOperaApp",
			"metadata": map[string]interface{}{"name": name, "namespace": name}, "spec": spec,
		}}
		if _, err := client.Resource(kubeOperaAppGVR).Namespace(name).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	// No CR, or a public image: nothing to copy, and that isn't an error.
	if name, err := c.copyAppPullSecret(ctx, "gone", "gone", "worker", "worker-registry-creds"); err != nil || name != "" {
		t.Fatalf("missing CR: %q %v", name, err)
	}
	cr("public", map[string]interface{}{})
	if name, err := c.copyAppPullSecret(ctx, "public", "public", "worker", "worker-registry-creds"); err != nil || name != "" {
		t.Fatalf("public image: %q %v", name, err)
	}

	cr("web", map[string]interface{}{"registry": map[string]interface{}{"secretRef": "web-registry-creds"}})

	// A CR pointing at a secret that's gone must not create the app without one.
	if _, err := c.copyAppPullSecret(ctx, "web", "web", "worker", "worker-registry-creds"); err == nil {
		t.Fatal("missing secret should be an error")
	}

	config := `{"auths":{"ghcr.io":{"auth":"abc"}}}`
	secret := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]interface{}{"name": "web-registry-creds", "namespace": "web"},
		"data":     map[string]interface{}{".dockerconfigjson": base64.StdEncoding.EncodeToString([]byte(config))},
	}}
	if _, err := client.Resource(secretGVR).Namespace("web").Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	name, err := c.copyAppPullSecret(ctx, "web", "web", "worker", "worker-registry-creds")
	if err != nil || name != "worker-registry-creds" {
		t.Fatalf("copy: %q %v", name, err)
	}
	copied, err := client.Resource(secretGVR).Namespace("worker").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The fake client doesn't turn stringData into data, as a real API server does.
	got, _, _ := unstructured.NestedString(copied.Object, "stringData", ".dockerconfigjson")
	if got != config {
		t.Fatalf("copied config = %q", got)
	}
}
