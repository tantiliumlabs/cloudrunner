// Package domain is the Agent Registry's catalogue: agents (each version an
// immutable definition and its A2A Agent Card), MCP servers and models.
package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrVersionTaken: a different definition is already published under
	// this version. A changed agent needs a new version.
	ErrVersionTaken = errors.New("this version is already published with a different definition")
	ErrInvalid      = errors.New("invalid")
)

// Definition is an agent's agent.yaml as its runtime publishes it. The
// registry keeps it whole; these are the fields it reads.
type Definition struct {
	ID          string      `json:"id"`
	Version     string      `json:"version"`
	Name        string      `json:"name"`
	Purpose     string      `json:"purpose"`
	Owner       string      `json:"owner"`
	Kind        string      `json:"kind"`
	Controller  string      `json:"controller,omitempty"`
	Status      string      `json:"status"`
	Runtime     string      `json:"runtime"`
	Interface   string      `json:"interface"`
	Aliases     []string    `json:"aliases,omitempty"`
	Scope       []string    `json:"scope"`
	Autonomy    string      `json:"autonomy"`
	Model       Model       `json:"model"`
	Limits      Limits      `json:"limits"`
	Tools       []ToolGrant `json:"tools"`
	TenantTools []string    `json:"tenant_tools,omitempty"`
	MCPServers  []string    `json:"mcp_servers,omitempty"`
	DelegatesTo []string    `json:"delegates_to"`
	Evals       Evals       `json:"evals"`
	UI          UI          `json:"ui,omitempty"`
	Digest      string      `json:"digest"`
}

type Model struct {
	Tier  string   `json:"tier"`
	Needs []string `json:"needs,omitempty"`
}

type Limits struct {
	MaxIterations int     `json:"max_iterations"`
	MaxTokens     int64   `json:"max_tokens,omitempty"`
	MaxCostUSD    float64 `json:"max_cost_usd,omitempty"`
	MaxDuration   string  `json:"max_duration,omitempty"`
}

type ToolGrant struct {
	Name   string `json:"name"`
	Access string `json:"access"`
}

type Evals struct {
	MinScore float64 `json:"min_score"`
}

type UI struct {
	Example string `json:"example,omitempty"`
}

// EvalSummary is what the publisher's deterministic suite found.
type EvalSummary struct {
	// Mode is how the suite ran: scripted (fixed model turns, checks the
	// runtime's plumbing) or live (real models).
	Mode      string  `json:"mode,omitempty"`
	Scenarios int     `json:"scenarios"`
	Passed    int     `json:"passed"`
	Score     float64 `json:"score"`
}

// AgentVersion is one published, immutable version of an agent.
type AgentVersion struct {
	Definition  Definition  `json:"definition"`
	Card        AgentCard   `json:"card"`
	Endpoint    string      `json:"endpoint,omitempty"`
	Eval        EvalSummary `json:"eval"`
	PublishedBy string      `json:"published_by"`
	PublishedAt time.Time   `json:"published_at"`
}

// Agent is an agent's catalogue entry: its current version in full.
type Agent struct {
	AgentVersion
	Versions []string `json:"versions"`
}

// Identity is the agent's workload identity.
func (d Definition) Identity() string { return "spiffe://tcr/agent/" + d.ID }

// HasScope reports whether the agent works in scope s.
func (d Definition) HasScope(s string) bool { return slices.Contains(d.Scope, s) }

var (
	idPattern     = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	semverPattern = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)
	statuses      = []string{"draft", "active", "deprecated"}
	scopes        = []string{"tenant", "platform"}
	accesses      = []string{"read", "change", "side-effect"}
)

// Validate checks what the registry relies on. The publisher's own loader
// checks the rest.
func (d Definition) Validate() error {
	switch {
	case !idPattern.MatchString(d.ID):
		return fmt.Errorf("%w: id %q", ErrInvalid, d.ID)
	case !semverPattern.MatchString(d.Version):
		return fmt.Errorf("%w: version %q must be MAJOR.MINOR.PATCH", ErrInvalid, d.Version)
	case d.Name == "" || d.Purpose == "" || d.Owner == "":
		return fmt.Errorf("%w: name, purpose and owner are required", ErrInvalid)
	case !slices.Contains(statuses, d.Status):
		return fmt.Errorf("%w: status %q", ErrInvalid, d.Status)
	case len(d.Scope) == 0:
		return fmt.Errorf("%w: scope is required", ErrInvalid)
	case !strings.HasPrefix(d.Digest, "sha256:"):
		return fmt.Errorf("%w: digest is required", ErrInvalid)
	}
	for _, s := range d.Scope {
		if !slices.Contains(scopes, s) {
			return fmt.Errorf("%w: scope %q", ErrInvalid, s)
		}
	}
	for _, t := range d.Tools {
		if t.Name == "" || !slices.Contains(accesses, t.Access) {
			return fmt.Errorf("%w: tool %q access %q", ErrInvalid, t.Name, t.Access)
		}
	}
	return nil
}

// NewerThan reports whether semver a is above b.
func NewerThan(a, b string) bool {
	pa, pb := parts(a), parts(b)
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parts(v string) [3]int {
	var out [3]int
	for i, p := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(p)
	}
	return out
}

// MCPServer is a server agents reach tools through.
type MCPServer struct {
	Name        string    `json:"name"`
	Endpoint    string    `json:"endpoint"`
	Owner       string    `json:"owner"`
	Scope       []string  `json:"scope"`
	Description string    `json:"description,omitempty"`
	Tools       []MCPTool `json:"tools"`
	PublishedBy string    `json:"published_by"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// MCPTool is one tool and what calling it can do.
type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Effect      string         `json:"effect"` // read, change or side-effect
	InputSchema map[string]any `json:"input_schema,omitempty"`
	// AgentOnly tools are offered to agents but not served over MCP.
	AgentOnly bool `json:"agent_only,omitempty"`
}

var serverName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Validate checks an MCP server entry.
func (m MCPServer) Validate() error {
	if !serverName.MatchString(m.Name) || m.Owner == "" {
		return fmt.Errorf("%w: name and owner are required", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, t := range m.Tools {
		if t.Name == "" || seen[t.Name] || !slices.Contains(accesses, t.Effect) {
			return fmt.Errorf("%w: tool %q (effect %q)", ErrInvalid, t.Name, t.Effect)
		}
		seen[t.Name] = true
	}
	return nil
}

// ModelEntry is a model agents may be routed to.
type ModelEntry struct {
	Ref          string   `json:"ref"` // provider/model
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	Tiers        []string `json:"tiers"`
	Capabilities []string `json:"capabilities,omitempty"`
	// Price is USD per million tokens, when known.
	InputPrice  float64   `json:"input_usd_per_mtok,omitempty"`
	OutputPrice float64   `json:"output_usd_per_mtok,omitempty"`
	Regions     []string  `json:"regions,omitempty"`
	Status      string    `json:"status"` // approved or blocked
	PublishedBy string    `json:"published_by"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Validate checks a model entry and fills Provider and Model from Ref.
func (m *ModelEntry) Validate() error {
	provider, model, ok := strings.Cut(m.Ref, "/")
	if !ok || provider == "" || model == "" {
		return fmt.Errorf("%w: ref %q must be provider/model", ErrInvalid, m.Ref)
	}
	m.Provider, m.Model = provider, model
	if m.Status == "" {
		m.Status = "approved"
	}
	if m.Status != "approved" && m.Status != "blocked" {
		return fmt.Errorf("%w: status %q", ErrInvalid, m.Status)
	}
	return nil
}
