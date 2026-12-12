// Package registry publishes this runtime's agents, tool catalogue and models
// to the Agent Registry when a release starts.
//
// Each agent version is published once: the registry keeps it unchanged and
// refuses a different definition under the same version. The runtime signs in
// with its own Kubernetes service account token, minted for the registry's
// audience, so it holds no registry key.
package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	agentdefs "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/agents"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/ai/tools"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// ErrVersionTaken means an agent changed without a version bump.
var ErrVersionTaken = errors.New("agent changed without a new version")

// EvalSummary is an agent's deterministic eval result in this build.
type EvalSummary struct {
	Mode      string `json:"mode"`
	Scenarios int    `json:"scenarios"`
	Passed    int    `json:"passed"`
}

// Agent is one agent to publish.
type Agent struct {
	Definition *agentdefs.Definition
	Endpoint   string
	Eval       EvalSummary
}

// MCPTool is a tool of the runtime's MCP server, as the registry lists it.
type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Effect      string          `json:"effect"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	AgentOnly   bool            `json:"agent_only,omitempty"`
}

// MCPServer is the runtime's tool catalogue.
type MCPServer struct {
	Name        string    `json:"name"`
	Endpoint    string    `json:"endpoint"`
	Owner       string    `json:"owner"`
	Scope       []string  `json:"scope"`
	Description string    `json:"description"`
	Tools       []MCPTool `json:"tools"`
}

// Model is a model a tier routes to.
type Model struct {
	Ref         string   `json:"ref"`
	Tiers       []string `json:"tiers"`
	InputPrice  float64  `json:"input_usd_per_mtok,omitempty"`
	OutputPrice float64  `json:"output_usd_per_mtok,omitempty"`
}

// Catalogue is everything one release publishes.
type Catalogue struct {
	Agents []Agent
	Server MCPServer
	Models []Model
}

// ToolCatalogue describes the runtime's built-in tools. Tools that change
// things and agent-only tools are listed but marked: the MCP endpoint serves
// only the read tools.
func ToolCatalogue(endpoint string, catalogue []llm.Tool) MCPServer {
	s := MCPServer{
		Name: "platform-tools", Endpoint: endpoint, Owner: "Platform SRE", Scope: []string{"tenant", "platform"},
		Description: "The platform's built-in agent tools: cluster health, cost, metrics, security, incidents, nodes, apps and the change tools behind approvals.",
	}
	for _, t := range catalogue {
		spec := t.Spec()
		effect := "read"
		switch {
		case tools.IsWriteTool(spec.Name) || t.Effect() == llm.EffectWrite:
			effect = "change"
		case t.Effect() == llm.EffectSideEffect:
			effect = "side-effect"
		}
		s.Tools = append(s.Tools, MCPTool{Name: spec.Name, Description: spec.Description, Effect: effect, InputSchema: spec.Schema,
			AgentOnly: effect != "read" || tools.AgentOnlyTools[spec.Name]})
	}
	return s
}

// Publisher sends the catalogue to the registry.
type Publisher struct {
	base      string
	tokenFile string
	client    *http.Client
}

// New returns a publisher for the registry at base, signing in with the token
// in tokenFile (re-read on every call, as the kubelet rotates it).
func New(base, tokenFile string) *Publisher {
	return &Publisher{base: strings.TrimRight(base, "/"), tokenFile: tokenFile, client: &http.Client{Timeout: 15 * time.Second}}
}

// Publish sends every entry. It returns ErrVersionTaken (wrapped) when an
// agent changed without a version bump; other errors are worth retrying.
func (p *Publisher) Publish(ctx context.Context, c Catalogue) error {
	var errs []error
	for _, a := range c.Agents {
		d := a.Definition
		body := map[string]any{"definition": d, "endpoint": a.Endpoint, "eval": a.Eval}
		path := fmt.Sprintf("/internal/v1/agents/%s/versions/%s", url.PathEscape(d.ID), url.PathEscape(d.Version))
		if err := p.put(ctx, path, body); err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", d.ID, d.Version, err))
		}
	}
	if err := p.put(ctx, "/internal/v1/mcp-servers/"+url.PathEscape(c.Server.Name), c.Server); err != nil {
		errs = append(errs, fmt.Errorf("mcp server %s: %w", c.Server.Name, err))
	}
	if err := p.put(ctx, "/internal/v1/models", map[string]any{"models": c.Models}); err != nil {
		errs = append(errs, fmt.Errorf("models: %w", err))
	}
	return errors.Join(errs...)
}

// Run publishes in the background until it succeeds, retrying with backoff
// while the registry is unreachable. A version that changed without a bump
// is not retried: it is logged as an error for the release to fix.
func (p *Publisher) Run(ctx context.Context, c Catalogue) {
	wait := 5 * time.Second
	for {
		err := p.Publish(ctx, c)
		if err == nil {
			slog.Info("published to the agent registry", "agents", len(c.Agents), "tools", len(c.Server.Tools), "models", len(c.Models))
			return
		}
		if errors.Is(err, ErrVersionTaken) {
			slog.Error("agent registry refused a changed agent: bump its version in agents/<id>/agent.yaml", "err", err)
			return
		}
		slog.Warn("agent registry publish failed; retrying", "err", err, "in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, 5*time.Minute)
	}
}

func (p *Publisher) put(ctx context.Context, path string, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	token, err := os.ReadFile(p.tokenFile)
	if err != nil {
		return fmt.Errorf("read registry token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, p.base+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch {
	case resp.StatusCode == http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrVersionTaken, strings.TrimSpace(string(msg)))
	case resp.StatusCode >= 300:
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
