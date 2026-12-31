package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
)

// headerLog records the identity headers of every request.
type headerLog struct {
	mu  sync.Mutex
	got []http.Header
}

func (h *headerLog) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.got = append(h.got, r.Header.Clone())
		h.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (h *headerLog) last() http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.got[len(h.got)-1]
}

// knowledgeLike serves one tool that filters by the tenant header and one
// that only claims tenant scope.
func knowledgeLike() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "k", Version: "1"}, nil)
	echo := func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "tenant=" + req.Extra.Header.Get(HeaderTenant)}}}, nil
	}
	schema := map[string]any{"type": "object"}
	s.AddTool(&mcp.Tool{Name: "search_docs", InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Meta: mcp.Meta{MetaScope: "tenant", MetaTenantFilter: HeaderTenant}}, echo)
	s.AddTool(&mcp.Tool{Name: "by_namespace", InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Meta: mcp.Meta{MetaScope: "tenant"}}, echo)
	s.AddTool(&mcp.Tool{Name: "writes", InputSchema: schema, Meta: mcp.Meta{MetaTenantFilter: HeaderTenant}}, echo)
	return s
}

func TestCallsCarryTheRunsIdentityAndRotatingToken(t *testing.T) {
	log := &headerLog{}
	srv := httptest.NewServer(log.wrap(Handler(knowledgeLike())))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("projected-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r, err := Connect(ctx, ServerConfig{Name: "knowledge", URL: srv.URL, TokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	// Connecting carries the token but no tenant: there is no run.
	if h := log.last(); h.Get("Authorization") != "Bearer projected-1" || h.Get(HeaderTenant) != "" {
		t.Fatalf("connect headers %v", h)
	}
	ts, err := r.Tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*remoteTool{}
	for _, tool := range ts {
		byName[tool.Spec().Name] = tool.(*remoteTool)
	}
	if !byName["knowledge__search_docs"].TenantScoped() {
		t.Fatal("search_docs filters by tenant header: should be tenant-scoped")
	}
	if byName["knowledge__by_namespace"].TenantScoped() {
		t.Fatal("scope=tenant alone must not make a remote tool tenant-safe")
	}
	if byName["knowledge__writes"].TenantScoped() {
		t.Fatal("a tool not marked read-only must not be tenant-scoped")
	}

	search := byName["knowledge__search_docs"]
	tenantCtx := usage.With(ctx, usage.Attribution{Kind: domain.UsageRun, TenantID: "t1", RunID: "run-1", AgentType: "incident-responder"})
	if out := search.Call(tenantCtx, nil); out.IsError || out.Content != "tenant=t1" {
		t.Fatalf("tenant call: %+v", out)
	}
	h := log.last()
	if h.Get(HeaderRun) != "run-1" || h.Get(HeaderAgent) != "incident-responder" {
		t.Fatalf("run headers %v", h)
	}
	platformCtx := usage.With(ctx, usage.Attribution{Kind: domain.UsageRun, RunID: "run-2"})
	if out := search.Call(platformCtx, nil); out.Content != "tenant="+PlatformTenant {
		t.Fatalf("platform call: %+v", out)
	}
	// No run or chat on the context: no tenant, so the server can refuse.
	if out := search.Call(ctx, nil); out.Content != "tenant=" {
		t.Fatalf("anonymous call: %+v", out)
	}
}

func TestParseServersTokenFile(t *testing.T) {
	env := map[string]string{
		"MCP_SERVERS":                    "knowledge=http://knowledge-service:8121/mcp",
		"MCP_SERVER_KNOWLEDGE_TOKEN_FILE": "/var/run/secrets/tokens/knowledge-service/token",
	}
	cfgs, err := ParseServers(func(k string) string { return env[k] })
	if err != nil || len(cfgs) != 1 || cfgs[0].TokenFile != "/var/run/secrets/tokens/knowledge-service/token" || cfgs[0].Token != "" {
		t.Fatalf("%+v %v", cfgs, err)
	}
}

func TestTokenFileIsRequiredWhenSet(t *testing.T) {
	ts := &tokenSource{file: filepath.Join(t.TempDir(), "missing")}
	if _, err := ts.get(); err == nil {
		t.Fatal("missing token file accepted")
	}
	if tok, err := (&tokenSource{fixed: "f", file: "/nope"}).get(); err != nil || tok != "f" {
		t.Fatalf("fixed token wins: %q %v", tok, err)
	}
}
