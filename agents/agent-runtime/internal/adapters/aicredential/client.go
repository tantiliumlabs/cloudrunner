// Package aicredential resolves which Anthropic API key a given run should
// use, per the per-tenant credential resolution policy in
// auth-service/internal/application/aicredential: a tenant's own key wins
// if configured, else the platform/host key if an admin has enabled
// sharing, else AI features are unavailable until a key is configured.
// See auth-service's migrations/026_create_ai_credentials.sql for the
// full schema rationale.
package aicredential

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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

// Resolve looks up which Anthropic key to use for tenantID. An empty
// tenantID resolves against the platform/host key -- the correct behavior
// for a platform-scoped caller (e.g. a super_admin-triggered run) that has
// no real tenant to scope to, not an error.
func (c *Client) Resolve(ctx context.Context, tenantID string) (*ResolveResult, error) {
	u, err := url.Parse(c.baseURL + "/internal/ai-credentials/resolve")
	if err != nil {
		return nil, fmt.Errorf("parse resolve url: %w", err)
	}
	if tenantID != "" {
		q := u.Query()
		q.Set("tenant_id", tenantID)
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

// RecordUsage counts tokens against a tenant's quota on the platform's shared
// key (auth-service POST /internal/ai-credentials/usage).
func (c *Client) RecordUsage(ctx context.Context, tenantID, provider string, inputTokens, outputTokens int64) error {
	if !c.Configured() {
		return nil
	}
	body, err := json.Marshal(map[string]any{
		"tenant_id": tenantID, "provider": provider,
		"input_tokens": inputTokens, "output_tokens": outputTokens,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/ai-credentials/usage", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", c.internalKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("record ai usage: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("record ai usage: status %d", resp.StatusCode)
	}
	return nil
}
