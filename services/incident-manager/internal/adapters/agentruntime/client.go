// Package agentruntime asks agent-runtime to investigate an app incident
// with its POST /internal/v1/anomalies (X-Internal-Key).
package agentruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

type Client struct {
	baseURL string
	key     string
	http    *http.Client
}

// New returns nil when baseURL or key is empty: no runs are started then.
func New(baseURL, key string) *Client {
	baseURL, key = strings.TrimRight(strings.TrimSpace(baseURL), "/"), strings.TrimSpace(key)
	if baseURL == "" || key == "" {
		return nil
	}
	return &Client{baseURL: baseURL, key: key, http: &http.Client{Timeout: 10 * time.Second}}
}

func (c *Client) Investigate(ctx context.Context, in ports.Investigation) (ports.InvestigationResult, error) {
	var out ports.InvestigationResult
	body, err := json.Marshal(map[string]any{
		"anomaly_id": in.ID, "namespace": in.Namespace, "resource": in.AppName, "metric": in.Metric,
		"severity": in.Severity, "message": in.Message, "detected_at": in.DetectedAt,
	})
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/anomalies", bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return out, fmt.Errorf("agent-runtime: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return out, fmt.Errorf("agent-runtime returned %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var res struct {
		Status string `json:"status"`
		RunID  string `json:"run_id"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return out, fmt.Errorf("agent-runtime: %w", err)
	}
	return ports.InvestigationResult{Status: res.Status, RunID: res.RunID, Reason: res.Reason}, nil
}
