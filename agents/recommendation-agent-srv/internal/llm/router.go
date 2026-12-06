package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// DefaultTiers is used for any tier left unset in configuration.
var DefaultTiers = map[Tier][]string{
	TierFast:     {"anthropic/claude-haiku-5-5"},
	TierStandard: {"anthropic/claude-sonnet-5-5"},
	TierDeep:     {"anthropic/claude-opus-5-5"},
}

// Router is a Model that picks the real model per request: the pinned
// req.Model if set, otherwise the request tier's list in order, falling back
// to the next entry when a provider fails in a retryable way before it has
// streamed anything.
type Router struct {
	models map[string]Model
	tiers  map[Tier][]string

	// Budget, if set, runs before every call; an error stops the call (for
	// example a tenant over its monthly AI spend cap).
	Budget func(ctx context.Context, req *Request) error
	// Meter, if set, runs after every call that returned usage, including
	// failed ones.
	Meter func(ctx context.Context, req *Request, model string, u Usage)
	// Observe, if set, runs around every model call, once per fallback
	// attempt (for tracing). It returns the context the call runs with and a
	// function that receives the outcome.
	Observe func(ctx context.Context, req *Request, model string) (context.Context, func(*Response, error))
}

// NewRouter builds a router over models (keyed by Name) and tier lists. A tier
// missing from tiers uses DefaultTiers.
func NewRouter(models []Model, tiers map[Tier][]string) *Router {
	r := &Router{models: map[string]Model{}, tiers: map[Tier][]string{}}
	for _, m := range models {
		r.models[m.Name()] = m
	}
	for t, refs := range DefaultTiers {
		r.tiers[t] = refs
	}
	for t, refs := range tiers {
		if len(refs) > 0 {
			r.tiers[t] = refs
		}
	}
	return r
}

func (r *Router) Name() string { return "router" }

// Capabilities are those of the tier's first model; the router cannot know the
// tier of a future request, so this reports the standard tier.
func (r *Router) Capabilities() Capabilities {
	if refs := r.tiers[TierStandard]; len(refs) > 0 {
		if m := r.models[refs[0]]; m != nil {
			return m.Capabilities()
		}
	}
	return Capabilities{}
}

// Candidates lists the model references a request would try, in order.
func (r *Router) Candidates(req *Request) []string {
	if req.Model != "" {
		return []string{normalizeRef(req.Model)}
	}
	t := req.Tier
	if _, ok := r.tiers[t]; !ok {
		t = TierStandard
	}
	return r.tiers[t]
}

// Providers lists the providers a request could reach, so a caller can resolve
// only the credentials it needs.
func (r *Router) Providers(req *Request) []string {
	seen := map[string]bool{}
	var out []string
	for _, ref := range r.Candidates(req) {
		p, _ := SplitRef(ref)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func (r *Router) Generate(ctx context.Context, req *Request, onEvent func(Event)) (*Response, error) {
	if r.Budget != nil {
		if err := r.Budget(ctx, req); err != nil {
			return nil, err
		}
	}
	refs := r.Candidates(req)
	if len(refs) == 0 {
		return nil, ErrNoModel
	}
	var errs []error
	for _, ref := range refs {
		m := r.models[ref]
		if m == nil {
			errs = append(errs, fmt.Errorf("%s: not configured", ref))
			continue
		}
		if len(req.Tools) > 0 && !m.Capabilities().Tools {
			errs = append(errs, fmt.Errorf("%s: no tool support", ref))
			continue
		}
		streamed := false
		wrapped := onEvent
		if onEvent != nil {
			wrapped = func(e Event) { streamed = true; onEvent(e) }
		}
		callCtx, done := ctx, func(*Response, error) {}
		if r.Observe != nil {
			callCtx, done = r.Observe(ctx, req, ref)
		}
		resp, err := m.Generate(callCtx, req, wrapped)
		done(resp, err)
		if resp != nil && r.Meter != nil {
			r.Meter(ctx, req, ref, resp.Usage)
		}
		if err == nil {
			resp.Model = ref
			return resp, nil
		}
		errs = append(errs, err)
		// Falling back after output reached the caller would repeat it, and a
		// non-retryable error would only repeat on the next model.
		if streamed || !IsRetryable(err) || ctx.Err() != nil {
			return resp, err
		}
	}
	return nil, errors.Join(errs...)
}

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

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// normalizeRef turns a bare model ID into "anthropic/<id>".
func normalizeRef(ref string) string {
	p, m := SplitRef(ref)
	return p + "/" + m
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
