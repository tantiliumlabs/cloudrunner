package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
)

type fakeTenants struct {
	list []kubernetesadapter.TenantSummary
	err  error
}

func (f fakeTenants) ListAllTenants(context.Context) ([]kubernetesadapter.TenantSummary, error) {
	return f.list, f.err
}

func TestInternalVClusterList(t *testing.T) {
	get := func(l allTenantsLister) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h := NewInternalVClusterHandler(nil, zap.NewNop())
		h.tenants = l
		h.List(w, httptest.NewRequest(http.MethodGet, "/internal/v1/vclusters", nil))
		return w
	}
	w := get(fakeTenants{list: []kubernetesadapter.TenantSummary{
		{CloudSpaceID: "cs-1", Name: "prod", Phase: "Ready", Namespace: "vcluster-cs-1-prod", KubeconfigSecret: "hidden"},
		{CloudSpaceID: "cs-2", Name: "new", Phase: "Provisioning", Namespace: "vcluster-cs-2-new"},
	}})
	want := `{"data":[{"cloud_space_id":"cs-1","name":"prod","namespace":"vcluster-cs-1-prod"}]}`
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if w := get(fakeTenants{}); strings.TrimSpace(w.Body.String()) != `{"data":[]}` {
		t.Fatalf("no tenants: %s", w.Body)
	}
	if w := get(fakeTenants{err: errors.New("boom")}); w.Code != http.StatusInternalServerError {
		t.Fatalf("error: %d", w.Code)
	}
	if w := get(nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no cluster: %d", w.Code)
	}
}
