// Package kubeopera implements ports.AppDeployer against kubeopera-api's
// internal CI/CD routes (/internal/v1/tenants/{tenantId}/apps/{appId}/...),
// so a pipeline deploys through KubeOpera's own GitOps path: KubeOperaApp
// CR -> app-controller -> config repo -> Flux in the app's vCluster.
package kubeopera

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient returns nil when unconfigured (pipeline deploys then fail
// with a clear "not configured" error).
func NewClient(baseURL, apiKey string) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" || apiKey == "" {
		return nil
	}
	return &Client{baseURL: baseURL, apiKey: apiKey, httpClient: &http.Client{Timeout: 20 * time.Second}}
}

func (c *Client) appPath(tenantID, appID, suffix string) string {
	return fmt.Sprintf("%s/internal/v1/tenants/%s/apps/%s/%s", c.baseURL, url.PathEscape(tenantID), url.PathEscape(appID), suffix)
}

func (c *Client) do(req *http.Request) (int, []byte, error) {
	req.Header.Set("X-Api-Key", c.apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("kubeopera-api unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, body, nil
}

func errorMessage(body []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil && e.Message != "" {
		return e.Message
	}
	return strings.TrimSpace(string(body))
}

func (c *Client) SetAppImage(ctx context.Context, tenantID, appID, image, runID string) (int64, error) {
	payload, _ := json.Marshal(map[string]string{"image": image, "run_id": runID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.appPath(tenantID, appID, "image"), bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	status, body, err := c.do(req)
	if err != nil {
		return 0, err
	}
	switch {
	case status == http.StatusConflict:
		return 0, fmt.Errorf("%w: %s", ports.ErrAppNotReady, errorMessage(body))
	case status == http.StatusNotFound:
		return 0, ports.ErrAppNotFound
	case status >= 300:
		return 0, fmt.Errorf("kubeopera-api set image returned %d: %s", status, errorMessage(body))
	}
	var out struct {
		Generation int64 `json:"generation"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("decode set image response: %w", err)
	}
	return out.Generation, nil
}

func (c *Client) Rollout(ctx context.Context, tenantID, appID, image string, generation int64) (*ports.AppRollout, error) {
	q := url.Values{"image": {image}, "generation": {strconv.FormatInt(generation, 10)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.appPath(tenantID, appID, "rollout")+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	status, body, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, ports.ErrAppNotFound
	}
	if status >= 300 {
		return nil, fmt.Errorf("kubeopera-api rollout returned %d: %s", status, errorMessage(body))
	}
	var out ports.AppRollout
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode rollout response: %w", err)
	}
	return &out, nil
}
