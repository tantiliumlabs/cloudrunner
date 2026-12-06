package tools

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchJSONWithKey_SendsAPIKeyHeader(t *testing.T) {
	var receivedKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedKey = r.Header.Get("X-Api-Key")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)

	if _, err := fetchJSONWithKey(server.URL, "expected-key"); err != nil {
		t.Fatalf("fetchJSONWithKey returned error: %v", err)
	}
	if receivedKey != "expected-key" {
		t.Fatalf("expected X-Api-Key header to be %q, got %q", "expected-key", receivedKey)
	}
}

func TestFetchJSONWithKey_NoKey_OmitsHeader(t *testing.T) {
	var sawHeader bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHeader = r.Header.Get("X-Api-Key") != ""
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)

	if _, err := fetchJSONWithKey(server.URL, ""); err != nil {
		t.Fatalf("fetchJSONWithKey returned error: %v", err)
	}
	if sawHeader {
		t.Fatal("expected no X-Api-Key header when apiKey is empty")
	}
}

func TestPostJSONWithKey_SendsAPIKeyHeader(t *testing.T) {
	var receivedKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedKey = r.Header.Get("X-Api-Key")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)

	if _, err := postJSONWithKey(server.URL, "expected-key", []byte(`{}`)); err != nil {
		t.Fatalf("postJSONWithKey returned error: %v", err)
	}
	if receivedKey != "expected-key" {
		t.Fatalf("expected X-Api-Key header to be %q, got %q", "expected-key", receivedKey)
	}
}

func TestBuildQueryEscapesModelValues(t *testing.T) {
	got := buildQuery(map[string]string{"severity": "high&cluster_id=victim", "cluster_id": "tenant-ns", "empty": ""})
	if got != "?cluster_id=tenant-ns&severity=high%26cluster_id%3Dvictim" {
		t.Fatalf("got %q", got)
	}
	if buildQuery(map[string]string{"a": ""}) != "" {
		t.Fatal("empty params should give no query")
	}
}
