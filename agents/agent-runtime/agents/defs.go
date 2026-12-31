// Package agentdefs holds every agent's definition: one folder per agent with
// agent.yaml, prompt.md and evals/. They are embedded in the binary, loaded at
// start, and published to the Agent Registry. Nothing else lists agents.
package agentdefs

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// MinActiveScenarios is the smallest eval suite a run agent may leave draft with.
const MinActiveScenarios = 10

//go:embed */agent.yaml */prompt.md */evals/*.json
var files embed.FS

// Definition is one agent, as its agent.yaml describes it.
type Definition struct {
	ID      string `yaml:"id" json:"id"`
	Version string `yaml:"version" json:"version"`
	Name    string `yaml:"name" json:"name"`
	Purpose string `yaml:"purpose" json:"purpose"`
	Owner   string `yaml:"owner" json:"owner"`
	// Kind is llm-agent; Controller names a deterministic service the agent
	// works over, such as plimsoll for node-operations.
	Kind       string `yaml:"kind" json:"kind"`
	Controller string `yaml:"controller,omitempty" json:"controller,omitempty"`
	// Status is draft until the agent's eval suite meets the bar, then active.
	Status string `yaml:"status" json:"status"`
	// Runtime is what hosts it: agent-core, or kubeopera-web for the support
	// chat until it moves.
	Runtime string `yaml:"runtime" json:"runtime"`
	// Interface is run (a stored, queued run) or chat (a conversation).
	Interface string `yaml:"interface" json:"interface"`
	// Aliases are earlier IDs still accepted from callers and old records.
	Aliases     []string    `yaml:"aliases" json:"aliases,omitempty"`
	Scope       []string    `yaml:"scope" json:"scope"`
	Autonomy    string      `yaml:"autonomy" json:"autonomy"`
	Model       Model       `yaml:"model" json:"model"`
	Limits      Limits      `yaml:"limits" json:"limits"`
	Tools       []ToolGrant `yaml:"tools" json:"tools"`
	TenantTools []string    `yaml:"tenant_tools,omitempty" json:"tenant_tools,omitempty"`
	// MCPServers grants the read-only tools of these external MCP servers
	// (MCP_SERVERS), by the server's name.
	MCPServers  []string `yaml:"mcp_servers,omitempty" json:"mcp_servers,omitempty"`
	DelegatesTo []string `yaml:"delegates_to" json:"delegates_to"`
	Evals       Evals    `yaml:"evals" json:"evals"`
	UI          UI       `yaml:"ui,omitempty" json:"ui,omitempty"`

	// Loaded from the folder, not agent.yaml.
	Prompt    string          `yaml:"-" json:"-"`
	Scenarios []ScenarioFile  `yaml:"-" json:"-"`
	Digest    string          `yaml:"-" json:"digest"`
	toolIndex map[string]bool `yaml:"-"`
}

// Model asks for a capability, never a model ID.
type Model struct {
	Tier  string   `yaml:"tier" json:"tier"`
	Needs []string `yaml:"needs" json:"needs,omitempty"`
}

// Limits bound one run or answer. Only max_iterations is required; an unset
// limit is not enforced (a run's time is still bounded by AGENT_RUN_TIMEOUT
// per attempt).
type Limits struct {
	MaxIterations int `yaml:"max_iterations" json:"max_iterations"`
	// MaxTokens bounds the tokens of all the run's model calls (input,
	// output and cache), across attempts and fallbacks.
	MaxTokens int64 `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	// MaxCostUSD bounds what the run's model calls cost.
	MaxCostUSD float64 `yaml:"max_cost_usd,omitempty" json:"max_cost_usd,omitempty"`
	// MaxDuration bounds the run from its start to its end, across
	// attempts, as a Go duration ("15m").
	MaxDuration string `yaml:"max_duration,omitempty" json:"max_duration,omitempty"`
}

// Duration is MaxDuration parsed; 0 when unset.
func (l Limits) Duration() time.Duration {
	d, _ := time.ParseDuration(l.MaxDuration)
	return d
}

// ToolGrant is one tool the agent may use and what using it can do.
type ToolGrant struct {
	Name   string `yaml:"name" json:"name"`
	Access string `yaml:"access" json:"access"` // read, change or side-effect
}

// Evals is the agent's release bar.
type Evals struct {
	MinScore float64 `yaml:"min_score" json:"min_score"`
}

// UI holds text the web app shows.
type UI struct {
	Example string `yaml:"example,omitempty" json:"example,omitempty"`
}

// ScenarioFile is one file from the agent's evals/ folder.
type ScenarioFile struct {
	Name string
	Data []byte
}

// Access values.
const (
	AccessRead       = "read"
	AccessChange     = "change"
	AccessSideEffect = "side-effect"
)

// ToolNames lists the agent's tools in agent.yaml order.
func (d *Definition) ToolNames() []string {
	out := make([]string, len(d.Tools))
	for i, t := range d.Tools {
		out[i] = t.Name
	}
	return out
}

// HasTool reports whether agent.yaml grants the tool.
func (d *Definition) HasTool(name string) bool { return d.toolIndex[name] }

// HasScope reports whether the agent works in the scope (tenant or platform).
func (d *Definition) HasScope(s string) bool { return slices.Contains(d.Scope, s) }

// SPIFFEID is the agent's workload identity.
func (d *Definition) SPIFFEID() string { return "spiffe://tcr/agent/" + d.ID }

var (
	idPattern     = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	semverPattern = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)
	allowed       = map[string][]string{
		"kind":      {"llm-agent"},
		"status":    {"draft", "active", "deprecated"},
		"runtime":   {"agent-core", "kubeopera-web"},
		"interface": {"run", "chat"},
		"autonomy":  {"observe", "propose", "act"},
		"tier":      {"fast", "standard", "deep"},
		"scope":     {"tenant", "platform"},
		"access":    {AccessRead, AccessChange, AccessSideEffect},
	}
)

func oneOf(field, v string) error {
	if !slices.Contains(allowed[field], v) {
		return fmt.Errorf("%s %q is not one of %s", field, v, strings.Join(allowed[field], ", "))
	}
	return nil
}

var (
	loadOnce sync.Once
	loaded   []*Definition
	loadErr  error
)

// All returns every agent, sorted by ID. The embedded folders are checked
// once; a broken definition fails every call.
func All() ([]*Definition, error) {
	loadOnce.Do(func() { loaded, loadErr = load(files) })
	return loaded, loadErr
}

// MustAll is All for start-up, where a broken definition is fatal.
func MustAll() []*Definition {
	defs, err := All()
	if err != nil {
		panic("agentdefs: " + err.Error())
	}
	return defs
}

// Lookup finds an agent by its ID or one of its aliases.
func Lookup(idOrAlias string) (*Definition, bool) {
	defs, err := All()
	if err != nil {
		return nil, false
	}
	for _, d := range defs {
		if d.ID == idOrAlias || slices.Contains(d.Aliases, idOrAlias) {
			return d, true
		}
	}
	return nil, false
}

func load(fsys fs.FS) ([]*Definition, error) {
	dirs, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []*Definition
	seen := map[string]string{}
	for _, e := range dirs {
		if !e.IsDir() {
			continue
		}
		d, err := loadOne(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		for _, name := range append([]string{d.ID}, d.Aliases...) {
			if other, dup := seen[name]; dup {
				return nil, fmt.Errorf("%s: %q is already used by %s", d.ID, name, other)
			}
			seen[name] = d.ID
		}
		out = append(out, d)
	}
	for _, d := range out {
		for _, to := range d.DelegatesTo {
			if seen[to] != to {
				return nil, fmt.Errorf("%s: delegates_to %q is not an agent ID", d.ID, to)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func loadOne(fsys fs.FS, dir string) (*Definition, error) {
	raw, err := fs.ReadFile(fsys, path.Join(dir, "agent.yaml"))
	if err != nil {
		return nil, err
	}
	var d Definition
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("agent.yaml: %w", err)
	}
	h := sha256.New()
	h.Write(raw)

	if d.ID != dir {
		return nil, fmt.Errorf("id %q must match its folder", d.ID)
	}
	if !idPattern.MatchString(d.ID) {
		return nil, fmt.Errorf("id %q must be lower-case words joined by hyphens", d.ID)
	}
	if !semverPattern.MatchString(d.Version) {
		return nil, fmt.Errorf("version %q must be MAJOR.MINOR.PATCH", d.Version)
	}
	if d.Name == "" || d.Purpose == "" || d.Owner == "" {
		return nil, fmt.Errorf("name, purpose and owner are required")
	}
	checks := [][2]string{{"kind", d.Kind}, {"status", d.Status}, {"runtime", d.Runtime}, {"interface", d.Interface}, {"autonomy", d.Autonomy}, {"tier", d.Model.Tier}}
	for _, c := range checks {
		if err := oneOf(c[0], c[1]); err != nil {
			return nil, err
		}
	}
	if len(d.Scope) == 0 {
		return nil, fmt.Errorf("scope is required")
	}
	for _, s := range d.Scope {
		if err := oneOf("scope", s); err != nil {
			return nil, err
		}
	}
	if d.Limits.MaxIterations < 1 {
		return nil, fmt.Errorf("limits.max_iterations must be at least 1")
	}
	if d.Limits.MaxTokens < 0 || d.Limits.MaxCostUSD < 0 {
		return nil, fmt.Errorf("limits.max_tokens and limits.max_cost_usd cannot be negative")
	}
	if d.Limits.MaxDuration != "" {
		if dur, err := time.ParseDuration(d.Limits.MaxDuration); err != nil || dur < time.Minute {
			return nil, fmt.Errorf("limits.max_duration %q must be a duration of at least 1m, e.g. 15m", d.Limits.MaxDuration)
		}
	}
	if len(d.Tools) == 0 {
		return nil, fmt.Errorf("tools is required: list every tool the agent may use")
	}
	d.toolIndex = map[string]bool{}
	for _, t := range d.Tools {
		if err := oneOf("access", t.Access); err != nil {
			return nil, fmt.Errorf("tool %s: %w", t.Name, err)
		}
		if d.toolIndex[t.Name] {
			return nil, fmt.Errorf("tool %s is listed twice", t.Name)
		}
		d.toolIndex[t.Name] = true
	}
	for _, t := range d.TenantTools {
		if !d.toolIndex[t] {
			return nil, fmt.Errorf("tenant_tools: %s is not in tools", t)
		}
	}
	if d.Autonomy == "observe" {
		for _, t := range d.Tools {
			if t.Access == AccessChange && d.Runtime == "agent-core" {
				return nil, fmt.Errorf("tool %s changes things but the agent's autonomy is observe", t.Name)
			}
		}
	}
	if d.Evals.MinScore <= 0 || d.Evals.MinScore > 1 {
		return nil, fmt.Errorf("evals.min_score must be above 0 and at most 1")
	}

	prompt, err := fs.ReadFile(fsys, path.Join(dir, "prompt.md"))
	switch {
	case err == nil:
		d.Prompt = strings.TrimRight(string(prompt), "\n")
		h.Write(prompt)
	case d.Runtime == "agent-core":
		return nil, fmt.Errorf("prompt.md is required for an agent-core agent")
	}

	evals, _ := fs.Glob(fsys, path.Join(dir, "evals", "*.json"))
	for _, f := range evals {
		data, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		d.Scenarios = append(d.Scenarios, ScenarioFile{Name: path.Base(f), Data: data})
		h.Write([]byte(f))
		h.Write(data)
	}
	// The harness can only play stored runs, so run agents need a suite now;
	// chat agents get theirs in phase 6.
	if d.Interface == "run" && d.Runtime == "agent-core" && len(d.Scenarios) == 0 {
		return nil, fmt.Errorf("evals/ needs at least one scenario")
	}
	if d.Status == "active" && d.Interface == "run" && len(d.Scenarios) < MinActiveScenarios {
		return nil, fmt.Errorf("status active needs at least %d scenarios in evals/, has %d", MinActiveScenarios, len(d.Scenarios))
	}
	d.Digest = "sha256:" + hex.EncodeToString(h.Sum(nil))
	return &d, nil
}
