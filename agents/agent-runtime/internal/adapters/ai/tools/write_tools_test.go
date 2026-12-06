package tools

import (
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// A typo in WriteTools would silently leave a write tool available, so
// every entry must name a tool that BuildAllTools actually produces.
func TestWriteToolsExistInCatalogue(t *testing.T) {
	all, err := BuildAllTools(&ServiceURLs{})
	if err != nil {
		t.Fatalf("build tools: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range all {
		names[tool.Spec().Name] = true
	}
	for name := range WriteTools {
		if !names[name] {
			t.Errorf("write tool %q is not in the catalogue", name)
		}
	}
}

func TestWriteToolsAreMarkedWithWriteEffect(t *testing.T) {
	all, err := BuildAllTools(&ServiceURLs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range all {
		if got, want := tool.Effect() == llm.EffectWrite, IsWriteTool(tool.Spec().Name); got != want {
			t.Errorf("%s: write effect %v, in WriteTools %v", tool.Spec().Name, got, want)
		}
	}
}
