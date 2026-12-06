package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
)

func karpenterPool(name string, labels map[string]interface{}) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "karpenter.sh/v1", "kind": "NodePool",
		"metadata": map[string]interface{}{"name": name, "labels": labels},
		"spec": map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{
			"nodeClassRef": map[string]interface{}{"group": "karpenter.k8s.aws", "kind": "EC2NodeClass", "name": "default"},
		}}},
	}}
}

// karpenterServer: a host cluster with Karpenter installed and two pools,
// "web" applied by Flux and "scratch" made by hand.
func karpenterServer(t *testing.T) http.Handler {
	t.Helper()
	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}}
	disc.Resources = []*metav1.APIResourceList{
		{GroupVersion: "karpenter.sh/v1", APIResources: []metav1.APIResource{
			{Name: "nodepools", Kind: "NodePool"}, {Name: "nodeclaims", Kind: "NodeClaim"},
		}},
		{GroupVersion: "karpenter.k8s.aws/v1", APIResources: []metav1.APIResource{{Name: "ec2nodeclasses", Kind: "EC2NodeClass"}}},
	}
	dyn := fakedynamic.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "karpenter.sh", Version: "v1", Resource: "nodepools"}:           "NodePoolList",
		{Group: "karpenter.sh", Version: "v1", Resource: "nodeclaims"}:          "NodeClaimList",
		{Group: "karpenter.k8s.aws", Version: "v1", Resource: "ec2nodeclasses"}: "EC2NodeClassList",
	},
		karpenterPool("web", map[string]interface{}{"kustomize.toolkit.fluxcd.io/name": "karpenter"}),
		karpenterPool("scratch", nil),
	)
	reg := clusters.NewStatic(&clusters.Cluster{
		Info:      clusters.Info{ID: "c1", Name: "dev", Provider: "aws", IsHost: true},
		Karpenter: karpenter.NewClientFrom(dyn, disc),
	})
	h := NewHandler(nil, nil, nil, zap.NewNop()).WithNodeManagement(&NodeManagement{Clusters: reg})
	r := chi.NewRouter()
	h.RegisterRoutes(r, authMiddleware.NewJWTAuth(secret))
	return r
}

func doBody(t *testing.T, srv http.Handler, method, path, userType, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token(t, userType))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	return w
}

func TestKarpenterRoutesAreSuperAdminOnly(t *testing.T) {
	srv := karpenterServer(t)
	for _, ut := range []string{"customer", "admin"} {
		if w := do(t, srv, http.MethodGet, "/api/v1/karpenter/clusters/c1/nodepools", ut); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", ut, w.Code)
		}
	}
	w := do(t, srv, http.MethodGet, "/api/v1/karpenter/clusters/host/nodepools", "super_admin")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"web"`) || !strings.Contains(w.Body.String(), `"managed_by":"flux"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
}

func TestKarpenterRefusesToEditGitOwnedPools(t *testing.T) {
	srv := karpenterServer(t)
	body := `{"node_class_ref":{"group":"karpenter.k8s.aws","kind":"EC2NodeClass","name":"default"},"requirements":[{"key":"karpenter.sh/capacity-type","operator":"In","values":["spot"]}]}`

	w := doBody(t, srv, http.MethodPut, "/api/v1/karpenter/clusters/c1/nodepools/web", "super_admin", body)
	if w.Code != http.StatusConflict {
		t.Fatalf("update Flux-owned pool: %d %s, want 409", w.Code, w.Body.String())
	}
	var resp map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["managed_by"] != "flux" || !strings.Contains(resp["error"], "change it in Git") {
		t.Errorf("409 body = %v", resp)
	}
	if w := do(t, srv, http.MethodDelete, "/api/v1/karpenter/clusters/c1/nodepools/web", "super_admin"); w.Code != http.StatusConflict {
		t.Errorf("delete Flux-owned pool: %d, want 409", w.Code)
	}
	// A pool made by hand can still be removed here.
	if w := do(t, srv, http.MethodDelete, "/api/v1/karpenter/clusters/c1/nodepools/scratch", "super_admin"); w.Code != http.StatusNoContent {
		t.Errorf("delete hand-made pool: %d %s, want 204", w.Code, w.Body.String())
	}
}

func TestLegacyNodePoolRoutesReadTheHostCluster(t *testing.T) {
	srv := karpenterServer(t)
	w := do(t, srv, http.MethodGet, "/api/v1/nodepools", "admin")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"scratch"`) {
		t.Fatalf("legacy list: %d %s", w.Code, w.Body.String())
	}
	if w := do(t, srv, http.MethodGet, "/api/v1/nodepools", "customer"); w.Code != http.StatusForbidden {
		t.Errorf("customer legacy list: %d, want 403", w.Code)
	}
}
