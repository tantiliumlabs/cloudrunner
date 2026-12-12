// Package tenants discovers every tenant's Ready vCluster and the host
// namespace it runs in, so observability-agent-srv can collect per-tenant
// telemetry instead of only the host cluster's. It asks kubeopera-api's
// internal API, with the key the platform's services share.
package tenants

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// TenantTarget is one tenant's Ready vCluster, identified by its host
// namespace on the shared host cluster.
type TenantTarget struct {
	CloudSpaceID string `json:"cloud_space_id"`
	VClusterName string `json:"name"`
	Namespace    string `json:"namespace"`
}

type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

func New(kubeoperaAPIBaseURL, apiKey string) *Client {
	return &Client{
		baseURL:    strings.TrimRight(kubeoperaAPIBaseURL, "/"),
		apiKey:     apiKey,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// Configured reports whether discovery can run at all. Callers skip it
// when this is false.
func (c *Client) Configured() bool {
	return c.baseURL != "" && c.apiKey != ""
}

// DiscoverTargets returns one TenantTarget per Ready vCluster across every
// tenant's CloudSpaces.
func (c *Client) DiscoverTargets(ctx context.Context) ([]TenantTarget, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/vclusters", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list vclusters: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list vclusters: status %d", resp.StatusCode)
	}
	var out struct {
		Data []TenantTarget `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode vclusters: %w", err)
	}
	targets := make([]TenantTarget, 0, len(out.Data))
	for _, t := range out.Data {
		if t.Namespace != "" {
			targets = append(targets, t)
		}
	}
	return targets, nil
}
