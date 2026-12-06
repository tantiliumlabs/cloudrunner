package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
)

// SlackNotifier sends Slack webhook messages for incident alerts.
type SlackNotifier struct {
	webhookURL string
	client     *http.Client
}

// NewSlackNotifier creates a notifier for the given Slack incoming webhook URL.
// Returns nil when webhookURL is empty.
func NewSlackNotifier(webhookURL string) *SlackNotifier {
	if webhookURL == "" {
		return nil
	}
	return &SlackNotifier{
		webhookURL: webhookURL,
		client:     &http.Client{Timeout: 10 * time.Second},
	}
}

// Notify sends a Slack message. Does nothing (no error) if n is nil.
func (n *SlackNotifier) Notify(ctx context.Context, inc *domain.Incident, message string) error {
	if n == nil {
		return nil
	}

	color := severityColor(inc.Severity)
	payload := map[string]interface{}{
		"attachments": []map[string]interface{}{
			{
				"color": color,
				"title": fmt.Sprintf("[%s] %s", inc.Severity, inc.Title),
				"text":  message,
				"fields": []map[string]string{
					{"title": "Cluster", "value": inc.ClusterID, "short": "true"},
					{"title": "Namespace", "value": inc.Namespace, "short": "true"},
					{"title": "Status", "value": string(inc.Status), "short": "true"},
					{"title": "Category", "value": string(inc.Category), "short": "true"},
				},
				"footer": "KubeOpera Incident Manager",
				"ts":     fmt.Sprintf("%d", inc.CreatedAt.Unix()),
			},
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal slack payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.webhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("slack request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("slack post: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("slack webhook returned %d", resp.StatusCode)
	}
	return nil
}

func severityColor(s domain.Severity) string {
	switch s {
	case domain.SeverityCritical:
		return "#FF0000"
	case domain.SeverityHigh:
		return "#FF6600"
	case domain.SeverityMedium:
		return "#FFCC00"
	default:
		return "#36A64F"
	}
}
