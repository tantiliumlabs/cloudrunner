package callback

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// Client calls kubeopera-api to update CloudSpace status after vCluster provisioning.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient() *Client {
	baseURL := strings.TrimRight(os.Getenv("KUBEOPERA_API_BASE_URL"), "/")
	if baseURL == "" {
		baseURL = "http://kubeopera-api:8080"
	}
	return &Client{
		baseURL:    baseURL,
		httpClient: &http.Client{Timeout: 10 * time.Second},
	}
}

type CloudSpaceUpdate struct {
	VClusterID      string `json:"vcluster_id"`
	Namespace       string `json:"namespace"`
	KubeconfigSecret string `json:"kubeconfig_secret"`
	Status          string `json:"status"`
}

// UpdateCloudSpace patches a CloudSpace record in kubeopera-api with the
// provisioned vCluster details so the frontend can show the correct status
// and the app-advisor-srv can connect to the vCluster.
func (c *Client) UpdateCloudSpace(ctx context.Context, cloudSpaceID string, update CloudSpaceUpdate) error {
	if c.baseURL == "" || cloudSpaceID == "" {
		return nil // no-op if not configured — CloudSpace will be updated on next re-login
	}

	body, err := json.Marshal(update)
	if err != nil {
		return fmt.Errorf("marshal update: %w", err)
	}

	url := fmt.Sprintf("%s/api/v1/cloudspaces/%s", c.baseURL, cloudSpaceID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	// Use the internal service token for authentication when calling kubeopera-api
	if token := os.Getenv("INTERNAL_SERVICE_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("PATCH %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("kubeopera-api returned %d for cloudspace %s update", resp.StatusCode, cloudSpaceID)
	}
	return nil
}
