package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/app-controller/api/v1alpha1"
)

func envApp(ref, rev string) *v1alpha1.KubeOperaApp {
	return &v1alpha1.KubeOperaApp{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "web"},
		Spec:       v1alpha1.KubeOperaAppSpec{EnvSecret: v1alpha1.EnvSecretSpec{SecretRef: ref, Revision: rev}},
	}
}

func hostSecret(rev string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "web-env", Namespace: "web", Annotations: map[string]string{envSecretRevisionAnnotation: rev}},
		Data:       map[string][]byte{"API_KEY": []byte("s3cret")},
	}
}

func newFake(objs ...client.Object) client.Client {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func TestEnvSecretReadyWaitsForTheExpectedRevision(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		host  []client.Object
		app   *v1alpha1.KubeOperaApp
		ready bool
	}{
		{"no secret variables", nil, envApp("", ""), true},
		{"not unsealed yet", nil, envApp("web-env", "r2"), false},
		{"previous revision still", []client.Object{hostSecret("r1")}, envApp("web-env", "r2"), false},
		{"unsealed", []client.Object{hostSecret("r2")}, envApp("web-env", "r2"), true},
	}
	for _, c := range cases {
		r := &KubeOperaAppReconciler{Client: newFake(c.host...)}
		ready, err := r.envSecretReady(ctx, c.app)
		if err != nil || ready != c.ready {
			t.Errorf("%s: ready=%v err=%v, want %v", c.name, ready, err, c.ready)
		}
	}
}

func TestEnsureEnvSecretCopiesAndCleansUp(t *testing.T) {
	ctx := context.Background()
	r := &KubeOperaAppReconciler{Client: newFake(hostSecret("r2"))}
	tenant := newFake()
	key := types.NamespacedName{Name: "web-env", Namespace: "web"}

	if err := r.ensureEnvSecret(ctx, tenant, envApp("web-env", "r2"), "web"); err != nil {
		t.Fatal(err)
	}
	var got corev1.Secret
	if err := tenant.Get(ctx, key, &got); err != nil {
		t.Fatal(err)
	}
	if string(got.Data["API_KEY"]) != "s3cret" || got.Annotations[envSecretRevisionAnnotation] != "r2" || got.Labels[managedByLabel] != "kubeopera" {
		t.Fatalf("copied secret %+v", got)
	}

	// The app's last secret variable was removed: our copy goes.
	if err := r.ensureEnvSecret(ctx, tenant, envApp("", ""), "web"); err != nil {
		t.Fatal(err)
	}
	if err := tenant.Get(ctx, key, &got); !apierrors.IsNotFound(err) {
		t.Fatalf("copy not removed: %v", err)
	}

	// A tenant's own Secret that happens to share the name is left alone.
	own := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-env", Namespace: "web"}}
	tenant = newFake(own)
	if err := r.ensureEnvSecret(ctx, tenant, envApp("", ""), "web"); err != nil {
		t.Fatal(err)
	}
	if err := tenant.Get(ctx, key, &got); err != nil {
		t.Fatalf("tenant's own secret deleted: %v", err)
	}
}
