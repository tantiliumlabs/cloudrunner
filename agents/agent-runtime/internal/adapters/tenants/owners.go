package tenants

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

// Owners asks kubeopera-api which tenant owns a host-cluster namespace
// (GET /internal/v1/namespace-owner, X-Api-Key). Answers are cached: a
// namespace's owner doesn't change while it exists.
type Owners struct {
	baseURL string
	key     string
	client  *http.Client
	GoodTTL time.Duration
	BadTTL  time.Duration
	now     func() time.Time

	mu    sync.Mutex
	cache map[string]ownerEntry
}

type ownerEntry struct {
	tenant  string
	unknown bool
	until   time.Time
}

func NewOwners(baseURL, key string) *Owners {
	return &Owners{
		baseURL: strings.TrimRight(baseURL, "/"),
		key:     key,
		client:  &http.Client{Timeout: 10 * time.Second},
		GoodTTL: 10 * time.Minute,
		BadTTL:  time.Minute,
		now:     time.Now,
		cache:   map[string]ownerEntry{},
	}
}

// Configured reports whether kubeopera-api and its internal key are set.
func (o *Owners) Configured() bool { return o != nil && o.baseURL != "" && o.key != "" }

func (o *Owners) TenantFor(ctx context.Context, namespace string) (string, error) {
	now := o.now()
	o.mu.Lock()
	e, ok := o.cache[namespace]
	o.mu.Unlock()
	if ok && now.Before(e.until) {
		if e.unknown {
			return "", domain.ErrOwnerUnknown
		}
		return e.tenant, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL+"/internal/v1/namespace-owner?namespace="+url.QueryEscape(namespace), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Api-Key", o.key)
	resp, err := o.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("namespace owner: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		o.put(namespace, ownerEntry{unknown: true, until: now.Add(o.BadTTL)})
		return "", domain.ErrOwnerUnknown
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("namespace owner: kubeopera-api returned %d", resp.StatusCode)
	}
	var body struct {
		Platform bool   `json:"platform"`
		TenantID string `json:"tenant_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("namespace owner: %w", err)
	}
	if !body.Platform && body.TenantID == "" {
		return "", fmt.Errorf("namespace owner: empty answer for %s", namespace)
	}
	o.put(namespace, ownerEntry{tenant: body.TenantID, until: now.Add(o.GoodTTL)})
	return body.TenantID, nil
}

func (o *Owners) put(ns string, e ownerEntry) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.cache) > 5000 {
		o.cache = map[string]ownerEntry{}
	}
	o.cache[ns] = e
}
