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

// WebhookNotifier POSTs a JSON payload to a generic HTTP endpoint.
// Useful for custom integrations (Teams, custom alerting pipelines, etc.).
type WebhookNotifier struct {
	url    string
	secret string // sent as X-Webhook-Secret header when non-empty
	client *http.Client
}

// NewWebhookNotifier creates a notifier for the given endpoint URL.
// Returns nil when url is empty.
func NewWebhookNotifier(url, secret string) *WebhookNotifier {
	if url == "" {
		return nil
	}
	return &WebhookNotifier{
		url:    url,
		secret: secret,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// webhookPayload is the JSON body sent to the generic webhook endpoint.
type webhookPayload struct {
	EventType  string    `json:"event_type"` // "incident.created"|"incident.updated"|"incident.resolved"
	IncidentID string    `json:"incident_id"`
	ClusterID  string    `json:"cluster_id"`
	Title      string    `json:"title"`
	Severity   string    `json:"severity"`
	Status     string    `json:"status"`
	Category   string    `json:"category"`
	Namespace  string    `json:"namespace"`
	Service    string    `json:"affected_service"`
	Message    string    `json:"message"`
	OccurredAt time.Time `json:"occurred_at"`
}

// Notify sends the incident payload to the configured webhook URL.
func (n *WebhookNotifier) Notify(ctx context.Context, inc *domain.Incident, message string) error {
	if n == nil {
		return nil
	}

	eventType := "incident.updated"
	switch inc.Status {
	case domain.StatusOpen:
		eventType = "incident.created"
	case domain.StatusResolved:
		eventType = "incident.resolved"
	}

	p := webhookPayload{
		EventType:  eventType,
		IncidentID: inc.ID,
		ClusterID:  inc.ClusterID,
		Title:      inc.Title,
		Severity:   string(inc.Severity),
		Status:     string(inc.Status),
		Category:   string(inc.Category),
		Namespace:  inc.Namespace,
		Service:    inc.AffectedService,
		Message:    message,
		OccurredAt: time.Now().UTC(),
	}

	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if n.secret != "" {
		req.Header.Set("X-Webhook-Secret", n.secret)
	}

	resp, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("webhook post: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned %d", resp.StatusCode)
	}
	return nil
}
