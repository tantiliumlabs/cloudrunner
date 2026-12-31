package conformance

import (
	"fmt"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/usecase"
)

func awsID(n int) string { return fmt.Sprintf("aws:///eu-north-1a/i-%d", n) }
func gkeID(n int) string { return fmt.Sprintf("gce://p/europe-west1-b/gke-shop-web-1a2b3c4d-%d", n) }
func aksID(n int) string {
	return fmt.Sprintf("azure:///subscriptions/S/resourceGroups/MC_shop/providers/Microsoft.Compute/virtualMachineScaleSets/aks-web-1-vmss/virtualMachines/%d", n)
}

const (
	aksStatus = "nodeGroups:\n- name: aks-%s-1-vmss\n"
	gkeStatus = "nodeGroups:\n- name: https://www.googleapis.com/compute/v1/projects/p/zones/europe-west1-b/instanceGroups/gke-shop-%s-1a2b3c4d-grp\n"
)

func TestEveryKindOfCluster(t *testing.T) {
	karp, group := entity.PoolKarpenter, entity.PoolNodeGroup
	karpLabels := map[string]string{"karpenter.sh/nodepool": "web"}
	eks := map[string]string{"eks.amazonaws.com/nodegroup": "web"}
	tks := map[string]string{"kubeopera.io/node-pool": "web"}
	aks := map[string]string{"kubernetes.azure.com/agentpool": "web", "kubernetes.azure.com/cluster": "MC_shop"}
	gke := map[string]string{"cloud.google.com/gke-nodepool": "web"}
	for _, c := range []struct {
		name         string
		s            spec
		method, hold string
	}{
		{"TKS with Karpenter", spec{distribution: "tks", cloud: "aws", version: "v1.33.2", kind: karp, labels: karpLabels, providerID: awsID, karpenter: true}, byPlaceholders, "disruption_budget"},
		{"TKS with Cluster Autoscaler", spec{distribution: "tks", cloud: "aws", version: "v1.33.2", kind: group, labels: tks, providerID: awsID, autoscaler: true, autoscaled: true}, byPlaceholders, "scale_down_disabled"},
		{"TKS without an autoscaler", spec{distribution: "tks", cloud: "aws", version: "v1.33.2", kind: group, labels: tks, providerID: awsID}, byGroupSize, "not_needed"},
		{"EKS with Karpenter", spec{distribution: "eks", cloud: "aws", version: "v1.33.2-eks-abc", kind: karp, labels: karpLabels, providerID: awsID, karpenter: true}, byPlaceholders, "disruption_budget"},
		{"EKS with Cluster Autoscaler", spec{distribution: "eks", cloud: "aws", version: "v1.33.2-eks-abc", kind: group, labels: eks, providerID: awsID, autoscaler: true, autoscaled: true}, byPlaceholders, "scale_down_disabled"},
		{"EKS without an autoscaler", spec{distribution: "eks", cloud: "aws", version: "v1.33.2-eks-abc", kind: group, labels: eks, providerID: awsID}, byGroupSize, "not_needed"},
		{"AKS with Karpenter", spec{distribution: "aks", cloud: "azure", version: "v1.33.2", kind: karp, providerID: aksID, karpenter: true,
			labels: map[string]string{"karpenter.sh/nodepool": "web", "kubernetes.azure.com/cluster": "MC_shop"}}, byPlaceholders, "disruption_budget"},
		{"AKS, autoscaled pool", spec{distribution: "aks", cloud: "azure", version: "v1.33.2", kind: group, labels: aks, providerID: aksID,
			autoscaler: true, status: fmt.Sprintf(aksStatus, "web"), autoscaled: true}, byPlaceholders, "scale_down_disabled"},
		{"AKS, fixed pool", spec{distribution: "aks", cloud: "azure", version: "v1.33.2", kind: group, labels: aks, providerID: aksID, noLimits: true}, byGroupSize, "not_needed"},
		{"AKS, fixed pool beside an autoscaled one", spec{distribution: "aks", cloud: "azure", version: "v1.33.2", kind: group, labels: aks, providerID: aksID,
			autoscaler: true, status: fmt.Sprintf(aksStatus, "other"), otherPool: true, noLimits: true}, byGroupSize, "not_needed"},
		{"AKS, a tenant's autoscaled pool", spec{distribution: "aks", cloud: "azure", version: "v1.33.2", kind: group, labels: aks, providerID: aksID,
			autoscaler: true, status: fmt.Sprintf(aksStatus, "web"), autoscaled: true, tenant: true}, byPlaceholders, "scale_down_disabled"},
		{"AKS, a tenant's fixed pool", spec{distribution: "aks", cloud: "azure", version: "v1.33.2", kind: group, labels: aks, providerID: aksID,
			autoscaler: true, status: fmt.Sprintf(aksStatus, "other"), tenant: true}, byNothing, ""},
		{"GKE, autoscaled pool", spec{distribution: "gke", cloud: "gcp", version: "v1.33.2-gke.100", kind: group, labels: gke, providerID: gkeID, autoscaled: true}, byPlaceholders, ""},
		{"GKE, fixed pool", spec{distribution: "gke", cloud: "gcp", version: "v1.33.2-gke.100", kind: group, labels: gke, providerID: gkeID, noLimits: true}, byGroupSize, "not_needed"},
		{"GKE, a tenant's autoscaled pool", spec{distribution: "gke", cloud: "gcp", version: "v1.33.2-gke.100", kind: group, labels: gke, providerID: gkeID,
			autoscaler: true, status: fmt.Sprintf(gkeStatus, "web"), autoscaled: true, tenant: true}, byPlaceholders, ""},
		{"GKE, a tenant's fixed pool", spec{distribution: "gke", cloud: "gcp", version: "v1.33.2-gke.100", kind: group, labels: gke, providerID: gkeID,
			autoscaler: true, status: fmt.Sprintf(gkeStatus, "other"), tenant: true}, byNothing, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.s.pool = "web"
			e := newEngine(t, c.s)
			run(t, &target{
				url: serve(t, e), token: token(t), cluster: "c1", kind: c.s.kind, pool: "web", tenant: c.s.tenant,
				distribution: c.s.distribution, method: c.method, hold: c.hold,
				step:    func() { e.step(); time.Sleep(time.Millisecond) },
				timeout: 10 * time.Second, noCapacity: e.noCapacity,
			})
		})
	}
}

const secret = "conformance-secret-conformance-secret"

func token(t *testing.T) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "plimsoll", "email": "plimsoll@system.internal", "user_type": "service", "role": "service",
		"exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// serve runs the real HTTP API and use cases over the fake cluster.
func serve(t *testing.T, e *engine) string {
	t.Helper()
	c := &clusters.Cluster{Kube: e.kube, Karpenter: e.kc,
		Info: clusters.Info{ID: "c1", Name: "shop", Provider: e.s.cloud, IsTKS: e.s.distribution == entity.DistributionTKS}}
	if e.s.tenant {
		c.TenantID = "acme"
	}
	groups := usecase.NewNodeGroupService([]port.NodeGroupProvider{e}, 10, nil, zap.NewNop())
	settings := usecase.DefaultDrainSettings()
	settings.PollEvery = time.Millisecond
	h := handler.NewHandler(nil, nil, nil, zap.NewNop()).WithNodeManagement(&handler.NodeManagement{
		Clusters: clusters.NewStatic(c), Groups: groups, Drains: usecase.NewDrainService(settings, groups, nil, zap.NewNop()),
	})
	r := chi.NewRouter()
	h.RegisterRoutes(r, middleware.NewJWTAuth(secret))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestRealCluster runs the same checks on a real pool. It buys a node or
// more and removes it again, so use a small pool made for testing. See
// nodes-manager/README.md.
func TestRealCluster(t *testing.T) {
	url := os.Getenv("CONFORMANCE_URL")
	if url == "" {
		t.Skip("CONFORMANCE_URL is not set")
	}
	need := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			t.Fatalf("%s is not set", k)
		}
		return v
	}
	tg := &target{url: url, token: need("CONFORMANCE_TOKEN"), cluster: need("CONFORMANCE_CLUSTER"),
		kind: need("CONFORMANCE_KIND"), pool: need("CONFORMANCE_POOL"), tenant: os.Getenv("CONFORMANCE_TENANT") == "true",
		distribution: need("CONFORMANCE_DISTRIBUTION"), method: need("CONFORMANCE_METHOD"), hold: os.Getenv("CONFORMANCE_HOLD"),
		step: func() { time.Sleep(15 * time.Second) }, timeout: 25 * time.Minute}
	s, p := tg.snapshot(t)
	tg.checkCapabilities(t, s, p)
	if os.Getenv("CONFORMANCE_CHANGE_NODES") != "true" {
		t.Skip("CONFORMANCE_CHANGE_NODES isn't true: only the capabilities were checked")
	}
	if p.Nodes > 5 {
		t.Fatalf("%s has %d nodes; this test can add as many again, so use a pool of 5 or fewer", tg, p.Nodes)
	}
	run(t, tg)
}
