package agents

import (
	"regexp"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

func TestEveryAgentHasAKnownTier(t *testing.T) {
	for _, cfg := range append(RunAgents(), Chat().AgentConfig) {
		if _, ok := llm.DefaultTiers[cfg.Tier]; !ok {
			t.Errorf("agent %q has tier %q, which has no model", cfg.ID, cfg.Tier)
		}
	}
}

// Dated snapshot suffixes were the cause of the invalid
// "claude-sonnet-4-6-20250514" ID; current model IDs are undated.
func TestDefaultModelsHaveNoDateSuffix(t *testing.T) {
	dated := regexp.MustCompile(`-\d{8}$`)
	for tier, refs := range llm.DefaultTiers {
		for _, ref := range refs {
			if dated.MatchString(ref) {
				t.Errorf("tier %q default model %q is date-suffixed", tier, ref)
			}
		}
	}
}

func TestLegacyModelEnvFeedsTheGateway(t *testing.T) {
	t.Setenv("AGENT_MODEL_STANDARD", "my-sonnet")
	c := llm.ConfigFromEnv(func(string) string { return "" }, LegacyModelEnv())
	r, err := llm.NewRouterFromConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Candidates(&llm.Request{Tier: TierStandard}); len(got) != 1 || got[0] != "anthropic/my-sonnet" {
		t.Fatalf("got %v", got)
	}
}
