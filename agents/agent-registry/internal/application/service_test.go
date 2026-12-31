package application

import (
	"context"
	"errors"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/adapters/memory"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-registry/internal/domain"
)

func def(id, version, digest string, scope ...string) domain.Definition {
	if len(scope) == 0 {
		scope = []string{"tenant", "platform"}
	}
	return domain.Definition{ID: id, Version: version, Name: "N", Purpose: "P", Owner: "O", Kind: "llm-agent",
		Status: "draft", Runtime: "agent-core", Interface: "run", Scope: scope, Autonomy: "observe",
		Aliases: []string{"old_" + id}, Tools: []domain.ToolGrant{{Name: "get_x", Access: "read"}}, Digest: "sha256:" + digest}
}

func TestPublishIsImmutableAndIdempotent(t *testing.T) {
	ctx := context.Background()
	s := New(memory.New())
	res, err := s.PublishAgent(ctx, "ns/rt", def("a", "1.0.0", "aa"), "", domain.EvalSummary{Scenarios: 4, Passed: 3})
	if err != nil || !res.Created || !res.Current {
		t.Fatalf("first publish: %+v %v", res, err)
	}
	if res, err = s.PublishAgent(ctx, "ns/rt", def("a", "1.0.0", "aa"), "", domain.EvalSummary{}); err != nil || res.Created || !res.Current {
		t.Fatalf("same again: %+v %v", res, err)
	}
	if _, err = s.PublishAgent(ctx, "ns/rt", def("a", "1.0.0", "bb"), "", domain.EvalSummary{}); !errors.Is(err, domain.ErrVersionTaken) {
		t.Fatalf("changed under the same version: %v", err)
	}
	// An older version published later is kept but does not become current.
	if res, err = s.PublishAgent(ctx, "ns/rt", def("a", "1.1.0", "cc"), "", domain.EvalSummary{}); err != nil || !res.Current {
		t.Fatalf("1.1.0: %+v %v", res, err)
	}
	if res, err = s.PublishAgent(ctx, "ns/rt", def("a", "1.0.1", "dd"), "", domain.EvalSummary{}); err != nil || res.Current {
		t.Fatalf("1.0.1: %+v %v", res, err)
	}
	a, err := s.Agent(ctx, Viewer{Staff: true}, "a")
	if err != nil || a.Definition.Version != "1.1.0" || len(a.Versions) != 3 || a.Versions[0] != "1.1.0" {
		t.Fatalf("agent: %+v %v", a, err)
	}
	old, err := s.AgentVersion(ctx, Viewer{Staff: true}, "a", "1.0.0")
	if err != nil || old.Eval.Score != 0.75 || old.PublishedBy != "ns/rt" {
		t.Fatalf("1.0.0: %+v %v", old, err)
	}
}

func TestTenantsSeeOnlyTenantAgents(t *testing.T) {
	ctx := context.Background()
	s := New(memory.New())
	for _, d := range []domain.Definition{def("a", "1.0.0", "1"), def("b", "1.0.0", "2", "platform")} {
		if _, err := s.PublishAgent(ctx, "p", d, "", domain.EvalSummary{}); err != nil {
			t.Fatal(err)
		}
	}
	tenant, _ := s.Agents(ctx, Viewer{})
	staff, _ := s.Agents(ctx, Viewer{Staff: true})
	if len(tenant) != 1 || tenant[0].Definition.ID != "a" || len(staff) != 2 {
		t.Fatalf("tenant %d staff %d", len(tenant), len(staff))
	}
	if _, err := s.Agent(ctx, Viewer{}, "b"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("tenant reading a platform agent: %v", err)
	}
	if a, err := s.Agent(ctx, Viewer{}, "old_a"); err != nil || a.Definition.ID != "a" {
		t.Fatalf("alias: %v", err)
	}
}

func TestPublishValidates(t *testing.T) {
	ctx := context.Background()
	s := New(memory.New())
	bad := def("a", "1.0", "x")
	if _, err := s.PublishAgent(ctx, "p", bad, "", domain.EvalSummary{}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("bad version: %v", err)
	}
	if _, err := s.PublishAgent(ctx, "p", def("a", "1.0.0", "x"), "", domain.EvalSummary{Scenarios: 1, Passed: 2}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("bad eval: %v", err)
	}
	m := domain.MCPServer{Name: "platform-tools", Owner: "o", Tools: []domain.MCPTool{{Name: "t", Effect: "read"}}}
	if err := s.PublishMCPServer(ctx, "p1", m); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishMCPServer(ctx, "p2", m); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("another publisher took over a server: %v", err)
	}
	if err := s.PublishModels(ctx, "p1", []domain.ModelEntry{{Ref: "nomodel"}}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("bad model ref: %v", err)
	}
}
