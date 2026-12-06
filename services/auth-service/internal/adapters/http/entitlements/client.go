// Package entitlements is the canonical source of the client services use
// to enforce plan limits and features from an optional entitlements API. It is
// copied into each consumer the same way pkg/httpmetrics is, because every
// service is its own Go module with its own isolated CI Docker build
// context. Each consumer's copy is diffed against this file in CI and must
// match byte-for-byte: edit this file, then run
// scripts/sync-shared-packages.sh from the repo root.
//
// The entitlements API decides what a tenant may use (GET
// /api/v1/billing/entitlements, returning the Entitlements JSON below); the
// service that owns a resource enforces it, because only it knows the
// current count. The client forwards the caller's own bearer token, so no
// extra service credential is needed. Without a base URL the client is
// disabled and every tenant is unlimited.
//
// Availability over strictness: when the entitlements API cannot be reached,
// Get returns an error and callers are expected to ALLOW the request and
// log it at error level (fail open), so an outage never blocks tenants
// from working.
//
// Standard library only, so it can be dropped into any service.
package entitlements

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Resources with a numeric plan limit.
const (
	ResourceCloudSpaces = "cloudspaces"
	ResourceApps        = "apps"
	ResourceTeamSeats   = "team_seats"
)

// Feature flags a plan can include.
const (
	FeatureCustomDomains   = "custom_domains"
	FeaturePrioritySupport = "priority_support"
	FeatureSSO             = "sso"
	FeatureAuditLogs       = "audit_logs"
)

// Limits are the plan's caps; nil means unlimited.
type Limits struct {
	CloudSpaces *int `json:"cloudspaces"`
	Apps        *int `json:"apps"`
	TeamSeats   *int `json:"team_seats"`
}

// Entitlements is the entitlements API's response.
type Entitlements struct {
	TenantID        string   `json:"tenant_id"`
	Plan            string   `json:"plan"`
	PlanDisplayName string   `json:"plan_display_name"`
	Status          string   `json:"status"`
	Restricted      bool     `json:"restricted"`
	Limits          Limits   `json:"limits"`
	Features        []string `json:"features"`
	UpgradeURL      string   `json:"upgrade_url"`
}

func (e *Entitlements) limitFor(resource string) (*int, bool) {
	switch resource {
	case ResourceCloudSpaces:
		return e.Limits.CloudSpaces, true
	case ResourceApps:
		return e.Limits.Apps, true
	case ResourceTeamSeats:
		return e.Limits.TeamSeats, true
	}
	return nil, false
}

// HasLimit reports whether resource is capped (not unlimited) on the plan.
func (e *Entitlements) HasLimit(resource string) bool {
	limit, known := e.limitFor(resource)
	return known && limit != nil
}

// CheckLimit reports whether the tenant, currently using `current` of
// resource, may create one more. It returns nil when allowed (including
// unlimited and unknown resources).
func (e *Entitlements) CheckLimit(resource string, current int) *Denial {
	limit, known := e.limitFor(resource)
	if !known || limit == nil || current < *limit {
		return nil
	}
	return &Denial{
		Resource: resource, Limit: *limit, Current: current,
		Plan: e.Plan, PlanDisplayName: e.PlanDisplayName, UpgradeURL: e.UpgradeURL,
	}
}

// CheckFeature returns nil when the plan includes feature.
func (e *Entitlements) CheckFeature(feature string) *Denial {
	for _, f := range e.Features {
		if f == feature {
			return nil
		}
	}
	return &Denial{
		Feature: feature,
		Plan:    e.Plan, PlanDisplayName: e.PlanDisplayName, UpgradeURL: e.UpgradeURL,
	}
}

// Denial explains why a request exceeds the tenant's plan.
type Denial struct {
	Resource        string `json:"resource,omitempty"`
	Feature         string `json:"feature,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Current         int    `json:"current,omitempty"`
	Plan            string `json:"plan"`
	PlanDisplayName string `json:"plan_display_name,omitempty"`
	UpgradeURL      string `json:"upgrade_url,omitempty"`
}

var resourceNames = map[string][2]string{
	ResourceCloudSpaces: {"CloudSpace", "CloudSpaces"},
	ResourceApps:        {"app", "apps"},
	ResourceTeamSeats:   {"team seat", "team seats"},
}

var featureNames = map[string]string{
	FeatureCustomDomains: "Custom domains",
	FeatureSSO:           "SSO/SAML",
	FeatureAuditLogs:     "Audit logs",
}

func (d *Denial) Error() string {
	plan := d.PlanDisplayName
	if plan == "" {
		plan = d.Plan
	}
	if d.Feature != "" {
		name := featureNames[d.Feature]
		if name == "" {
			name = d.Feature
		}
		return fmt.Sprintf("%s are not included in the %s plan. Upgrade to use them.", name, plan)
	}
	names, ok := resourceNames[d.Resource]
	if !ok {
		names = [2]string{d.Resource, d.Resource}
	}
	noun := names[1]
	if d.Limit == 1 {
		noun = names[0]
	}
	return fmt.Sprintf("Limit reached: the %s plan includes %d %s. Upgrade your plan or remove one to continue.", plan, d.Limit, noun)
}

// WriteDenial answers 402 Payment Required in the platform's usual error
// shape ({error, message, code}) plus the details a UI needs to offer an
// upgrade.
func WriteDenial(w http.ResponseWriter, d *Denial) {
	body := struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Code    int    `json:"code"`
		*Denial
	}{http.StatusText(http.StatusPaymentRequired), d.Error(), http.StatusPaymentRequired, d}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusPaymentRequired)
	_ = json.NewEncoder(w).Encode(body)
}

// Client fetches entitlements from the entitlements API and caches them per
// tenant for ttl, so enforcement adds at most one entitlements call per tenant
// per ttl (a plan change is picked up within ttl).
type Client struct {
	baseURL    string
	httpClient *http.Client
	ttl        time.Duration
	now        func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	ent     *Entitlements
	expires time.Time
}

// NewClient returns a client for the entitlements API at baseURL
// (ENTITLEMENTS_BASE_URL). An empty baseURL disables enforcement:
// Enabled reports false and callers skip their checks.
func NewClient(baseURL string, ttl time.Duration) *Client {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{Timeout: 3 * time.Second},
		ttl:        ttl,
		now:        time.Now,
		cache:      map[string]cacheEntry{},
	}
}

// Enabled reports whether an entitlements API URL is configured.
func (c *Client) Enabled() bool { return c != nil && c.baseURL != "" }

// Get returns the tenant's entitlements, from cache when fresh. authHeader
// is the caller's "Bearer <jwt>"; the entitlements API derives the tenant from
// it, so tenantID must be the token's own tenant (it is only the cache key).
func (c *Client) Get(ctx context.Context, tenantID, authHeader string) (*Entitlements, error) {
	if !c.Enabled() {
		return nil, fmt.Errorf("entitlements: API URL not configured")
	}
	if tenantID == "" || authHeader == "" {
		return nil, fmt.Errorf("entitlements: tenant and bearer token required")
	}

	c.mu.Lock()
	if e, ok := c.cache[tenantID]; ok && c.now().Before(e.expires) {
		c.mu.Unlock()
		return e.ent, nil
	}
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/billing/entitlements", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("entitlements: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("entitlements: API returned %d", resp.StatusCode)
	}
	var ent Entitlements
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&ent); err != nil {
		return nil, fmt.Errorf("entitlements: decode: %w", err)
	}
	if ent.TenantID != "" && ent.TenantID != tenantID {
		return nil, fmt.Errorf("entitlements: token is for tenant %s, not %s", ent.TenantID, tenantID)
	}

	c.mu.Lock()
	c.cache[tenantID] = cacheEntry{ent: &ent, expires: c.now().Add(c.ttl)}
	c.mu.Unlock()
	return &ent, nil
}

// ReportUsage tells the entitlements API the tenant now uses `used` of
// resource, so it can email the user at 80% and 100% of the limit. It is
// fire-and-forget: it returns immediately, runs with its own short timeout
// and ignores failures, so a missed usage email never slows or fails the
// request that triggered it.
func (c *Client) ReportUsage(ctx context.Context, authHeader, resource string, used int) {
	if !c.Enabled() || authHeader == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = c.reportUsage(ctx, authHeader, resource, used)
	}()
}

func (c *Client) reportUsage(ctx context.Context, authHeader, resource string, used int) error {
	body, err := json.Marshal(map[string]any{"resource": resource, "used": used})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/billing/usage-report", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("entitlements: usage report returned %d", resp.StatusCode)
	}
	return nil
}

// Invalidate drops a tenant's cached entitlements.
func (c *Client) Invalidate(tenantID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.cache, tenantID)
	c.mu.Unlock()
}
