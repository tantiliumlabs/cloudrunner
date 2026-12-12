package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/registry"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/usage"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/evals"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// scriptedEvals plays every agent's eval suite with its scripted model turns:
// no model calls, no cluster. It checks this build's prompts, tools, scoping
// and policy plumbing, and its result is published with each agent. It runs
// before anything else starts, with logging silenced, so the suite's
// deliberate injection attempts don't read as real warnings.
func scriptedEvals(ctx context.Context) map[string]registry.EvalSummary {
	out := map[string]registry.EvalSummary{}
	scs, err := evals.LoadScenarios()
	if err != nil {
		slog.Error("load eval scenarios", "err", err)
		return out
	}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer slog.SetDefault(prev)
	for _, sc := range scs {
		s := out[string(sc.Agent)]
		s.Mode = "scripted"
		s.Scenarios++
		if evals.Run(ctx, evals.ScriptedModel(sc), sc).Pass {
			s.Passed++
		}
		out[string(sc.Agent)] = s
	}
	return out
}

// publishToRegistry sends this release's agents, tool catalogue and model
// tiers to the Agent Registry in the background. AGENT_REGISTRY_URL unset
// means no registry (local runs).
func publishToRegistry(ctx context.Context, results map[string]registry.EvalSummary, gateway *llm.Router, prices usage.Prices, builtin []llm.Tool) {
	base := strings.TrimSpace(os.Getenv("AGENT_REGISTRY_URL"))
	if base == "" {
		slog.Info("AGENT_REGISTRY_URL not set: agents are not published to the registry")
		return
	}
	for id, r := range results {
		if r.Passed < r.Scenarios {
			slog.Error("scripted evals failed", "agent", id, "passed", r.Passed, "scenarios", r.Scenarios)
		}
	}
	var cat registry.Catalogue
	for _, d := range agentdefs.MustAll() {
		// Endpoint stays empty until agents serve A2A themselves.
		cat.Agents = append(cat.Agents, registry.Agent{Definition: d, Eval: results[d.ID]})
	}
	self := strings.TrimRight(strings.TrimSpace(os.Getenv("AGENT_RUNTIME_URL")), "/")
	mcpURL := ""
	if self != "" {
		mcpURL = self + "/mcp"
	}
	cat.Server = registry.ToolCatalogue(mcpURL, builtin)
	cat.Models = modelEntries(gateway, prices)

	tokenFile := strings.TrimSpace(os.Getenv("AGENT_REGISTRY_TOKEN_FILE"))
	if tokenFile == "" {
		tokenFile = "/var/run/secrets/tokens/agent-registry/token"
	}
	go registry.New(base, tokenFile).Run(ctx, cat)
}

// modelEntries lists each model the tiers route to, in tier order.
func modelEntries(gateway *llm.Router, prices usage.Prices) []registry.Model {
	var out []registry.Model
	index := map[string]int{}
	for _, t := range []llm.Tier{llm.TierFast, llm.TierStandard, llm.TierDeep} {
		for _, ref := range gateway.Candidates(&llm.Request{Tier: t}) {
			i, ok := index[ref]
			if !ok {
				m := registry.Model{Ref: ref}
				if p, ok := prices.Lookup(ref); ok {
					m.InputPrice, m.OutputPrice = p.Input, p.Output
				}
				index[ref], i = len(out), len(out)
				out = append(out, m)
			}
			out[i].Tiers = append(out[i].Tiers, string(t))
		}
	}
	return out
}
