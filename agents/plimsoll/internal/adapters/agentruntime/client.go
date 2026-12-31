// Package agentruntime asks the capacity-reviewer agent, which runs in
// agent-runtime: model calls stay in the AI layer, where they are metered
// and held to the platform's spending limits.
package agentruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/servicetoken"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// Agent is the agent's ID (agent-runtime/agents/capacity-reviewer).
const Agent = "capacity-reviewer"

// Client implements ports.Reviewer.
type Client struct {
	base  string
	token *servicetoken.Source
	http  *http.Client
}

// New returns nil when base is empty: then only people review.
func New(base, secret string) *Client {
	if base = strings.TrimRight(strings.TrimSpace(base), "/"); base == "" {
		return nil
	}
	return &Client{base: base, token: servicetoken.New(secret), http: &http.Client{Timeout: 10 * time.Second}}
}

// Ask starts a run and returns its ID. With only, the agent's tools can read
// nothing but this cluster's data, so what it writes is safe to show to the
// cluster's tenant.
func (c *Client) Ask(ctx context.Context, cluster string, only bool, prompt string) (string, error) {
	var out struct {
		RunID string `json:"run_id"`
	}
	in := map[string]string{"agent_type": Agent, "cluster_id": cluster, "prompt": prompt}
	if only {
		in["target_namespace"] = cluster
	}
	err := c.do(ctx, http.MethodPost, "/api/v1/runs", in, &out)
	if err == nil && out.RunID == "" {
		err = errors.New("agent-runtime returned no run ID")
	}
	return out.RunID, err
}

// Answer reads a run's answer.
func (c *Client) Answer(ctx context.Context, run string) (ports.AgentAnswer, error) {
	var out struct {
		Status  string `json:"status"`
		Summary string `json:"summary"`
		Model   string `json:"model"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(run), nil, &out); err != nil {
		return ports.AgentAnswer{}, err
	}
	return ports.AgentAnswer{Done: out.Status == "completed" || out.Status == "failed", Failed: out.Status == "failed",
		Text: out.Summary, Model: out.Model}, nil
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	tok, err := c.token.Token()
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("agent-runtime: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("agent-runtime %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}
