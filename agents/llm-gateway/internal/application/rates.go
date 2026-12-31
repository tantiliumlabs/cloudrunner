package application

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

// DefaultRates are tokens per minute for each tenant and alias, and for the
// platform's own work. Set LLM_RATE_LIMITS to change them; 0 means no limit.
var DefaultRates = map[string]int64{
	"*":          400_000,
	"deep":       200_000,
	"embed":      2_000_000,
	"platform/*": 2_000_000,
}

// Rates holds token-per-minute limits keyed "<alias>" or "*" for tenants and
// "platform/<alias>" or "platform/*" for platform work.
type Rates map[string]int64

// ParseRates merges a JSON object of overrides (LLM_RATE_LIMITS) over the
// defaults, e.g. {"standard": 600000, "platform/*": 0}.
func ParseRates(raw string) (Rates, error) {
	r := Rates{}
	for k, v := range DefaultRates {
		r[k] = v
	}
	if strings.TrimSpace(raw) == "" {
		return r, nil
	}
	var extra map[string]int64
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		return nil, fmt.Errorf("LLM_RATE_LIMITS: %w", err)
	}
	for k, v := range extra {
		if v < 0 {
			return nil, fmt.Errorf("LLM_RATE_LIMITS: %q is negative", k)
		}
		r[k] = v
	}
	return r, nil
}

// For is the limit for a scope and alias.
func (r Rates) For(scope, alias string) int64 {
	prefix := ""
	if scope == domain.ScopePlatform {
		prefix = "platform/"
	}
	if v, ok := r[prefix+alias]; ok {
		return v
	}
	return r[prefix+"*"]
}

// Reservation is tokens taken from a bucket before a call. Settle corrects
// the bucket once the real usage is known.
type Reservation struct {
	limiter   ports.RateLimiter
	key       string
	perMinute int64
	estimate  int64
}

// Settle charges the difference between the real token count and the
// estimate. Safe on a nil reservation.
func (r *Reservation) Settle(ctx context.Context, actual int64) {
	if r == nil || r.limiter == nil || actual == r.estimate {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := r.limiter.Settle(sctx, r.key, r.perMinute, actual-r.estimate); err != nil {
		slog.Warn("rate limit settle failed", "key", r.key, "err", err)
	}
}

// Reserve takes estimate tokens from the call's bucket. A full bucket
// refuses the call with how long to wait. If the store is down the call goes
// ahead unlimited: rate limits protect capacity, the budget protects money.
func (g *Gateway) Reserve(ctx context.Context, call domain.Call, alias string, estimate int64) (*Reservation, error) {
	scope := call.Scope()
	perMinute := g.Rates.For(scope, alias)
	if perMinute <= 0 || g.Limiter == nil {
		return nil, nil
	}
	key := scope + "|" + alias
	ok, wait, err := g.Limiter.Take(ctx, key, perMinute, estimate)
	if err != nil {
		g.obs().LimiterUnavailable()
		slog.Warn("rate limiter unavailable; allowing call", "err", err)
		return nil, nil
	}
	if !ok {
		g.obs().RateLimited(scope, alias)
		secs := int(math.Ceil(wait.Seconds()))
		if secs < 1 {
			secs = 1
		}
		return nil, &domain.UserError{Status: http.StatusTooManyRequests, Type: "rate_limit_error",
			Msg: fmt.Sprintf("Token rate limit for %q reached (%d tokens a minute). Retry in %ds.", alias, perMinute, secs),
			RetryAfter: secs, Err: domain.ErrRateLimited}
	}
	return &Reservation{limiter: g.Limiter, key: key, perMinute: perMinute, estimate: estimate}, nil
}
