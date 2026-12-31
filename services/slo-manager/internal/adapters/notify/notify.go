// Package notify sends on-call alerts by email (through a notification
// service or SMTP) and to a Slack incoming webhook.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var client = &http.Client{Timeout: 8 * time.Second}

func post(ctx context.Context, url string, payload any, headers map[string]string) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		if value != "" {
			req.Header.Set(name, value)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Email sends through a notification service's POST {base}/send
// (the zenia contract).
type Email struct {
	BaseURL string
	APIKey  string // this service's Xenia key, sent as X-API-Key
	To      []string
}

func (e Email) Notify(ctx context.Context, subject, body string) error {
	var errs []error
	for _, to := range e.To {
		err := post(ctx, strings.TrimRight(e.BaseURL, "/")+"/send", map[string]any{
			"type": "EMAIL", "recipient": to, "subject": subject, "content": body,
			"metadata": map[string]any{"source": "slo-manager", "kind": "slo_burn"},
		}, map[string]string{"X-API-Key": strings.TrimSpace(e.APIKey)})
		if err != nil {
			errs = append(errs, fmt.Errorf("email %s: %w", to, err))
		}
	}
	return errors.Join(errs...)
}

// EmailSender is satisfied by smtpmail.Sender.
type EmailSender interface {
	SendEmail(ctx context.Context, to, subject, body, kind string) error
}

// SMTPEmail sends to each recipient through an EmailSender (SMTP).
type SMTPEmail struct {
	Sender EmailSender
	To     []string
}

func (e SMTPEmail) Notify(ctx context.Context, subject, body string) error {
	var errs []error
	for _, to := range e.To {
		if err := e.Sender.SendEmail(ctx, to, subject, body, "slo_burn"); err != nil {
			errs = append(errs, fmt.Errorf("email %s: %w", to, err))
		}
	}
	return errors.Join(errs...)
}

// Slack posts to an incoming webhook.
type Slack struct{ WebhookURL string }

func (s Slack) Notify(ctx context.Context, subject, body string) error {
	if err := post(ctx, s.WebhookURL, map[string]string{"text": "*" + subject + "*\n" + body}, nil); err != nil {
		return fmt.Errorf("slack: %w", err)
	}
	return nil
}

// Notifier is anything that tells on-call.
type Notifier interface {
	Notify(ctx context.Context, subject, body string) error
}

// All sends to every notifier and joins their errors.
type All []Notifier

func (a All) Notify(ctx context.Context, subject, body string) error {
	var errs []error
	for _, n := range a {
		if err := n.Notify(ctx, subject, body); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
