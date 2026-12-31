// Package application is the gateway's policy: which models serve an alias,
// whose key pays, whether a tenant may spend or call more, and what each call
// cost. The HTTP adapter drives calls through it.
package application

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/llm"
)

// Price is a model's list price in US dollars per million tokens.
type Price struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
	// LongThreshold, when set, switches to the Long* prices once the prompt
	// (input plus cached tokens) exceeds this many tokens.
	LongThreshold int64   `json:"long_threshold,omitempty"`
	LongInput     float64 `json:"long_input,omitempty"`
	LongOutput    float64 `json:"long_output,omitempty"`
}

// DefaultPrices are Anthropic list prices as of November 2026 (cache writes at
// the 5-minute rate). Models on the platform's own servers ("local/*", which
// also covers every "local-<name>/*") cost nothing per token. Anything else
// needs LLM_PRICES.
var DefaultPrices = map[string]Price{
	"anthropic/claude-haiku-5-5":  {Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125, LongThreshold: 100_000, LongInput: 0.50, LongOutput: 2.50},
	"anthropic/claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 2.50},
	"anthropic/claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 5},
	"anthropic/claude-fable-5-2":  {Input: 8, Output: 40, CacheRead: 0.20, CacheWrite: 10},
	"local/*":                     {},
}

// Prices maps model references ("provider/model", or "provider/*" for every
// model of a provider) to prices.
type Prices map[string]Price

// ParsePrices merges a JSON object of overrides (the LLM_PRICES setting) over
// the defaults.
func ParsePrices(raw string) (Prices, error) {
	p := Prices{}
	for k, v := range DefaultPrices {
		p[k] = v
	}
	if strings.TrimSpace(raw) == "" {
		return p, nil
	}
	var extra map[string]Price
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		return nil, fmt.Errorf("LLM_PRICES: %w", err)
	}
	for k, v := range extra {
		if !strings.Contains(k, "/") {
			return nil, fmt.Errorf("LLM_PRICES: %q is not provider/model", k)
		}
		p[k] = v
	}
	return p, nil
}

// Lookup finds the price for a model reference, exact match first, then the
// provider wildcard.
func (p Prices) Lookup(model string) (Price, bool) {
	if pr, ok := p[model]; ok {
		return pr, true
	}
	provider, _ := llm.SplitRef(model)
	if pr, ok := p[provider+"/*"]; ok {
		return pr, true
	}
	if IsLocal(provider) {
		pr, ok := p["local/*"] // every local server, unless priced on its own
		return pr, ok
	}
	return Price{}, false
}

// Cost returns what a call cost in US dollars, and false when the model has no
// price.
func (p Prices) Cost(model string, u llm.Usage) (float64, bool) {
	pr, ok := p.Lookup(model)
	if !ok {
		return 0, false
	}
	in, out := pr.Input, pr.Output
	if pr.LongThreshold > 0 && u.InputTokens+u.CacheReadTokens+u.CacheWriteTokens > pr.LongThreshold {
		in, out = pr.LongInput, pr.LongOutput
	}
	cost := float64(u.InputTokens)*in +
		float64(u.OutputTokens)*out +
		float64(u.CacheReadTokens)*pr.CacheRead +
		float64(u.CacheWriteTokens)*pr.CacheWrite
	return cost / 1_000_000, true
}
