package agents

import (
	"time"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/policy"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// AgentConfig is what the runner needs from an agent's definition
// (agents/<id>/ in this module).
type AgentConfig struct {
	ID      string
	Version string
	// Tier selects the model through the gateway; never a model ID.
	Tier          Tier
	SystemPrompt  string
	MaxIterations int
	// Run limits from agent.yaml; 0 means not enforced.
	MaxTokens   int64
	MaxCostUSD  float64
	MaxDuration time.Duration
	Tools       []string
	MCPServers  []string
}

func configFrom(d *agentdefs.Definition) AgentConfig {
	return AgentConfig{
		ID:            d.ID,
		Version:       d.Version,
		Tier:          llm.Tier(d.Model.Tier),
		SystemPrompt:  d.Prompt,
		MaxIterations: d.Limits.MaxIterations,
		MaxTokens:     d.Limits.MaxTokens,
		MaxCostUSD:    d.Limits.MaxCostUSD,
		MaxDuration:   d.Limits.Duration(),
		Tools:         d.ToolNames(),
		MCPServers:    d.MCPServers,
	}
}

// Canonical maps an agent ID or one of its earlier IDs to the ID runs are
// stored under. It accepts only agents this runtime runs.
func Canonical(idOrAlias string) (domain.AgentType, bool) {
	d, ok := agentdefs.Lookup(idOrAlias)
	if !ok || d.Runtime != "agent-core" || d.Interface != "run" {
		return "", false
	}
	return domain.AgentType(d.ID), true
}

// Config returns the run agent's configuration.
func Config(t domain.AgentType) (AgentConfig, bool) {
	id, ok := Canonical(string(t))
	if !ok {
		return AgentConfig{}, false
	}
	d, _ := agentdefs.Lookup(string(id))
	return configFrom(d), true
}

// RunAgents lists the agents that take runs, by ID.
func RunAgents() []AgentConfig {
	var out []AgentConfig
	for _, d := range agentdefs.MustAll() {
		if d.Runtime == "agent-core" && d.Interface == "run" {
			out = append(out, configFrom(d))
		}
	}
	return out
}

// Policy applies each agent's autonomy from its agent.yaml to a policy
// document; the document wins where it names an agent itself.
func Policy(p *policy.Policy) *policy.Policy {
	return p.WithAgents(Autonomy(), func(id string) (string, bool) {
		d, ok := agentdefs.Lookup(id)
		if !ok {
			return "", false
		}
		return d.ID, true
	})
}

// Autonomy is each agent's autonomy from its agent.yaml, the default the
// policy applies unless the policy file sets that agent itself.
func Autonomy() map[string]string {
	out := map[string]string{}
	for _, d := range agentdefs.MustAll() {
		out[d.ID] = d.Autonomy
	}
	return out
}
