// Package kubeoperaapi reads KubeOpera's cluster registry from kubeopera-api's
// internal API.
package kubeoperaapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// NewClient returns nil when unconfigured: the registry then watches the
// host cluster only.
func NewClient(baseURL, apiKey string) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" || strings.TrimSpace(apiKey) == "" {
		return nil
	}
	return &Client{baseURL: baseURL, apiKey: apiKey, http: &http.Client{Timeout: 15 * time.Second}}
}

func (c *Client) ListClusters(ctx context.Context) ([]domain.RegisteredCluster, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/clusters", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kubeopera-api unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("kubeopera-api returned %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var body struct {
		Clusters []domain.RegisteredCluster `json:"clusters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decoding clusters: %w", err)
	}
	return body.Clusters, nil
}
