// Package aicredential resolves which Anthropic API key to use, per the
// per-tenant credential resolution policy in
// auth-service/internal/application/aicredential. This service's insight
// processing has no real per-tenant identity today (InsightMessage only
// carries a ClusterID string, sometimes a tenant vCluster namespace,
// sometimes the platform-wide "default" -- there's no UUID tenant_id to
// resolve against), so every call here resolves with an empty tenantID,
// i.e. always against the platform/host key. That's not a regression:
// this service has always been fully platform-wide via one static shared
// key; this just moves it onto the same dynamic-resolution mechanism
// every other AI-consuming service now uses, rather than adding tenant
// isolation it never had. Real per-tenant scoping for the reactive
// observability -> analysis -> recommendation pipeline is a separate,
// larger effort spanning multiple services' domain models.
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

// Resolve looks up which Anthropic key to use, always platform-scoped --
// see the package doc comment.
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
