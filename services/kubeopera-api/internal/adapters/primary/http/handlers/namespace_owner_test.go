package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type fakeAppFinder struct {
	apps []*models.App
	got  ports.AppFilter
}

func (f *fakeAppFinder) FindAll(_ context.Context, filter ports.AppFilter) ([]*models.App, int, error) {
	f.got = filter
	var out []*models.App
	for _, a := range f.apps {
		if a.TenantCRName == filter.TenantCRName {
			out = append(out, a)
		}
	}
	return out, len(out), nil
}

func TestNamespaceOwner(t *testing.T) {
	f := &fakeAppFinder{apps: []*models.App{{TenantCRName: "acme-prod", TenantID: "t1"}}}
	h := NewNamespaceOwnerHandler(f, zap.NewNop())
	get := func(ns string) (int, namespaceOwner) {
		w := httptest.NewRecorder()
		h.Get(w, httptest.NewRequest(http.MethodGet, "/internal/v1/namespace-owner?namespace="+ns, nil))
		var out namespaceOwner
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if code, out := get("vcluster-acme-prod"); code != http.StatusOK || out.TenantID != "t1" || out.Platform {
		t.Fatalf("tenant: %d %+v", code, out)
	}
	if f.got.TenantCRName != "acme-prod" {
		t.Fatalf("filter %+v", f.got)
	}
	if code, out := get("kubeopera-core"); code != http.StatusOK || !out.Platform || out.TenantID != "" {
		t.Fatalf("platform: %d %+v", code, out)
	}
	if code, _ := get("vcluster-ghost"); code != http.StatusNotFound {
		t.Fatalf("unknown vCluster: %d", code)
	}
	if code, _ := get(""); code != http.StatusBadRequest {
		t.Fatalf("empty: %d", code)
	}
}
