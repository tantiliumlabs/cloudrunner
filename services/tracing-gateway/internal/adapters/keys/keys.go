// Package keys checks telemetry ingest keys with auth-service and remembers
// the answer for a short while, since a sender presents its key on every
// batch.
package keys

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
)

// ErrInvalidKey means the key is unknown, revoked or not allowed to send traces.
var ErrInvalidKey = errors.New("invalid ingest key")

// Key is what an ingest key grants.
type Key struct {
	TenantID string
	KeyID    string
	Signals  []string
}

// Allows reports whether the key may send signal.
func (k Key) Allows(signal string) bool { return slices.Contains(k.Signals, signal) }

type entry struct {
	key     *Key // nil: known bad
	expires time.Time
}

// Checker asks auth-service about a key and caches the answer: good keys
// for GoodTTL, bad ones for BadTTL, so a revoked key stops working within
// GoodTTL.
type Checker struct {
	URL         string // auth-service base URL
	InternalKey string
	HTTP        *http.Client
	GoodTTL     time.Duration
	BadTTL      time.Duration
	MaxEntries  int

	mu    sync.Mutex
	cache map[[32]byte]entry
	now   func() time.Time
}

func NewChecker(baseURL, internalKey string) *Checker {
	return &Checker{
		URL: baseURL, InternalKey: internalKey,
		HTTP:    &http.Client{Timeout: 5 * time.Second},
		GoodTTL: 2 * time.Minute, BadTTL: 30 * time.Second, MaxEntries: 10000,
		cache: map[[32]byte]entry{}, now: time.Now,
	}
}

// Check returns what key grants, or ErrInvalidKey. Other errors mean
// auth-service could not answer.
func (c *Checker) Check(ctx context.Context, key string) (*Key, error) {
	if key == "" {
		return nil, ErrInvalidKey
	}
	// Cache by hash so plaintext keys don't sit in memory.
	h := sha256.Sum256([]byte(key))
	now := c.now()
	c.mu.Lock()
	if e, ok := c.cache[h]; ok && now.Before(e.expires) {
		c.mu.Unlock()
		if e.key == nil {
			return nil, ErrInvalidKey
		}
		return e.key, nil
	}
	c.mu.Unlock()

	k, err := c.introspect(ctx, key)
	if err != nil && !errors.Is(err, ErrInvalidKey) {
		return nil, err
	}
	ttl := c.GoodTTL
	if k == nil {
		ttl = c.BadTTL
	}
	c.mu.Lock()
	if len(c.cache) >= c.MaxEntries {
		for k, e := range c.cache {
			if !now.Before(e.expires) {
				delete(c.cache, k)
			}
		}
		if len(c.cache) >= c.MaxEntries {
			c.cache = map[[32]byte]entry{}
		}
	}
	c.cache[h] = entry{key: k, expires: now.Add(ttl)}
	c.mu.Unlock()
	if k == nil {
		return nil, ErrInvalidKey
	}
	return k, nil
}

func (c *Checker) introspect(ctx context.Context, key string) (*Key, error) {
	body, _ := json.Marshal(map[string]string{"key": key})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/internal/telemetry/ingest-keys/introspect", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.InternalKey)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("check ingest key: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusBadRequest:
		return nil, ErrInvalidKey
	default:
		return nil, fmt.Errorf("check ingest key: auth-service status %d", resp.StatusCode)
	}
	var out struct {
		TenantID string   `json:"tenant_id"`
		KeyID    string   `json:"key_id"`
		Signals  []string `json:"signals"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return nil, fmt.Errorf("check ingest key: %w", err)
	}
	if out.TenantID == "" {
		return nil, ErrInvalidKey
	}
	return &Key{TenantID: out.TenantID, KeyID: out.KeyID, Signals: out.Signals}, nil
}
