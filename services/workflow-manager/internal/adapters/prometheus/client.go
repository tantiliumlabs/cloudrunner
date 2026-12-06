// Package prometheus implements ports.Metrics on Prometheus's HTTP API
// (the in-cluster kube-prometheus-stack): canary analysis reads Knative's
// queue-proxy request metrics with it.
package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	base string
	http *http.Client
}

func New(baseURL string) *Client {
	return &Client{base: strings.TrimRight(baseURL, "/"), http: &http.Client{Timeout: 15 * time.Second}}
}

func (c *Client) Query(ctx context.Context, promql string) (float64, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/v1/query?query="+url.QueryEscape(promql), nil)
	if err != nil {
		return 0, false, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, false, fmt.Errorf("prometheus unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return 0, false, fmt.Errorf("prometheus returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return parseInstant(raw)
}

// parseInstant reads the first sample of an instant-query response.
func parseInstant(raw []byte) (float64, bool, error) {
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return 0, false, fmt.Errorf("prometheus response: %w", err)
	}
	if body.Status != "success" {
		return 0, false, fmt.Errorf("prometheus query failed: %s", body.Error)
	}
	var pair []interface{}
	switch body.Data.ResultType {
	case "vector":
		var samples []struct {
			Value []interface{} `json:"value"`
		}
		if err := json.Unmarshal(body.Data.Result, &samples); err != nil {
			return 0, false, err
		}
		if len(samples) == 0 {
			return 0, false, nil
		}
		pair = samples[0].Value
	case "scalar":
		if err := json.Unmarshal(body.Data.Result, &pair); err != nil {
			return 0, false, err
		}
	default:
		return 0, false, fmt.Errorf("unexpected result type %q", body.Data.ResultType)
	}
	if len(pair) != 2 {
		return 0, false, nil
	}
	s, _ := pair[1].(string)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false, nil // e.g. 0/0 with no traffic: no usable value
	}
	return v, true, nil
}
