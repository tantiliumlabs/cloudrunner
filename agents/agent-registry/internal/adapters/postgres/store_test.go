package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/application"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
)

// Runs only with REGISTRY_TEST_DATABASE_URL set (make test-db; CI sets it).
func TestStore(t *testing.T) {
	dsn := os.Getenv("REGISTRY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("REGISTRY_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := Open(dsn)
	defer func() { _ = s.Close() }()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `TRUNCATE registry.agents, registry.agent_versions, registry.mcp_servers, registry.models`); err != nil {
		t.Fatal(err)
	}
	svc := application.New(s)
	d := domain.Definition{ID: "sre-orchestrator", Version: "1.0.0", Name: "SRE", Purpose: "p", Owner: "o", Kind: "llm-agent",
		Status: "draft", Runtime: "agent-core", Interface: "run", Scope: []string{"tenant"}, Autonomy: "propose",
		Tools: []domain.ToolGrant{{Name: "get_x", Access: "read"}}, Digest: "sha256:1"}
	if _, err := svc.PublishAgent(ctx, "p", d, "", domain.EvalSummary{Scenarios: 2, Passed: 2}); err != nil {
		t.Fatal(err)
	}
	d2 := d
	d2.Version, d2.Digest = "1.2.0", "sha256:2"
	if _, err := svc.PublishAgent(ctx, "p", d2, "", domain.EvalSummary{}); err != nil {
		t.Fatal(err)
	}
	d3 := d
	d3.Version, d3.Digest = "1.1.0", "sha256:3"
	if res, err := svc.PublishAgent(ctx, "p", d3, "", domain.EvalSummary{}); err != nil || res.Current {
		t.Fatalf("older version: %+v %v", res, err)
	}
	d.Digest = "sha256:changed"
	if _, err := svc.PublishAgent(ctx, "p", d, "", domain.EvalSummary{}); !errors.Is(err, domain.ErrVersionTaken) {
		t.Fatalf("changed definition: %v", err)
	}
	a, err := s.Agent(ctx, "sre-orchestrator")
	if err != nil || a.Definition.Version != "1.2.0" || len(a.Versions) != 3 || a.Versions[0] != "1.2.0" || a.Versions[2] != "1.0.0" {
		t.Fatalf("agent: %+v %v", a, err)
	}
	v, err := s.AgentVersion(ctx, "sre-orchestrator", "1.0.0")
	if err != nil || v.Eval.Score != 1 || v.Card.Version != "1.0.0" {
		t.Fatalf("version: %+v %v", v, err)
	}
	if _, err := s.Agent(ctx, "nobody"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}

	m := domain.MCPServer{Name: "platform-tools", Owner: "o", Tools: []domain.MCPTool{{Name: "get_x", Effect: "read"}}}
	if err := svc.PublishMCPServer(ctx, "p", m); err != nil {
		t.Fatal(err)
	}
	if err := svc.PublishModels(ctx, "p", []domain.ModelEntry{{Ref: "anthropic/x", Tiers: []string{"fast"}}}); err != nil {
		t.Fatal(err)
	}
	servers, _ := s.MCPServers(ctx)
	models, _ := s.Models(ctx)
	if len(servers) != 1 || len(models) != 1 || models[0].Model != "x" {
		t.Fatalf("servers %v models %v", servers, models)
	}
}
