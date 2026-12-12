package tenants

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDiscoverTargets(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/vclusters" || r.Header.Get("X-Api-Key") != "k" {
			t.Errorf("got %s, key %q", r.URL.Path, r.Header.Get("X-Api-Key"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"data":[{"cloud_space_id":"cs-1","name":"prod","namespace":"vcluster-cs-1-prod"},{"name":"no-namespace"}]}`))
	}))
	defer srv.Close()

	c := New(srv.URL+"/", "k")
	got, err := c.DiscoverTargets(context.Background())
	if err != nil || len(got) != 1 || got[0] != (TenantTarget{"cs-1", "prod", "vcluster-cs-1-prod"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	// An error, never an empty list: an empty list would drop every tenant.
	status = http.StatusUnauthorized
	if _, err := c.DiscoverTargets(context.Background()); err == nil {
		t.Fatal("want an error for a 401")
	}
	if New(srv.URL, "").Configured() || New("", "k").Configured() || !c.Configured() {
		t.Fatal("Configured")
	}
}
