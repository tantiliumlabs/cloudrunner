package tenants

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

func TestOwners(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-Api-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("namespace") {
		case "vcluster-acme":
			_, _ = w.Write([]byte(`{"namespace":"vcluster-acme","tenant_id":"t1"}`))
		case "kube-system":
			_, _ = w.Write([]byte(`{"namespace":"kube-system","platform":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	o := NewOwners(srv.URL, "k")
	ctx := context.Background()
	if got, err := o.TenantFor(ctx, "vcluster-acme"); err != nil || got != "t1" {
		t.Fatalf("tenant: %q %v", got, err)
	}
	if got, err := o.TenantFor(ctx, "vcluster-acme"); err != nil || got != "t1" || calls != 1 {
		t.Fatalf("cached: %q %v calls %d", got, err, calls)
	}
	if got, err := o.TenantFor(ctx, "kube-system"); err != nil || got != "" {
		t.Fatalf("platform: %q %v", got, err)
	}
	if _, err := o.TenantFor(ctx, "vcluster-ghost"); !errors.Is(err, domain.ErrOwnerUnknown) {
		t.Fatalf("unknown: %v", err)
	}
	bad := NewOwners(srv.URL, "wrong")
	if _, err := bad.TenantFor(ctx, "vcluster-acme"); err == nil || errors.Is(err, domain.ErrOwnerUnknown) {
		t.Fatalf("auth failure must be a plain error: %v", err)
	}
}
