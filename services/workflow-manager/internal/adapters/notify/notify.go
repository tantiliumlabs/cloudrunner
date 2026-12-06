// Package notify delivers run notifications to Slack (incoming webhooks)
// and PagerDuty (Events API v2).
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

type Sender struct {
	http         *http.Client
	pagerDutyURL string
}

func New() *Sender {
	return &Sender{http: &http.Client{Timeout: 15 * time.Second}, pagerDutyURL: "https://events.pagerduty.com/v2/enqueue"}
}

// WithPagerDutyURL is for tests.
func (s *Sender) WithPagerDutyURL(u string) *Sender {
	s.pagerDutyURL = u
	return s
}

func summary(m ports.NotificationMessage) string {
	if m.Phase == "Succeeded" {
		return fmt.Sprintf("Data pipeline %s succeeded (%s)", m.Pipeline, m.Duration.Round(time.Second))
	}
	out := fmt.Sprintf("Data pipeline %s %s", m.Pipeline, strings.ToLower(m.Phase))
	if m.FailedStep != "" {
		out += " at step " + m.FailedStep
	}
	if m.Reason != "" {
		out += ": " + m.Reason
	}
	if len(out) > 1000 {
		out = out[:1000] + "…"
	}
	return out
}

func (s *Sender) Slack(ctx context.Context, webhookURL string, m ports.NotificationMessage) error {
	u, err := url.Parse(webhookURL)
	if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Host, "slack.com") {
		return fmt.Errorf("the Slack webhook URL must be an https://hooks.slack.com/... address")
	}
	icon := ":x:"
	if m.Phase == "Succeeded" {
		icon = ":white_check_mark:"
	}
	text := fmt.Sprintf("%s %s\nRun `%s`", icon, summary(m), m.Run)
	if m.URL != "" {
		text += fmt.Sprintf(" — <%s|open in Tantilium>", m.URL)
	}
	return s.post(ctx, webhookURL, map[string]interface{}{"text": text})
}

func (s *Sender) PagerDuty(ctx context.Context, routingKey string, m ports.NotificationMessage, resolve bool) error {
	event := map[string]interface{}{
		"routing_key":  routingKey,
		"event_action": "trigger",
		"dedup_key":    m.DedupKey,
		"payload": map[string]interface{}{
			"summary":   summary(m),
			"source":    "kubeopera",
			"severity":  "error",
			"component": m.Pipeline,
			"group":     "data-pipelines",
			"custom_details": map[string]interface{}{
				"run": m.Run, "phase": m.Phase, "failed_step": m.FailedStep, "reason": m.Reason, "tenant": m.TenantID,
			},
		},
	}
	if resolve {
		event = map[string]interface{}{"routing_key": routingKey, "event_action": "resolve", "dedup_key": m.DedupKey}
	} else if m.URL != "" {
		event["links"] = []interface{}{map[string]interface{}{"href": m.URL, "text": "Open in Tantilium"}}
	}
	return s.post(ctx, s.pagerDutyURL, event)
}

func (s *Sender) post(ctx context.Context, u string, body interface{}) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
