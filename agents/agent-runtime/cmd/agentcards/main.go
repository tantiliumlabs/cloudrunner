// Command agentcards prints every agent's definition as JSON: the same
// entries agent-runtime publishes to the Agent Registry, without prompts.
// The docs' agent tables are built from its output:
//
//	go -C agent-runtime run ./cmd/agentcards > ../kubeopera-docs/src/data/agents.json
package main

import (
	"encoding/json"
	"fmt"
	"os"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
)

func main() {
	defs, err := agentdefs.All()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	type entry struct {
		*agentdefs.Definition
		Identity  string `json:"identity"`
		Scenarios int    `json:"eval_scenarios"`
	}
	out := make([]entry, 0, len(defs))
	for _, d := range defs {
		out = append(out, entry{Definition: d, Identity: d.SPIFFEID(), Scenarios: len(d.Scenarios)})
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{"agents": out}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
