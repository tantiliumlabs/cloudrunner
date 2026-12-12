package agents

import (
	"testing"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

// Every agent-core agent's agent.yaml must name real tools, with the access
// the tool really has.
func TestDefinitionsMatchTheToolCatalogue(t *testing.T) {
	catalogue, err := tools.BuildAllTools(&tools.ServiceURLs{})
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, tl := range catalogue {
		known[tl.Spec().Name] = true
	}
	defs, err := agentdefs.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		if d.Runtime != "agent-core" {
			continue
		}
		for _, g := range d.Tools {
			if !known[g.Name] {
				t.Errorf("%s: tool %s does not exist", d.ID, g.Name)
				continue
			}
			want := agentdefs.AccessRead
			if tools.IsWriteTool(g.Name) {
				want = agentdefs.AccessChange
			}
			if g.Access != want {
				t.Errorf("%s: tool %s has access %s, want %s", d.ID, g.Name, g.Access, want)
			}
		}
	}
}

// The code names some agents directly; each must be defined and take runs.
func TestNamedAgentsAreDefined(t *testing.T) {
	for _, a := range []domain.AgentType{
		domain.AgentTypeSRE, domain.AgentTypeSecurity, domain.AgentTypeCost, domain.AgentTypeIncident,
		domain.AgentTypeNodeOps, domain.AgentTypeLoadTestAnalyst, domain.AgentTypeAppAdvisor,
	} {
		if _, ok := Config(a); !ok {
			t.Errorf("%s is not a defined run agent", a)
		}
	}
	if Chat().ID != ChatAgentID {
		t.Errorf("chat agent is %q", Chat().ID)
	}
}

// Runs stored and requests sent before agent.yaml used the old IDs.
func TestEarlierIDsStillResolve(t *testing.T) {
	for old, id := range map[string]domain.AgentType{
		"sre_orchestrator": domain.AgentTypeSRE, "security_auditor": domain.AgentTypeSecurity,
		"cost_optimizer": domain.AgentTypeCost, "incident_responder": domain.AgentTypeIncident,
		"node_ops": domain.AgentTypeNodeOps, "load_test_analyst": domain.AgentTypeLoadTestAnalyst,
		"app_advisor": domain.AgentTypeAppAdvisor,
	} {
		if got, ok := Canonical(old); !ok || got != id {
			t.Errorf("Canonical(%q) = %q, %v; want %q", old, got, ok, id)
		}
	}
	if _, ok := Canonical("support-assistant"); ok {
		t.Error("support-assistant runs in the web app, not here")
	}
	if _, ok := Canonical("platform-assistant"); ok {
		t.Error("platform-assistant is a chat, not a run agent")
	}
}
