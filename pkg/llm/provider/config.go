package llm

// Direct provider configuration, used only by llm-gateway: every other
// service reaches models through the gateway (see Gateway). Synced from
// pkg/llm/provider into llm-gateway/internal/llm alone.

import (
	"fmt"
	"strings"
)

// Config is the gateway's configuration, normally read from the environment by
// ConfigFromEnv.
type Config struct {
	Tiers map[Tier][]string

	AnthropicKey     string
	AnthropicBaseURL string

	OpenAIKey     string
	OpenAIBaseURL string

	LocalKey     string
	LocalBaseURL string
}

// ConfigFromEnv reads:
//
//	LLM_TIER_FAST, LLM_TIER_STANDARD, LLM_TIER_DEEP  comma-separated model refs,
//	    first is primary, the rest are fallbacks; e.g.
//	    "anthropic/claude-sonnet-5-5,local/qwen3-32b"
//	ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL
//	OPENAI_API_KEY, OPENAI_BASE_URL (default https://api.openai.com/v1)
//	LLM_LOCAL_BASE_URL, LLM_LOCAL_API_KEY  any OpenAI-compatible server
//	    (vLLM, Ollama: http://ollama:11434/v1)
//
// legacy supplies older per-service settings (a single model ID per tier) used
// when the matching LLM_TIER_* is unset.
func ConfigFromEnv(getenv func(string) string, legacy map[Tier]string) Config {
	env := func(k string) string { return strings.TrimSpace(getenv(k)) }
	c := Config{
		Tiers:            map[Tier][]string{},
		AnthropicKey:     env("ANTHROPIC_API_KEY"),
		AnthropicBaseURL: env("ANTHROPIC_BASE_URL"),
		OpenAIKey:        env("OPENAI_API_KEY"),
		OpenAIBaseURL:    env("OPENAI_BASE_URL"),
		LocalKey:         env("LLM_LOCAL_API_KEY"),
		LocalBaseURL:     env("LLM_LOCAL_BASE_URL"),
	}
	for _, t := range []Tier{TierFast, TierStandard, TierDeep} {
		if refs := splitList(env("LLM_TIER_" + strings.ToUpper(string(t)))); len(refs) > 0 {
			c.Tiers[t] = refs
		} else if id := strings.TrimSpace(legacy[t]); id != "" {
			c.Tiers[t] = []string{id}
		}
	}
	return c
}

// NewRouterFromConfig builds an adapter for every model reference the tiers
// name, plus any extra references (models a caller pins with req.Model).
func NewRouterFromConfig(c Config, extra ...string) (*Router, error) {
	tiers := map[Tier][]string{}
	for t, refs := range DefaultTiers {
		tiers[t] = refs
	}
	for t, refs := range c.Tiers {
		norm := make([]string, len(refs))
		for i, ref := range refs {
			norm[i] = normalizeRef(ref)
		}
		tiers[t] = norm
	}
	seen := map[string]bool{}
	var models []Model
	add := func(ref string) error {
		ref = normalizeRef(ref)
		if seen[ref] {
			return nil
		}
		seen[ref] = true
		m, err := newModel(c, ref)
		if err != nil {
			return err
		}
		models = append(models, m)
		return nil
	}
	for _, refs := range tiers {
		for _, ref := range refs {
			if err := add(ref); err != nil {
				return nil, err
			}
		}
	}
	for _, ref := range extra {
		if err := add(ref); err != nil {
			return nil, err
		}
	}
	return NewRouter(models, tiers), nil
}

func newModel(c Config, ref string) (Model, error) {
	provider, model := SplitRef(ref)
	if model == "" {
		return nil, fmt.Errorf("llm: model reference %q has no model", ref)
	}
	switch provider {
	case "anthropic":
		return NewAnthropic(AnthropicConfig{Model: model, APIKey: c.AnthropicKey, BaseURL: c.AnthropicBaseURL}), nil
	case "openai":
		base := c.OpenAIBaseURL
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		return NewOpenAICompat(OpenAIConfig{Provider: "openai", Model: model, APIKey: c.OpenAIKey, BaseURL: base, MaxTokensField: "max_completion_tokens"}), nil
	case "local":
		if c.LocalBaseURL == "" {
			return nil, fmt.Errorf("llm: %q needs LLM_LOCAL_BASE_URL", ref)
		}
		return NewOpenAICompat(OpenAIConfig{Provider: "local", Model: model, APIKey: c.LocalKey, BaseURL: c.LocalBaseURL}), nil
	default:
		return nil, fmt.Errorf("llm: unknown provider %q in %q (want anthropic, openai or local)", provider, ref)
	}
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
