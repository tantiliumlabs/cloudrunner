// Package xenia sends email through Xenia, the platform's notification
// service (POST {base}/send, queued and delivered by that service).
package xenia

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Notifier sends plain-text emails.
type Notifier struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

// WithAPIKey sets the key sent as X-API-Key: Xenia requires each caller's own.
func (n *Notifier) WithAPIKey(key string) *Notifier {
	n.apiKey = strings.TrimSpace(key)
	return n
}

func NewNotifier(baseURL string) *Notifier {
	return &Notifier{baseURL: strings.TrimRight(baseURL, "/"), client: &http.Client{Timeout: 8 * time.Second}}
}

func (n *Notifier) SendEmail(ctx context.Context, to, subject, body, kind string) error {
	payload, err := json.Marshal(map[string]any{
		"type": "EMAIL", "recipient": to, "subject": subject, "content": body,
		"metadata": map[string]any{"source": "kubeopera-api", "kind": kind},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.baseURL+"/send", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if n.apiKey != "" {
		req.Header.Set("X-API-Key", n.apiKey)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("xenia: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("xenia: status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
