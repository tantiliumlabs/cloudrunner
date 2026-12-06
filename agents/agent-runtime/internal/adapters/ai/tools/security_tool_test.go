package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The security tool must call security-api as the person asking, so a
// tenant is scoped to their own namespace, never with a platform-wide key.
func TestSecurityPostureToolCallsAsTheCaller(t *testing.T) {
	var auth, apiKey, cluster, namespace string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, apiKey = r.Header.Get("Authorization"), r.Header.Get("X-API-Key")
		cluster, namespace = r.URL.Query().Get("clusterId"), r.URL.Query().Get("namespace")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	tool, err := NewSecurityPostureTool(&ServiceURLs{SecurityAPI: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithCallerAuth(context.Background(), "Bearer tenant-token")
	out := tool.Call(ctx, json.RawMessage(`{"namespace":"vcluster-mine"}`))
	if out.IsError {
		t.Fatalf("tool failed: %+v", out)
	}
	if auth != "Bearer tenant-token" || apiKey != "" {
		t.Fatalf("expected the caller's token and no key, got auth=%q key=%q", auth, apiKey)
	}
	if cluster != "default" || namespace != "vcluster-mine" {
		t.Fatalf("unexpected query clusterId=%q namespace=%q", cluster, namespace)
	}
}
