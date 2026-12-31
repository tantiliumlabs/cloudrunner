package application

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

// Keys picks the provider key for a call. For Anthropic, auth-service
// decides: the tenant's own key if one is set, else the shared platform key
// within the tenant's quota. Other providers use the gateway's configured
// keys. Callers never see a key.
type Keys struct {
	creds ports.Credentials
	env   map[string]string // provider -> key from the gateway's own settings
	// CacheFor is how long a resolved Anthropic key is reused per tenant.
	CacheFor time.Duration
	now      func() time.Time

	mu    sync.Mutex
	cache map[string]resolvedAt
}

type resolvedAt struct {
	r  *ports.Resolved
	at time.Time
}

// NewKeys builds the resolver. env holds ANTHROPIC_API_KEY, OPENAI_API_KEY and
// LLM_LOCAL_API_KEY by provider name; creds may be nil.
func NewKeys(creds ports.Credentials, env map[string]string) *Keys {
	return &Keys{creds: creds, env: env, CacheFor: time.Minute, now: time.Now, cache: map[string]resolvedAt{}}
}

// For returns the key to call provider with for tenant ("" for platform
// work), and whose key it is.
func (k *Keys) For(ctx context.Context, tenant, provider string) (string, domain.KeySource, error) {
	if provider != "anthropic" || k.creds == nil || !k.creds.Configured() {
		if provider == "anthropic" && k.env[provider] == "" {
			return "", "", &domain.UserError{Status: http.StatusServiceUnavailable, Type: "api_error",
				Msg: "No Anthropic key is configured on the gateway.", Err: domain.ErrNoKey}
		}
		return k.env[provider], domain.KeyPlatform, nil
	}
	r, err := k.resolve(ctx, tenant)
	if err != nil {
		if tenant == "" && k.env["anthropic"] != "" {
			slog.Warn("AI credential lookup failed; platform call uses the gateway key", "err", err)
			return k.env["anthropic"], domain.KeyPlatform, nil
		}
		return "", "", &domain.UserError{Status: http.StatusServiceUnavailable, Type: "api_error",
			Msg: "The AI key could not be looked up. Try again shortly.", RetryAfter: 10, Err: err}
	}
	switch {
	case r.NotConfigured:
		return "", "", &domain.UserError{Status: http.StatusForbidden, Type: "permission_error",
			Msg: "No Anthropic API key is configured for this account. Ask your platform admin to set one, or configure your own in AI Settings.", Err: domain.ErrNoKey}
	case r.QuotaExceeded:
		// 429 for SDK clients; the type tells the platform's own client it is
		// not worth retrying.
		return "", "", &domain.UserError{Status: http.StatusTooManyRequests, Type: "quota_exceeded",
			Msg: "AI usage quota exceeded for this account. Contact your platform admin.", Err: domain.ErrQuotaExceeded}
	}
	src := domain.KeyTenant
	if r.Source == "host" {
		src = domain.KeyHost
	}
	return r.APIKey, src, nil
}

func (k *Keys) resolve(ctx context.Context, tenant string) (*ports.Resolved, error) {
	now := k.now()
	k.mu.Lock()
	c, ok := k.cache[tenant]
	k.mu.Unlock()
	if ok && now.Sub(c.at) < k.CacheFor {
		return c.r, nil
	}
	r, err := k.creds.Resolve(ctx, tenant)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.cache[tenant] = resolvedAt{r: r, at: now}
	k.mu.Unlock()
	return r, nil
}
