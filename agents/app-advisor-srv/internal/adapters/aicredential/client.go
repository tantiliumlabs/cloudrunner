// Package aicredential resolves which Anthropic API key to use, per the
// per-tenant credential resolution policy in
// auth-service/internal/application/aicredential.
package aicredential

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
)

type Client struct {
	baseURL     string
	internalKey string
	// tenantID is this instance's own TENANT_ID env var, resolved once at
	// startup rather than per-call -- today's single shared instance runs
	// with TENANT_ID="default" (not a real UUID), and once Stage C's
	// per-tenant deployment lands, each instance's TENANT_ID comes from
	// its own AdvisorAgent CR (a real tenant UUID). Either way it's fixed
	// for the lifetime of this process, unlike agent-runtime's per-run
	// tenant_id. A TENANT_ID that isn't a valid UUID (e.g. "default")
	// resolves against the platform/host key, same as any tenant with no
	// key of their own configured.
	tenantID string

	httpClient *http.Client
}

func New(baseURL, internalKey, rawTenantID string) *Client {
	tenantID := ""
	if _, err := uuid.Parse(rawTenantID); err == nil {
		tenantID = rawTenantID
	}
	return &Client{
		baseURL:     baseURL,
		internalKey: internalKey,
		tenantID:    tenantID,
		httpClient:  &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *Client) Configured() bool {
	return c.baseURL != "" && c.internalKey != ""
}

type ResolveResult struct {
	APIKey        string `json:"api_key"`
	Source        string `json:"source"`
	NotConfigured bool   `json:"not_configured"`
	QuotaExceeded bool   `json:"quota_exceeded"`
}

func (c *Client) Resolve(ctx context.Context) (*ResolveResult, error) {
	u, err := url.Parse(c.baseURL + "/internal/ai-credentials/resolve")
	if err != nil {
		return nil, fmt.Errorf("parse resolve url: %w", err)
	}
	if c.tenantID != "" {
		q := u.Query()
		q.Set("tenant_id", c.tenantID)
		u.RawQuery = q.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", c.internalKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("resolve ai credential: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("resolve ai credential: status %d", resp.StatusCode)
	}

	var result ResolveResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode resolve response: %w", err)
	}
	return &result, nil
}
