// Package aicredential resolves which Anthropic API key to use, per the
// per-tenant credential resolution policy in
// auth-service/internal/application/aicredential. kubeopera-ai's
// continuous monitoring cycle operates on a single fixed namespace
// (kubeopera-prod) -- it's a platform-wide service with no per-tenant
// identity at all, so it always resolves against the platform/host key
// (empty tenantID), the same as any other caller with no tenant to scope
// to.
package aicredential

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type Client struct {
	baseURL     string
	internalKey string
	httpClient  *http.Client
}

func New(baseURL, internalKey string) *Client {
	return &Client{
		baseURL:     baseURL,
		internalKey: internalKey,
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/ai-credentials/resolve", nil)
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
