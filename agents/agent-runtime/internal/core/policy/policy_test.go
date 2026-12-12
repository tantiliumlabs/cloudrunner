package policy

import (
	"strings"
	"testing"
)

// agentAutonomy stands in for the agents' agent.yaml files.
var agentAutonomy = map[string]string{"sre-orchestrator": "propose", "incident-responder": "propose", "cost-optimizer": "observe"}

func noAliases(string) (string, bool) { return "", false }

func TestDefaultPolicy(t *testing.T) {
	p := Default().WithAgents(agentAutonomy, noAliases)
	if p.ApprovalTTL().Hours() != 24 {
		t.Fatalf("ttl %v", p.ApprovalTTL())
	}
	cases := []struct {
		name string
		in   Input
		want Decision
	}{
		{"read allowed", Input{Agent: "cost-optimizer", Tool: "get_cluster_cost", Effect: EffectReadOnly}, Allow},
		{"observe agent cannot change", Input{Agent: "cost-optimizer", Tool: "drain_node_action", Effect: EffectWrite, Trigger: "manual"}, Deny},
		{"sre drain needs approval", Input{Agent: "sre-orchestrator", Tool: "drain_node_action", Effect: EffectWrite, Trigger: "manual", Args: map[string]any{"node_name": "n1"}}, RequireApproval},
		{"auto run drain needs approval", Input{Agent: "sre-orchestrator", Tool: "drain_node_action", Effect: EffectWrite, Trigger: "auto"}, RequireApproval},
		{"system namespace denied", Input{Agent: "incident-responder", Tool: "rollback_deployment", Effect: EffectWrite, Trigger: "manual", Args: map[string]any{"namespace": "kube-system"}}, Deny},
		{"unknown agent falls back to observe", Input{Agent: "new_agent", Tool: "x", Effect: EffectWrite}, Deny},
	}
	for _, c := range cases {
		if got := p.Evaluate(c.in); got.Decision != c.want {
			t.Errorf("%s: got %+v want %s", c.name, got, c.want)
		}
	}
}

func TestInvariantsBeatTheDocument(t *testing.T) {
	p, err := Parse([]byte(`{"version":1,"autonomy":{"default":"act","careful":"propose"},
		"rules":[{"name":"yolo","decision":"allow"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	write := Input{Agent: "any", Tool: "drain_node_action", Effect: EffectWrite, Trigger: "manual"}
	if got := p.Evaluate(write); got.Decision != Allow || got.Rule != "yolo" {
		t.Fatalf("act + allow rule + manual should allow: %+v", got)
	}
	auto := write
	auto.Trigger = "auto"
	if got := p.Evaluate(auto); got.Decision != RequireApproval || !strings.Contains(got.Reason, "automatic") {
		t.Fatalf("automatic run must need approval: %+v", got)
	}
	careful := write
	careful.Agent = "careful"
	if got := p.Evaluate(careful); got.Decision != RequireApproval {
		t.Fatalf("propose must cap allow: %+v", got)
	}
}

func TestRuleMatching(t *testing.T) {
	p, err := Parse([]byte(`{"version":1,"autonomy":{"default":"act"},"rules":[
		{"name":"tenant-rollback-ok","tools":["rollback_deployment"],"scope":"tenant","trigger":"manual","decision":"allow"},
		{"name":"no-reads-of-secrets","tools":["get_secrets"],"decision":"deny","reason":"never"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	tenant := Input{Agent: "a", Tool: "rollback_deployment", Effect: EffectWrite, Trigger: "manual", Scope: "tenant"}
	if p.Evaluate(tenant).Decision != Allow {
		t.Fatal("tenant rollback rule should allow")
	}
	platform := tenant
	platform.Scope = "platform"
	if got := p.Evaluate(platform); got.Decision != RequireApproval || got.Rule != "" {
		t.Fatalf("no rule matched, so approval: %+v", got)
	}
	if got := p.Evaluate(Input{Tool: "get_secrets", Effect: EffectReadOnly}); got.Decision != Deny {
		t.Fatalf("rules can deny reads: %+v", got)
	}
}

func TestParseRejectsBadDocuments(t *testing.T) {
	for _, doc := range []string{
		`{"version":2}`,
		`{"version":1,"autonomy":{"x":"yolo"}}`,
		`{"version":1,"rules":[{"decision":"maybe"}]}`,
		`{"version":1,"rules":[{"decision":"allow","trigger":"sometimes"}]}`,
		`{"version":1,"approval_ttl":"30d"}`,
		`{"version":1,"unknown":true}`,
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("accepted %s", doc)
		}
	}
}

// The policy document overrides agent.yaml, and an earlier ID in it still
// applies to the agent.
func TestWithAgents(t *testing.T) {
	p, err := Parse([]byte(`{"version":1,"autonomy":{"default":"observe","sre_orchestrator":"observe"},"rules":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	old := func(id string) (string, bool) {
		if id == "sre_orchestrator" {
			return "sre-orchestrator", true
		}
		return "", false
	}
	p = p.WithAgents(agentAutonomy, old)
	if got := p.AutonomyFor("sre-orchestrator"); got != Observe {
		t.Errorf("policy file should win: %s", got)
	}
	if got := p.AutonomyFor("incident-responder"); got != Propose {
		t.Errorf("agent.yaml default: %s", got)
	}
	if got := p.AutonomyFor("someone-else"); got != Observe {
		t.Errorf("unknown agent: %s", got)
	}
}
