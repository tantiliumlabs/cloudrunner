package agents

import "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"

// Tier names the capability an agent needs instead of a specific model. The
// model gateway (internal/llm) maps each tier to an ordered list of models,
// from any provider, through configuration.
type Tier = llm.Tier

const (
	TierFast     = llm.TierFast     // cheap, quick: narrow read-only agents
	TierStandard = llm.TierStandard // default for multi-step investigation
	TierDeep     = llm.TierDeep     // reserved for the hardest analysis
)

