package tenants

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// kubeopera-api answers GET /cloudspaces/{id}/vclusters with a bare JSON
// array (render.JSON of []TenantSummary); auth-service wraps cloudspaces
// in {"data": [...]}. Both shapes as captured on dev, 8-Dec-2026.
func TestAllowedNamespacesWithRealResponseShapes(t *testing.T) {
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tenant" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"space_id":"cs1","space_name":"octagon-bank"}]}`))
	}))
	defer auth.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/cloudspaces/cs1/vclusters" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`[
			{"name":"sandbox","cr_name":"cs-1-sandbox","phase":"Ready","namespace":"vcluster-cs-1-sandbox"},
			{"name":"staging","phase":"Provisioning","namespace":"vcluster-cs-1-staging"}
		]`))
	}))
	defer api.Close()

	got, err := New(auth.URL, api.URL).AllowedNamespaces(context.Background(), "Bearer tenant")
	if err != nil {
		t.Fatal(err)
	}
	if !got["vcluster-cs-1-sandbox"] || len(got) != 1 {
		t.Fatalf("want only the Ready sandbox namespace, got %v", got)
	}
}

func TestDecodeVClusterListAcceptsWrappedList(t *testing.T) {
	list, err := decodeVClusterList([]byte(` {"data":[{"name":"a","phase":"Ready","namespace":"ns-a"}]}`))
	if err != nil || len(list) != 1 || list[0].Namespace != "ns-a" {
		t.Fatalf("got %v, %v", list, err)
	}
}
