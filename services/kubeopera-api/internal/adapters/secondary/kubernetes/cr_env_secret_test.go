package kubernetes

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/config"
)

func sealedApp() *models.App {
	return &models.App{
		ID: "app-1", Name: "web", Namespace: "web", Image: "nginx:1", Cluster: "acme",
		Configuration: models.Configuration{
			Port: 8080,
			EnvVars: []models.EnvVar{
				{Key: "MODE", Value: "prod"},
				{Key: "API_KEY", IsSecret: true, Sealed: "AgSEALED"},
			},
		},
	}
}

func TestCRSpecReferencesSealedVariablesWithoutTheirValues(t *testing.T) {
	spec := appToCRSpec(sealedApp(), &config.Config{}, "")
	raw, _ := json.Marshal(spec)
	if strings.Contains(string(raw), "AgSEALED") {
		t.Fatal("sealed value written into the CR (and so the git manifest)")
	}

	var got struct {
		Schema struct {
			App struct {
				PodAnnotations map[string]string `json:"podAnnotations"`
				Containers     []struct {
					Env []map[string]interface{} `json:"env"`
				} `json:"containers"`
			} `json:"app"`
		} `json:"schema"`
		EnvSecret map[string]string `json:"envSecret"`
	}
	_ = json.Unmarshal(raw, &got)
	env := got.Schema.App.Containers[0].Env
	if env[0]["value"] != "prod" {
		t.Fatalf("plain variable: %+v", env[0])
	}
	ref, _ := json.Marshal(env[1])
	if string(ref) != `{"name":"API_KEY","valueFrom":{"secretKeyRef":{"key":"API_KEY","name":"web-env"}}}` {
		t.Fatalf("sealed variable: %s", ref)
	}
	rev := models.EnvSecretRevision(sealedApp().Configuration.EnvVars)
	if got.Schema.App.PodAnnotations[envSecretRevisionAnnotation] != rev || got.EnvSecret["secretRef"] != "web-env" || got.EnvSecret["revision"] != rev {
		t.Fatalf("revision not wired: %+v %+v", got.Schema.App.PodAnnotations, got.EnvSecret)
	}

	plain := sealedApp()
	plain.Configuration.EnvVars = plain.Configuration.EnvVars[:1]
	spec = appToCRSpec(plain, &config.Config{}, "")
	if _, ok := spec["envSecret"]; ok {
		t.Fatal("envSecret set without sealed variables")
	}
	if _, ok := spec["schema"].(map[string]interface{})["app"].(map[string]interface{})["podAnnotations"]; ok {
		t.Fatal("pod annotations changed for an app without sealed variables")
	}
}

func TestSyncEnvSealedSecret(t *testing.T) {
	scheme := runtime.NewScheme()
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		sealedSecretGVR: "SealedSecretList",
	})
	c := &CRClient{dynamic: client, cfg: &config.Config{}}
	owner := &unstructured.Unstructured{}
	owner.SetName("web")
	owner.SetUID("uid-1")
	ctx := context.Background()
	app := sealedApp()

	get := func() (*unstructured.Unstructured, error) {
		return client.Resource(sealedSecretGVR).Namespace("web").Get(ctx, "web-env", metav1.GetOptions{})
	}

	if err := c.syncEnvSealedSecret(ctx, "web", app, owner); err != nil {
		t.Fatal(err)
	}
	obj, err := get()
	if err != nil {
		t.Fatal(err)
	}
	data, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "encryptedData")
	if len(data) != 1 || data["API_KEY"] != "AgSEALED" {
		t.Fatalf("encryptedData %+v", data)
	}
	rev, _, _ := unstructured.NestedString(obj.Object, "spec", "template", "metadata", "annotations", envSecretRevisionAnnotation)
	if rev != models.EnvSecretRevision(app.Configuration.EnvVars) {
		t.Fatalf("template revision %q", rev)
	}
	if refs := obj.GetOwnerReferences(); len(refs) != 1 || refs[0].UID != "uid-1" || refs[0].Kind != "KubeOperaApp" {
		t.Fatalf("owner %+v", refs)
	}

	// A changed value updates it in place.
	app.Configuration.EnvVars[1].Sealed = "AgNEW"
	if err := c.syncEnvSealedSecret(ctx, "web", app, owner); err != nil {
		t.Fatal(err)
	}
	obj, _ = get()
	data, _, _ = unstructured.NestedStringMap(obj.Object, "spec", "encryptedData")
	if data["API_KEY"] != "AgNEW" {
		t.Fatalf("not updated: %+v", data)
	}

	// No sealed variables left: removed.
	app.Configuration.EnvVars = app.Configuration.EnvVars[:1]
	if err := c.syncEnvSealedSecret(ctx, "web", app, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := get(); err == nil {
		t.Fatal("SealedSecret kept after its last variable went")
	}
	// ...and with nothing there, nothing to do.
	if err := c.syncEnvSealedSecret(ctx, "web", app, owner); err != nil {
		t.Fatal(err)
	}
}
