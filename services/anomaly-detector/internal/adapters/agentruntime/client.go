// Package agentruntime hands anomalies to agent-runtime's
// POST /internal/v1/anomalies (X-Internal-Key).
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

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/ports"
)

type Client struct {
	baseURL string
	key     string
	http    *http.Client
}

// New returns nil when baseURL or key is empty (hand-off off).
func New(baseURL, key string) *Client {
	baseURL, key = strings.TrimRight(strings.TrimSpace(baseURL), "/"), strings.TrimSpace(key)
	if baseURL == "" || key == "" {
		return nil
	}
	return &Client{baseURL: baseURL, key: key, http: &http.Client{Timeout: 15 * time.Second}}
}

type anomalyRequest struct {
	AnomalyID       string    `json:"anomaly_id"`
	ClusterID       string    `json:"cluster_id"`
	Namespace       string    `json:"namespace"`
	Resource        string    `json:"resource"`
	Metric          string    `json:"metric"`
	Value           float64   `json:"value"`
	Baseline        float64   `json:"baseline"`
	ZScore          float64   `json:"z_score"`
	Severity        string    `json:"severity"`
	Message         string    `json:"message,omitempty"`
	SuggestedAction string    `json:"suggested_action,omitempty"`
	DetectedAt      time.Time `json:"detected_at"`
}

func (c *Client) Investigate(ctx context.Context, ev *domain.AnomalyEvent, suggested domain.ActionType) (ports.Handoff, error) {
	body, _ := json.Marshal(anomalyRequest{
		AnomalyID: ev.ID, ClusterID: ev.ClusterID, Namespace: ev.Namespace, Resource: ev.Resource,
		Metric: ev.Metric, Value: ev.Value, Baseline: ev.Baseline, ZScore: ev.ZScore,
		Severity: string(ev.Severity), Message: ev.Message, SuggestedAction: string(suggested), DetectedAt: ev.DetectedAt,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/anomalies", bytes.NewReader(body))
	if err != nil {
		return ports.Handoff{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return ports.Handoff{}, fmt.Errorf("agent-runtime: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return ports.Handoff{}, fmt.Errorf("agent-runtime returned %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out ports.Handoff
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return ports.Handoff{}, fmt.Errorf("agent-runtime: %w", err)
	}
	return out, nil
}
