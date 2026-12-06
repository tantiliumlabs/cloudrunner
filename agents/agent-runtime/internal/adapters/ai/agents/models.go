package agents

import (
	"os"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// Tier names the capability an agent needs instead of a specific model. The
// model gateway (internal/llm) maps each tier to an ordered list of models,
// from any provider, through configuration.
type Tier = llm.Tier

const (
	TierFast     = llm.TierFast     // cheap, quick: narrow read-only agents
	TierStandard = llm.TierStandard // default for multi-step investigation
	TierDeep     = llm.TierDeep     // reserved for the hardest analysis
)

// LegacyModelEnv reads the AG-0 settings AGENT_MODEL_FAST, AGENT_MODEL_STANDARD
// and AGENT_MODEL_DEEP (one model ID each). The gateway's LLM_TIER_* settings
// take precedence when both are set.
func LegacyModelEnv() map[Tier]string {
	return map[Tier]string{
		TierFast:     os.Getenv("AGENT_MODEL_FAST"),
		TierStandard: os.Getenv("AGENT_MODEL_STANDARD"),
		TierDeep:     os.Getenv("AGENT_MODEL_DEEP"),
	}
}
