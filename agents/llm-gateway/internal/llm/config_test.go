package llm

import (
	"fmt"
	"testing"
)

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{
		"LLM_TIER_STANDARD":  " anthropic/claude-sonnet-5-5 , local/qwen3-32b ",
		"LLM_LOCAL_BASE_URL": "http://ollama:11434/v1",
	}
	c := ConfigFromEnv(func(k string) string { return env[k] }, map[Tier]string{TierFast: "my-haiku", TierStandard: "ignored"})
	if fmt.Sprint(c.Tiers[TierStandard]) != "[anthropic/claude-sonnet-5-5 local/qwen3-32b]" {
		t.Fatalf("standard %v", c.Tiers[TierStandard])
	}
	if fmt.Sprint(c.Tiers[TierFast]) != "[my-haiku]" {
		t.Fatalf("legacy fast %v", c.Tiers[TierFast])
	}
	r, err := NewRouterFromConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Candidates(&Request{Tier: TierFast}); fmt.Sprint(got) != "[anthropic/my-haiku]" {
		t.Fatalf("fast candidates %v", got)
	}
	if got := r.Candidates(&Request{Tier: TierDeep}); fmt.Sprint(got) != "[anthropic/claude-opus-5-5]" {
		t.Fatalf("deep default %v", got)
	}
	if _, err := NewRouterFromConfig(Config{Tiers: map[Tier][]string{TierFast: {"local/x"}}}); err == nil {
		t.Fatal("local model without LLM_LOCAL_BASE_URL should fail")
	}
	if _, err := NewRouterFromConfig(Config{Tiers: map[Tier][]string{TierFast: {"gemini/x"}}}); err == nil {
		t.Fatal("unknown provider should fail")
	}
}
