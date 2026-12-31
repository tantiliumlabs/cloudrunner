package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

func catalogue() []llm.Tool {
	echo := llm.NewRawTool("get_optimization_report", "Pod metrics", json.RawMessage(`{"type":"object","properties":{"namespace":{"type":"string"}}}`),
		func(ctx context.Context, in json.RawMessage) (string, error) {
			tok, _ := tools.CallerToken(ctx)
			return "input=" + string(in) + " caller=" + tok, nil
		})
	fail := llm.NewRawTool("get_cluster_cost", "Cost", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		return "", context.DeadlineExceeded
	})
	drain := llm.WithEffect(llm.NewRawTool("drain_node_action", "Drain", llm.EmptySchema, func(context.Context, json.RawMessage) (string, error) {
		return "drained", nil
	}), llm.EffectWrite)
	return []llm.Tool{echo, fail, drain}
}

// Serve the catalogue, attach to it as a client, and check names, effects,
// metadata, caller auth and errors survive the round trip; write tools are
// never served.
func TestServeAndConsumeCatalogue(t *testing.T) {
	srv := httptest.NewServer(Handler(NewServer("test", catalogue())))
	defer srv.Close()

	ctx := context.Background()
	r, err := Connect(ctx, ServerConfig{Name: "platform", URL: srv.URL, Token: "user-jwt"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	got, err := r.Tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]llm.Tool{}
	for _, tool := range got {
		byName[tool.Spec().Name] = tool
	}
	if len(got) != 2 || byName["platform__drain_node_action"] != nil {
		t.Fatalf("served tools: %v", keys(byName))
	}
	pods := byName["platform__get_optimization_report"]
	if pods == nil || pods.Effect() != llm.EffectReadOnly || !strings.HasPrefix(pods.Spec().Description, "[platform] ") {
		t.Fatalf("pods tool %+v", pods)
	}
	if !strings.Contains(string(pods.Spec().Schema), `"namespace"`) {
		t.Fatalf("schema lost: %s", pods.Spec().Schema)
	}
	out := pods.Call(ctx, json.RawMessage(`{"namespace":"web"}`))
	if out.IsError || out.Content != `input={"namespace":"web"} caller=user-jwt` {
		t.Fatalf("call: %+v", out)
	}
	if out := byName["platform__get_cluster_cost"].Call(ctx, nil); !out.IsError {
		t.Fatalf("error not propagated: %+v", out)
	}
}

func TestToolMetadata(t *testing.T) {
	m := mcpTool(catalogue()[0])
	if !m.Annotations.ReadOnlyHint || m.Meta[MetaScope] != "tenant" || m.Meta[MetaEffect] != "read_only" {
		t.Fatalf("meta %+v annotations %+v", m.Meta, m.Annotations)
	}
	if mcpTool(catalogue()[1]).Meta[MetaScope] != "platform" {
		t.Fatal("get_cluster_cost is platform-scoped")
	}
}

func TestParseServers(t *testing.T) {
	env := map[string]string{
		"MCP_SERVERS":          " k8s=http://mcp:8080/mcp , gh=https://gh.example/mcp",
		"MCP_SERVER_K8S_TOKEN": "secret",
	}
	cfgs, err := ParseServers(func(k string) string { return env[k] })
	if err != nil || len(cfgs) != 2 || cfgs[0] != (ServerConfig{Name: "k8s", URL: "http://mcp:8080/mcp", Token: "secret"}) || cfgs[1].Token != "" {
		t.Fatalf("cfgs %+v err %v", cfgs, err)
	}
	for _, bad := range []string{"K8S=http://x", "noequals", "k8s=", "a-b=http://x"} {
		if _, err := ParseServers(func(k string) string {
			if k == "MCP_SERVERS" {
				return bad
			}
			return ""
		}); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestLoadAllSkipsUnreachableServers(t *testing.T) {
	srv := httptest.NewServer(Handler(NewServer("test", catalogue())))
	defer srv.Close()
	got, remotes := LoadAll(context.Background(), []ServerConfig{{Name: "down", URL: "http://127.0.0.1:1/mcp"}, {Name: "up", URL: srv.URL}})
	defer func() {
		for _, r := range remotes {
			_ = r.Close()
		}
	}()
	if len(got) != 2 || len(remotes) != 1 {
		t.Fatalf("tools %d remotes %d", len(got), len(remotes))
	}
}

func keys(m map[string]llm.Tool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
