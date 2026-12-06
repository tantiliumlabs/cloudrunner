package tenancy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestAllowedNamespaces_ReadyEnvironmentsOfOwnCloudspaces(t *testing.T) {
	var sawToken string
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawToken = r.Header.Get("Authorization")
		if r.URL.Path != "/api/v1/cloudspaces" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"space_id":"cs1"},{"space_id":"cs2"}]}`))
	}))
	defer auth.Close()
	calls := 0
	ko := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/api/v1/cloudspaces/cs1/vclusters":
			_, _ = w.Write([]byte(`[{"phase":"Ready","namespace":"vcluster-a"},{"phase":"Provisioning","namespace":"vcluster-b"}]`))
		case "/api/v1/cloudspaces/cs2/vclusters":
			_, _ = w.Write([]byte(`[{"phase":"Ready","namespace":"vcluster-c"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ko.Close()

	r := NewHTTPResolver(auth.URL, ko.URL)
	got, err := r.AllowedNamespaces(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"vcluster-a", "vcluster-c"}) {
		t.Fatalf("got %v", got)
	}
	if sawToken != "Bearer tok" {
		t.Fatalf("caller token not forwarded: %q", sawToken)
	}
	if _, err := r.AllowedNamespaces(context.Background(), "tok"); err != nil || calls != 2 {
		t.Fatalf("expected a cached second call, kubeopera-api calls=%d err=%v", calls, err)
	}
}

func TestAllowedNamespaces_FailsClosed(t *testing.T) {
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"space_id":"cs1"}]}`))
	}))
	defer auth.Close()
	ko := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer ko.Close()

	got, err := NewHTTPResolver(auth.URL, ko.URL).AllowedNamespaces(context.Background(), "tok")
	if err == nil || got != nil {
		t.Fatalf("expected an error and no namespaces, got %v, %v", got, err)
	}
}
