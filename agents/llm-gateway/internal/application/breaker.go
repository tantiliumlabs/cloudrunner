package application

import (
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/llm-gateway/internal/ports"
)

// Breakers hold one circuit breaker per provider. After Threshold failures in
// a row a provider is skipped for Cooldown; then one probe call is let
// through, and its outcome closes or reopens the breaker. Only failures that
// mean the provider is unhealthy count (5xx, overload, transport errors),
// never a rate limit on one tenant's key or a bad request.
type Breakers struct {
	Threshold int
	Cooldown  time.Duration
	obs       ports.Observer
	now       func() time.Time

	mu sync.Mutex
	m  map[string]*breaker
}

type breaker struct {
	fails     int
	openUntil time.Time
	probing   bool
}

func NewBreakers(threshold int, cooldown time.Duration, obs ports.Observer) *Breakers {
	if obs == nil {
		obs = ports.NopObserver{}
	}
	if threshold <= 0 {
		threshold = 5
	}
	return &Breakers{Threshold: threshold, Cooldown: cooldown, obs: obs, now: time.Now, m: map[string]*breaker{}}
}

// Allow reports whether a call to provider may go ahead. A true answer for a
// provider whose cooldown has passed makes that call the probe; it must be
// followed by Success or Failure.
func (b *Breakers) Allow(provider string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	br := b.get(provider)
	if br.openUntil.IsZero() {
		return true
	}
	if b.now().Before(br.openUntil) || br.probing {
		return false
	}
	br.probing = true
	return true
}

// Success closes the provider's breaker.
func (b *Breakers) Success(provider string) {
	b.mu.Lock()
	br := b.get(provider)
	wasOpen := !br.openUntil.IsZero()
	*br = breaker{}
	b.mu.Unlock()
	if wasOpen {
		b.obs.BreakerOpen(provider, false)
	}
}

// Failure counts an unhealthy failure, opening the breaker at Threshold or
// when a probe fails.
func (b *Breakers) Failure(provider string) {
	b.mu.Lock()
	br := b.get(provider)
	br.fails++
	opened := false
	if br.probing || br.fails >= b.Threshold {
		opened = br.openUntil.IsZero() || br.probing
		br.openUntil = b.now().Add(b.Cooldown)
		br.probing = false
	}
	b.mu.Unlock()
	if opened {
		b.obs.BreakerOpen(provider, true)
	}
}

// Release ends a probe that neither succeeded nor failed in a way that says
// anything about the provider (the caller went away, a bad request).
func (b *Breakers) Release(provider string) {
	b.mu.Lock()
	b.get(provider).probing = false
	b.mu.Unlock()
}

func (b *Breakers) get(provider string) *breaker {
	br := b.m[provider]
	if br == nil {
		br = &breaker{}
		b.m[provider] = br
	}
	return br
}
