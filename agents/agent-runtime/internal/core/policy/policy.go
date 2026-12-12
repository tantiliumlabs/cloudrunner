// Package policy decides what an agent may do with each tool call. It is
// policy as code: a versioned JSON document (an embedded default, or the file
// named by AGENT_POLICY_FILE, typically a ConfigMap managed through GitOps)
// sets each agent's autonomy level and an ordered list of rules. A few
// invariants hold whatever the document says; they are enforced here, in code.
package policy

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Decision is the gate's answer for one tool call.
type Decision string

const (
	Allow           Decision = "allow"
	RequireApproval Decision = "require_approval"
	Deny            Decision = "deny"
)

// Autonomy is how far an agent may go on its own.
type Autonomy string

const (
	// Observe: change tools are not offered at all.
	Observe Autonomy = "observe"
	// Propose: change tools are offered, and every call becomes a proposal a
	// person approves; rules can still deny.
	Propose Autonomy = "propose"
	// Act: rules may allow a change to run without approval, but only in a
	// run a person started. Automatic runs are capped at Propose.
	Act Autonomy = "act"
)

// Effects of a tool, as strings to keep this package free of other imports.
const (
	EffectReadOnly   = "read_only"
	EffectWrite      = "write"
	EffectSideEffect = "side_effect"
)

// Rule matches tool calls; the first matching rule decides.
type Rule struct {
	Name    string   `json:"name"`
	Tools   []string `json:"tools,omitempty"`   // tool names; empty = any
	Effects []string `json:"effects,omitempty"` // empty = any
	Agents  []string `json:"agents,omitempty"`  // empty = any
	Trigger string   `json:"trigger,omitempty"` // "auto" | "manual" | "" (any)
	Scope   string   `json:"scope,omitempty"`   // "tenant" | "platform" | "" (any)
	// Args matches when any listed argument has one of the listed values.
	Args     map[string][]string `json:"args,omitempty"`
	Decision Decision            `json:"decision"`
	Reason   string              `json:"reason,omitempty"`
}

// Policy is the whole document.
type Policy struct {
	Version  int                 `json:"version"`
	Autonomy map[string]Autonomy `json:"autonomy"`
	TTL      string              `json:"approval_ttl"`
	Rules    []Rule              `json:"rules"`

	ttl time.Duration
}

// Input describes one tool call.
type Input struct {
	Agent   string
	Tool    string
	Effect  string
	Trigger string // "auto" or "manual"
	Scope   string // "tenant" for a tenant-triggered run, else "platform"
	Args    map[string]any
}

// Result is a decision and why.
type Result struct {
	Decision Decision `json:"decision"`
	Rule     string   `json:"rule,omitempty"`
	Reason   string   `json:"reason"`
}

//go:embed default.json
var defaultPolicy []byte

// Default is the built-in policy.
func Default() *Policy {
	p, err := Parse(defaultPolicy)
	if err != nil {
		panic("policy: embedded default is invalid: " + err.Error())
	}
	return p
}

// Parse reads and validates a policy document.
func Parse(raw []byte) (*Policy, error) {
	var p Policy
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	if p.Version != 1 {
		return nil, fmt.Errorf("policy: unsupported version %d", p.Version)
	}
	for agent, a := range p.Autonomy {
		if a != Observe && a != Propose && a != Act {
			return nil, fmt.Errorf("policy: agent %q has unknown autonomy %q", agent, a)
		}
	}
	for i, r := range p.Rules {
		if r.Decision != Allow && r.Decision != RequireApproval && r.Decision != Deny {
			return nil, fmt.Errorf("policy: rule %d (%s) has unknown decision %q", i, r.Name, r.Decision)
		}
		if r.Trigger != "" && r.Trigger != "auto" && r.Trigger != "manual" {
			return nil, fmt.Errorf("policy: rule %d (%s) has unknown trigger %q", i, r.Name, r.Trigger)
		}
		if r.Scope != "" && r.Scope != "tenant" && r.Scope != "platform" {
			return nil, fmt.Errorf("policy: rule %d (%s) has unknown scope %q", i, r.Name, r.Scope)
		}
	}
	p.ttl = 24 * time.Hour
	if p.TTL != "" {
		d, err := time.ParseDuration(p.TTL)
		if err != nil || d <= 0 || d > 7*24*time.Hour {
			return nil, fmt.Errorf("policy: approval_ttl %q must be a duration up to 168h", p.TTL)
		}
		p.ttl = d
	}
	return &p, nil
}

// WithAgents sets each agent's autonomy from its definition unless the policy
// document names that agent itself, which wins. canonical maps an earlier
// agent ID in the document to the current one.
func (p *Policy) WithAgents(defaults map[string]string, canonical func(string) (string, bool)) *Policy {
	out := *p
	out.Autonomy = map[string]Autonomy{}
	for agent, a := range p.Autonomy {
		if id, ok := canonical(agent); ok {
			agent = id
		}
		out.Autonomy[agent] = a
	}
	for agent, a := range defaults {
		if _, set := out.Autonomy[agent]; !set {
			out.Autonomy[agent] = Autonomy(a)
		}
	}
	return &out
}

// ApprovalTTL is how long a proposal waits for a decision.
func (p *Policy) ApprovalTTL() time.Duration { return p.ttl }

// AutonomyFor is an agent's autonomy, falling back to "default", then Observe.
func (p *Policy) AutonomyFor(agent string) Autonomy {
	if a, ok := p.Autonomy[agent]; ok {
		return a
	}
	if a, ok := p.Autonomy["default"]; ok {
		return a
	}
	return Observe
}

// OffersChanges reports whether an agent sees change tools at all.
func (p *Policy) OffersChanges(agent string) bool {
	return p.AutonomyFor(agent) != Observe
}

func (r Rule) matches(in Input) bool {
	if len(r.Tools) > 0 && !slices.Contains(r.Tools, in.Tool) {
		return false
	}
	if len(r.Effects) > 0 && !slices.Contains(r.Effects, in.Effect) {
		return false
	}
	if len(r.Agents) > 0 && !slices.Contains(r.Agents, in.Agent) {
		return false
	}
	if r.Trigger != "" && r.Trigger != in.Trigger {
		return false
	}
	if r.Scope != "" && r.Scope != in.Scope {
		return false
	}
	if len(r.Args) > 0 {
		hit := false
		for arg, values := range r.Args {
			if v, ok := in.Args[arg]; ok && slices.Contains(values, fmt.Sprint(v)) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

// Evaluate decides one tool call. Invariants, whatever the document says:
//   - read-only tools are allowed unless a rule denies them;
//   - an agent at Observe never changes anything;
//   - a change is never allowed outright at Propose, or in an automatic run;
//   - a change with no matching rule needs approval.
func (p *Policy) Evaluate(in Input) Result {
	var res Result
	matched := false
	for _, r := range p.Rules {
		if r.matches(in) {
			res = Result{Decision: r.Decision, Rule: r.Name, Reason: r.Reason}
			matched = true
			break
		}
	}
	if in.Effect == EffectReadOnly {
		if matched && res.Decision == Deny {
			return res
		}
		return Result{Decision: Allow, Rule: res.Rule, Reason: "read-only"}
	}

	autonomy := p.AutonomyFor(in.Agent)
	if autonomy == Observe {
		return Result{Decision: Deny, Reason: fmt.Sprintf("agent %s may not make changes (autonomy: observe)", in.Agent)}
	}
	if !matched {
		res = Result{Decision: RequireApproval, Reason: "no rule allows this change, so a person must approve it"}
	}
	if res.Decision == Allow && (autonomy != Act || in.Trigger == "auto") {
		why := "agent autonomy is propose"
		if in.Trigger == "auto" {
			why = "automatic runs never change anything without approval"
		}
		res = Result{Decision: RequireApproval, Rule: res.Rule, Reason: why}
	}
	if res.Reason == "" {
		res.Reason = string(res.Decision)
	}
	return res
}
