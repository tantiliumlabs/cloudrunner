package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	svcauth "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/auth"
)

type seen struct {
	method, path, auth, key string
	body                    map[string]any
}

func recorder(t *testing.T) (*httptest.Server, func() []seen) {
	t.Helper()
	var mu sync.Mutex
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s := seen{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), key: r.Header.Get("X-Api-Key")}
		_ = json.Unmarshal(b, &s.body)
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []seen { mu.Lock(); defer mu.Unlock(); return append([]seen(nil), got...) }
}

// Drains go to nodes-manager (they used to go to action-agent-srv), with
// the confirmation and reason its drain insists on.
func TestDrainGoesToNodesManager(t *testing.T) {
	srv, got := recorder(t)
	urls := &ServiceURLs{NodesManager: srv.URL, tokenIssuer: svcauth.NewServiceTokenIssuer("s")}

	tool, err := NewDrainNodeTool(urls)
	if err != nil {
		t.Fatal(err)
	}
	if out := tool.Call(context.Background(), json.RawMessage(`{"node_name":"ip-10-0-1-5"}`)); out.IsError {
		t.Fatalf("drain failed: %+v", out)
	}
	plan, err := Planners(urls)["drain_node_action"](context.Background(), json.RawMessage(`{"node_name":"ip-10-0-1-5"}`))
	if err != nil || !strings.Contains(plan, "ip-10-0-1-5") {
		t.Fatalf("plan %q err %v", plan, err)
	}

	g := got()
	if len(g) != 2 {
		t.Fatalf("calls %+v", g)
	}
	if g[0].method != http.MethodPost || g[0].path != "/api/v1/clusters/host/nodes/ip-10-0-1-5/drain" {
		t.Errorf("drain call %+v", g[0])
	}
	if g[0].body["confirm_name"] != "ip-10-0-1-5" || len(g[0].body["reason"].(string)) < 3 {
		t.Errorf("drain body %+v", g[0].body)
	}
	if !strings.HasPrefix(g[0].auth, "Bearer ") {
		t.Errorf("drain sent no token")
	}
	if g[1].method != http.MethodGet || g[1].path != "/api/v1/clusters/host/nodes/ip-10-0-1-5/drain/preview" {
		t.Errorf("plan call %+v", g[1])
	}
}

// Deployment restarts go to kubeopera-api's internal route with the
// internal key; the plan is the same call with dry_run.
func TestRollbackGoesToKubeOperaAPI(t *testing.T) {
	srv, got := recorder(t)
	urls := &ServiceURLs{KubeOperaAPI: srv.URL, KubeOperaInternalKey: "k1"}

	tool, err := NewRollbackDeploymentTool(urls)
	if err != nil {
		t.Fatal(err)
	}
	in := json.RawMessage(`{"namespace":"shop","deployment_name":"web"}`)
	if out := tool.Call(context.Background(), in); out.IsError {
		t.Fatalf("rollback failed: %+v", out)
	}
	if _, err := Planners(urls)["rollback_deployment"](context.Background(), in); err != nil {
		t.Fatal(err)
	}

	g := got()
	if len(g) != 2 {
		t.Fatalf("calls %+v", g)
	}
	for i, wantDry := range []bool{false, true} {
		c := g[i]
		if c.path != "/internal/v1/deployments/restart" || c.key != "k1" || c.auth != "" {
			t.Errorf("call %d %+v", i, c)
		}
		if c.body["namespace"] != "shop" || c.body["deployment_name"] != "web" || c.body["dry_run"] != wantDry {
			t.Errorf("call %d body %+v", i, c.body)
		}
	}

	// Without the key nothing is sent.
	urls.KubeOperaInternalKey = ""
	if out := tool.Call(context.Background(), in); !out.IsError {
		t.Fatal("expected an error without KUBEOPERA_INTERNAL_API_KEY")
	}
	if len(got()) != 2 {
		t.Fatal("a call went out without the key")
	}
}

// The retired legacy-agent tools are gone from the catalogue.
func TestLegacyAgentToolsRetired(t *testing.T) {
	all, err := BuildAllTools(&ServiceURLs{})
	if err != nil {
		t.Fatal(err)
	}
	retired := map[string]bool{
		"get_agent_telemetry": true, "get_analysis_results": true, "get_action_log": true,
		"get_feedback_outcomes": true, "get_recommendations": true, "get_pending_approvals": true,
	}
	for _, tool := range all {
		if retired[tool.Spec().Name] {
			t.Errorf("%s is still in the catalogue", tool.Spec().Name)
		}
	}
}
