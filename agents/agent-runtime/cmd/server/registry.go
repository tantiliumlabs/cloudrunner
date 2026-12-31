package main

import (
	"context"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"time"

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
	defer silenceLogs()()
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

// silenceLogs discards all logging until the returned function runs. Putting
// the previous slog default back is not enough: slog.SetDefault also points
// the log package's output at the new handler, and restoring the built-in
// default does not undo that, so every later line went to io.Discard.
func silenceLogs() (restore func()) {
	prev, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return func() {
		slog.SetDefault(prev)
		log.SetOutput(out)
		log.SetFlags(flags)
	}
}

// publishToRegistry sends this release's agents, tool catalogue and model
// tiers to the Agent Registry in the background. AGENT_REGISTRY_URL unset
// means no registry (local runs).
func publishToRegistry(ctx context.Context, results map[string]registry.EvalSummary, gw *llm.Gateway, prices usage.Prices, builtin []llm.Tool) {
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

	tokenFile := strings.TrimSpace(os.Getenv("AGENT_REGISTRY_TOKEN_FILE"))
	if tokenFile == "" {
		tokenFile = "/var/run/secrets/tokens/agent-registry/token"
	}
	go func() {
		cat.Models = modelEntries(gatewayAliases(ctx, gw), prices)
		registry.New(base, tokenFile).Run(ctx, cat)
	}()
}

// gatewayAliases asks llm-gateway which models serve each tier, trying for
// about a minute (both may be starting together). Nil if it never answers.
func gatewayAliases(ctx context.Context, gw *llm.Gateway) []llm.Alias {
	for attempt := 0; attempt < 6; attempt++ {
		actx, cancel := context.WithTimeout(ctx, 5*time.Second)
		aliases, err := gw.Aliases(actx)
		cancel()
		if err == nil {
			return aliases
		}
		slog.Warn("list llm-gateway models", "attempt", attempt+1, "err", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(10 * time.Second):
		}
	}
	return nil
}

// modelEntries lists each model the tiers route to, in tier order, from the
// gateway's aliases.
func modelEntries(aliases []llm.Alias, prices usage.Prices) []registry.Model {
	byName := map[string][]string{}
	for _, a := range aliases {
		byName[a.Name] = a.Models
	}
	var out []registry.Model
	index := map[string]int{}
	for _, t := range []llm.Tier{llm.TierFast, llm.TierStandard, llm.TierDeep} {
		for _, ref := range byName[string(t)] {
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
