package kube

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

func servingSpec() ports.ServingNamespaceSpec {
	return ports.ServingNamespaceSpec{Name: "kubeopera-serve-tenant-a", TenantID: "tenant-a", QuotaCPU: "8", QuotaMemory: "16Gi",
		StorageAccessKey: "AKIA", StorageSecretKey: "s", StorageRegion: "eu-north-1",
		IngressNamespaces: []string{"knative-serving", "kourier-system"}}
}

func TestServing_EnsureNamespace(t *testing.T) {
	core := fake.NewSimpleClientset()
	p := &ServingPlane{core: core}
	ctx := context.Background()
	for i := 0; i < 2; i++ { // idempotent
		if err := p.EnsureServingNamespace(ctx, servingSpec()); err != nil {
			t.Fatal(err)
		}
	}
	ns, _ := core.CoreV1().Namespaces().Get(ctx, "kubeopera-serve-tenant-a", metav1.GetOptions{})
	if ns.Labels[LabelServeNamespace] != "true" || ns.Labels["pod-security.kubernetes.io/enforce"] != "baseline" {
		t.Fatalf("labels = %v", ns.Labels)
	}
	q, _ := core.CoreV1().ResourceQuotas(ns.Name).Get(ctx, servingQuotaName, metav1.GetOptions{})
	if gpu := q.Spec.Hard["requests.nvidia.com/gpu"]; gpu.String() != "0" {
		t.Fatalf("GPU quota = %s (absent would mean unlimited)", gpu.String())
	}
	sa, _ := core.CoreV1().ServiceAccounts(ns.Name).Get(ctx, ModelServingSA, metav1.GetOptions{})
	if len(sa.Secrets) != 1 || sa.Secrets[0].Name != modelStorageSecret || *sa.AutomountServiceAccountToken {
		t.Fatalf("service account = %+v", sa)
	}
	sec, _ := core.CoreV1().Secrets(ns.Name).Get(ctx, modelStorageSecret, metav1.GetOptions{})
	if sec.Annotations["serving.kserve.io/s3-region"] != "eu-north-1" {
		t.Fatalf("storage secret annotations = %v", sec.Annotations)
	}
	np, _ := core.NetworkingV1().NetworkPolicies(ns.Name).Get(ctx, servingPolicyName, metav1.GetOptions{})
	from := np.Spec.Ingress[0].From
	if len(from) != 3 || from[1].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "knative-serving" {
		t.Fatalf("ingress peers = %+v", from)
	}
	for _, rule := range np.Spec.Egress {
		for _, peer := range rule.To {
			if peer.IPBlock != nil && len(peer.IPBlock.Except) == 0 {
				t.Fatal("egress to private ranges allowed")
			}
		}
	}
}

func TestServing_RefusesOtherNamespaces(t *testing.T) {
	p := &ServingPlane{core: fake.NewSimpleClientset()}
	spec := servingSpec()
	spec.Name = "kubeopera-core"
	if err := p.EnsureServingNamespace(context.Background(), spec); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("err = %v", err)
	}
	if err := p.EnsureEndpoint(context.Background(), ports.Endpoint{Namespace: "kubeopera-data-tenant-a"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("endpoint in a data namespace: %v", err)
	}
}

func TestServing_Endpoint(t *testing.T) {
	core := fake.NewSimpleClientset()
	p := &ServingPlane{core: core}
	ctx := context.Background()
	e := ports.Endpoint{Namespace: "kubeopera-serve-tenant-a", Name: "fraud", Host: "fraud.tenant-a.models.example.com",
		UpstreamHost: "fraud-predictor.kubeopera-serve-tenant-a.svc.cluster.local",
		Gateway:      "kourier-internal.kourier-system.svc.cluster.local:80", TLSSecret: "fraud-tls", AuthURL: "http://wm:8120/internal/v1/inference-auth"}
	if err := p.EnsureEndpoint(ctx, e); err != nil {
		t.Fatal(err)
	}
	svc, _ := core.CoreV1().Services(e.Namespace).Get(ctx, "fraud-gateway", metav1.GetOptions{})
	if svc.Spec.ExternalName != "kourier-internal.kourier-system.svc.cluster.local" {
		t.Fatalf("gateway service = %+v", svc.Spec)
	}
	ing, _ := core.NetworkingV1().Ingresses(e.Namespace).Get(ctx, "fraud", metav1.GetOptions{})
	if ing.Annotations["nginx.ingress.kubernetes.io/auth-url"] != e.AuthURL || ing.Annotations["nginx.ingress.kubernetes.io/upstream-vhost"] != e.UpstreamHost {
		t.Fatalf("ingress annotations = %v", ing.Annotations)
	}
	if ing.Spec.Rules[0].Host != e.Host || ing.Spec.TLS[0].SecretName != "fraud-tls" {
		t.Fatalf("ingress = %+v", ing.Spec)
	}
}
