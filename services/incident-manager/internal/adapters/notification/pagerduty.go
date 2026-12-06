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

const pdEventsURL = "https://events.pagerduty.com/v2/enqueue"

// PagerDutyNotifier sends alerts to PagerDuty via the Events API v2.
type PagerDutyNotifier struct {
	integrationKey string
	client         *http.Client
}

// NewPagerDutyNotifier creates a notifier for the given PagerDuty integration key.
// Returns nil when integrationKey is empty.
func NewPagerDutyNotifier(integrationKey string) *PagerDutyNotifier {
	if integrationKey == "" {
		return nil
	}
	return &PagerDutyNotifier{
		integrationKey: integrationKey,
		client:         &http.Client{Timeout: 10 * time.Second},
	}
}

// Notify triggers or resolves a PagerDuty incident. Does nothing if n is nil.
func (n *PagerDutyNotifier) Notify(ctx context.Context, inc *domain.Incident, message string) error {
	if n == nil {
		return nil
	}

	action := "trigger"
	if inc.Status == domain.StatusResolved {
		action = "resolve"
	}

	payload := map[string]interface{}{
		"routing_key":  n.integrationKey,
		"event_action": action,
		"dedup_key":    inc.ID,
		"payload": map[string]interface{}{
			"summary":   fmt.Sprintf("[%s] %s", inc.Severity, inc.Title),
			"source":    inc.ClusterID,
			"severity":  pdSeverity(inc.Severity),
			"timestamp": inc.CreatedAt.Format(time.RFC3339),
			"custom_details": map[string]string{
				"incident_id":      inc.ID,
				"cluster_id":       inc.ClusterID,
				"namespace":        inc.Namespace,
				"category":         string(inc.Category),
				"affected_service": inc.AffectedService,
				"status":           string(inc.Status),
				"message":          message,
			},
		},
		"links": []map[string]string{
			{
				"href": fmt.Sprintf("https://kubeopera.io/incidents/%s", inc.ID),
				"text": "View in KubeOpera",
			},
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal pagerduty payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pdEventsURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("pagerduty request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("pagerduty post: %w", err)
	}
	defer resp.Body.Close()

	// 202 Accepted is the success response from PagerDuty Events API v2.
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("pagerduty returned %d", resp.StatusCode)
	}
	return nil
}

func pdSeverity(s domain.Severity) string {
	switch s {
	case domain.SeverityCritical:
		return "critical"
	case domain.SeverityHigh:
		return "error"
	case domain.SeverityMedium:
		return "warning"
	default:
		return "info"
	}
}
