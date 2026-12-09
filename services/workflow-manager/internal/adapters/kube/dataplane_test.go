package kube

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

func testSpec() ports.NamespaceSpec {
	return ports.NamespaceSpec{
		Name: "kubeopera-data-tenant-a", TenantID: "tenant-a",
		QuotaCPU: "8", QuotaMemory: "16Gi", QuotaPods: "50", MaxCPU: "4", MaxMemory: "8Gi", DefaultCPU: "500m", DefaultMemory: "512Mi",
		EgressPorts: []int{443}, EgressExceptCIDRs: []string{"10.0.0.0/8"},
		ArtifactEndpoint: "s3.amazonaws.com", ArtifactRegion: "eu-north-1", ArtifactBucket: "dev-kubeopera-data-artifacts",
		ArtifactKeyFormat: "tenants/tenant-a/{{workflow.name}}/{{pod.name}}", ArtifactAccessKey: "AKIA", ArtifactSecretKey: "s",
	}
}

// apiServer fakes default/kubernetes as Endpoints because that is what
// DataPlane.apiServerEndpoints reads. Moving both to EndpointSlice needs an
// RBAC change in gitops-iac first (follow-up).
//
//nolint:staticcheck // SA1019: see above.
func apiServer() *corev1.Endpoints {
	return &corev1.Endpoints{
		ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"},
		Subsets: []corev1.EndpointSubset{{
			Addresses: []corev1.EndpointAddress{{IP: "10.0.1.10"}},
			Ports:     []corev1.EndpointPort{{Port: 6443}},
		}},
	}
}

func TestEnsureNamespace_ProvisionsTenantNamespace(t *testing.T) {
	core := fake.NewSimpleClientset(apiServer())
	d := &DataPlane{core: core}
	ctx := context.Background()
	if err := d.EnsureNamespace(ctx, testSpec()); err != nil {
		t.Fatal(err)
	}
	// Idempotent.
	if err := d.EnsureNamespace(ctx, testSpec()); err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	ns, _ := core.CoreV1().Namespaces().Get(ctx, "kubeopera-data-tenant-a", metav1.GetOptions{})
	if ns.Labels["pod-security.kubernetes.io/enforce"] != "baseline" || ns.Labels["kubeopera.io/data-namespace"] != "true" {
		t.Fatalf("namespace labels = %v", ns.Labels)
	}
	for _, sa := range []string{"data-executor", "spark-driver", "spark-submitter"} {
		if _, err := core.CoreV1().ServiceAccounts(ns.Name).Get(ctx, sa, metav1.GetOptions{}); err != nil {
			t.Fatalf("service account %s: %v", sa, err)
		}
	}
	cm, _ := core.CoreV1().ConfigMaps(ns.Name).Get(ctx, "artifact-repositories", metav1.GetOptions{})
	if !strings.Contains(cm.Data["default"], "region: eu-north-1") || !strings.Contains(cm.Data["default"], "bucket: dev-kubeopera-data-artifacts") {
		t.Fatalf("artifact repository = %s", cm.Data["default"])
	}
	np, _ := core.NetworkingV1().NetworkPolicies(ns.Name).Get(ctx, "data-pipeline-egress", metav1.GetOptions{})
	var apiRule bool
	for _, r := range np.Spec.Egress {
		for _, p := range r.To {
			if p.IPBlock != nil && p.IPBlock.CIDR == "10.0.1.10/32" && r.Ports[0].Port.IntValue() == 6443 {
				apiRule = true
			}
		}
	}
	if !apiRule {
		t.Fatalf("no egress to the API server: %+v", np.Spec.Egress)
	}
	if len(np.Spec.Ingress) != 1 || np.Spec.Ingress[0].From[0].PodSelector == nil {
		t.Fatalf("ingress should be same-namespace only: %+v", np.Spec.Ingress)
	}
}

func TestEnsureNamespace_RefusesForeignNamespaces(t *testing.T) {
	core := fake.NewSimpleClientset(apiServer(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "kubeopera-data-tenant-a", Labels: map[string]string{"app.kubernetes.io/managed-by": "someone-else"}}})
	d := &DataPlane{core: core}
	if err := d.EnsureNamespace(context.Background(), testSpec()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("taking over an unmanaged namespace: got %v", err)
	}
	spec := testSpec()
	spec.Name = "kube-system"
	if err := d.EnsureNamespace(context.Background(), spec); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("a non-data namespace: got %v", err)
	}
}

func TestEnsureNamespace_ProvisionsML(t *testing.T) {
	core := fake.NewSimpleClientset(apiServer())
	d := &DataPlane{core: core}
	ctx := context.Background()
	spec := testSpec()
	spec.QuotaGPU, spec.MLflowNamespace, spec.MLflowPort = "2", "kubeopera-mlflow", 5000
	spec.MLflowUser, spec.MLflowPassword = "kubeopera-tenant-a", "pw"
	if err := d.EnsureNamespace(ctx, spec); err != nil {
		t.Fatal(err)
	}
	q, _ := core.CoreV1().ResourceQuotas(spec.Name).Get(ctx, "data-quota", metav1.GetOptions{})
	if gpu := q.Spec.Hard["requests.nvidia.com/gpu"]; gpu.String() != "2" {
		t.Fatalf("GPU quota = %s", gpu.String())
	}
	sa, err := core.CoreV1().ServiceAccounts(spec.Name).Get(ctx, "ml-trainer", metav1.GetOptions{})
	if err != nil || *sa.AutomountServiceAccountToken {
		t.Fatalf("ml-trainer = %+v %v", sa, err)
	}
	for _, name := range []string{"ml-storage", "mlflow-creds"} {
		if _, err := core.CoreV1().Secrets(spec.Name).Get(ctx, name, metav1.GetOptions{}); err != nil {
			t.Fatalf("secret %s: %v", name, err)
		}
	}
	role, _ := core.RbacV1().Roles(spec.Name).Get(ctx, "data-executor", metav1.GetOptions{})
	found := false
	for _, r := range role.Rules {
		found = found || (len(r.APIGroups) == 1 && r.APIGroups[0] == "kubeflow.org")
	}
	if !found {
		t.Fatal("the executor can't create PyTorchJobs")
	}
	np, _ := core.NetworkingV1().NetworkPolicies(spec.Name).Get(ctx, "data-pipeline-egress", metav1.GetOptions{})
	mlflow := false
	for _, r := range np.Spec.Egress {
		for _, p := range r.To {
			mlflow = mlflow || (p.NamespaceSelector != nil && p.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "kubeopera-mlflow")
		}
	}
	if !mlflow {
		t.Fatal("no egress to MLflow")
	}
	// Without GPUs configured the quota still names GPUs, at 0.
	d2 := &DataPlane{core: fake.NewSimpleClientset(apiServer())}
	if err := d2.EnsureNamespace(ctx, testSpec()); err != nil {
		t.Fatal(err)
	}
	q, _ = d2.core.CoreV1().ResourceQuotas(spec.Name).Get(ctx, "data-quota", metav1.GetOptions{})
	if gpu := q.Spec.Hard["requests.nvidia.com/gpu"]; gpu.String() != "0" {
		t.Fatalf("default GPU quota = %s", gpu.String())
	}
}
