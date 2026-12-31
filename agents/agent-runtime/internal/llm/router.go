package llm

import (
	"context"
	"errors"
	"fmt"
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
	// via, when set, serves every call (llm-gateway): candidates are the
	// pinned reference or the tier itself, and fallback happens there.
	via Model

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

// NewGatewayRouter builds a router whose every call goes to g, keeping the
// Budget, Meter and Observe hooks around it.
func NewGatewayRouter(g Model) *Router {
	return &Router{models: map[string]Model{}, tiers: map[Tier][]string{}, via: g}
}

func (r *Router) Name() string { return "router" }

// Capabilities are those of the tier's first model; the router cannot know the
// tier of a future request, so this reports the standard tier.
func (r *Router) Capabilities() Capabilities {
	if r.via != nil {
		return r.via.Capabilities()
	}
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
	if r.via != nil {
		return []string{alias(req)}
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
	if r.via != nil {
		return []string{r.via.Name()}
	}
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
		if r.via != nil {
			m = r.via
		}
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
			if r.via == nil || resp.Model == "" {
				resp.Model = ref // via the gateway, the model that served it
			}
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

// normalizeRef turns a bare model ID into "anthropic/<id>".
func normalizeRef(ref string) string {
	p, m := SplitRef(ref)
	return p + "/" + m
}
