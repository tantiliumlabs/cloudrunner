// Package prometheus provides a minimal Prometheus HTTP API client used to
// poll per-workload resource usage for forecasting (see internal/adapters/collector).
package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL:    baseURL,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// Sample is one labeled series value from an instant query.
type Sample struct {
	Labels map[string]string
	Value  float64
}

type queryResponse struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]interface{}    `json:"value"` // [timestamp, value_string]
		} `json:"result"`
	} `json:"data"`
}

// QueryInstant runs a PromQL instant query and returns one Sample per series
// in the result vector.
func (c *Client) QueryInstant(ctx context.Context, query string) ([]Sample, error) {
	u, err := url.Parse(c.baseURL + "/api/v1/query")
	if err != nil {
		return nil, fmt.Errorf("prometheus url: %w", err)
	}
	q := u.Query()
	q.Set("query", query)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("prometheus request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("prometheus query: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("prometheus read body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus query failed: %s: %s", resp.Status, string(body))
	}

	var pr queryResponse
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, fmt.Errorf("prometheus parse: %w", err)
	}
	if pr.Status != "success" {
		return nil, fmt.Errorf("prometheus query status: %s", pr.Status)
	}

	samples := make([]Sample, 0, len(pr.Data.Result))
	for _, r := range pr.Data.Result {
		val := 0.0
		if len(r.Value) == 2 {
			if s, ok := r.Value[1].(string); ok {
				val, _ = strconv.ParseFloat(s, 64)
			}
		}
		samples = append(samples, Sample{Labels: r.Metric, Value: val})
	}
	return samples, nil
}
