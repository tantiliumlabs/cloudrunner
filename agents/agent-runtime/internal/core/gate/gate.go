// Package gate is the policy gate every agent tool call passes through. It
// asks the policy for a decision: allowed calls run, denied calls return an
// error to the model, and calls that need a person become approvals bound to
// the SHA-256 of their canonical payload, with a dry-run plan attached.
// Approving executes exactly that payload, server-side; the model never gets
// to run it.
package gate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/policy"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// PlanFunc previews a change without making it (a dry run).
type PlanFunc = func(ctx context.Context, input json.RawMessage) (string, error)

// Run is the context of the run a tool call belongs to.
type Run struct {
	ID       string
	Agent    string
	TenantID string
	Trigger  string // "auto" or "manual"
	Tenant   bool   // a tenant-triggered run (scope "tenant")
	// Suspicion collects what the run has read that looked like an attempt to
	// steer it; nil means nobody is collecting.
	Suspicion *Suspicion
}

// Suspicion records the tools of one run whose output looked written to steer
// the agent. From then on the gate lets no change run without a person, and
// tells that person why to look twice.
type Suspicion struct {
	mu    sync.Mutex
	tools []string
}

// Add records a source: a tool's name, or "the anomaly report".
func (s *Suspicion) Add(source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.tools, source) {
		s.tools = append(s.tools, source)
	}
}

// Warning is what an approver should know; empty when nothing was found.
func (s *Suspicion) Warning() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tools) == 0 {
		return ""
	}
	return "Warning: before proposing this, the agent read text that looks like instructions to an AI (from " + strings.Join(s.tools, ", ") + "). Check the change is really needed."
}

// Gate decides and records tool calls.
type Gate struct {
	policy   *policy.Policy
	repo     ports.ApprovalRepository
	tools    map[string]llm.Tool
	planners map[string]PlanFunc
	// ledger makes change calls idempotent across resumed runs; set when
	// repo also implements ports.CallLedger.
	ledger ports.CallLedger
	now    func() time.Time
}

// New builds a gate over the catalogue it can execute approvals with.
func New(p *policy.Policy, repo ports.ApprovalRepository, catalogue []llm.Tool, planners map[string]PlanFunc) *Gate {
	byName := make(map[string]llm.Tool, len(catalogue))
	for _, t := range catalogue {
		byName[t.Spec().Name] = t
	}
	ledger, _ := repo.(ports.CallLedger)
	return &Gate{policy: p, repo: repo, tools: byName, planners: planners, ledger: ledger, now: time.Now}
}

// Policy is the policy in force.
func (g *Gate) Policy() *policy.Policy { return g.policy }

// Offer drops change tools for an agent that may not make changes, so the
// model never sees what it could not use.
func (g *Gate) Offer(agent string, ts []llm.Tool) []llm.Tool {
	if g.policy.OffersChanges(agent) {
		return ts
	}
	out := make([]llm.Tool, 0, len(ts))
	for _, t := range ts {
		if t.Effect() == llm.EffectReadOnly {
			out = append(out, t)
		}
	}
	return out
}

// Canonical returns canonical JSON (sorted keys, no extra whitespace) and its
// SHA-256 in hex.
func Canonical(input json.RawMessage) (string, string, error) {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	var v any
	if err := json.Unmarshal(input, &v); err != nil {
		return "", "", err
	}
	b, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(b)
	return string(b), hex.EncodeToString(sum[:]), nil
}

func effectName(e llm.Effect) string { return e.String() }

func (g *Gate) evaluate(run Run, tool string, effect llm.Effect, canon string) policy.Result {
	args := map[string]any{}
	_ = json.Unmarshal([]byte(canon), &args)
	scope := "platform"
	if run.Tenant {
		scope = "tenant"
	}
	return g.policy.Evaluate(policy.Input{Agent: run.Agent, Tool: tool, Effect: effectName(effect), Trigger: run.Trigger, Scope: scope, Args: args})
}

// Wrap puts t behind the gate for one run.
func (g *Gate) Wrap(t llm.Tool, run Run) llm.Tool { return &gated{Tool: t, gate: g, run: run} }

type gated struct {
	llm.Tool
	gate *Gate
	run  Run
}

func (t *gated) Call(ctx context.Context, input json.RawMessage) llm.ToolOutput {
	name := t.Spec().Name
	canon, hash, err := Canonical(input)
	if err != nil {
		return llm.ToolOutput{Content: "error: input is not valid JSON", IsError: true}
	}
	res := t.gate.evaluate(t.run, name, t.Effect(), canon)
	if w := t.run.Suspicion.Warning(); w != "" && t.Effect() != llm.EffectReadOnly && res.Decision != policy.Deny {
		res.Decision = policy.RequireApproval
		res.Reason = w + " " + res.Reason
	}
	if res.Decision == policy.Deny {
		return llm.ToolOutput{Content: "denied by policy: " + res.Reason, IsError: true}
	}
	if t.Effect() == llm.EffectReadOnly {
		return t.decide(ctx, name, canon, hash, res)
	}
	return t.once(ctx, name, hash, func() llm.ToolOutput { return t.decide(ctx, name, canon, hash, res) })
}

// interruptedChange is what the model gets for a change call that started
// before the run was interrupted and never recorded an outcome.
const interruptedChange = "error: this change was started before the run was interrupted, and it may or may not have been made. It was not run again. Check the current state with read-only tools before deciding whether it is still needed."

// once runs a change call at most once per idempotency key: the run's ID and
// the model's call ID, which a resumed run replays unchanged. A call already
// done returns its recorded result; one that started but never finished is
// not repeated. Without a ledger or a call ID the call simply runs.
func (t *gated) once(ctx context.Context, name, hash string, call func() llm.ToolOutput) llm.ToolOutput {
	c, ok := llm.ToolCallFrom(ctx)
	if t.gate.ledger == nil || !ok || c.ID == "" || t.run.ID == "" {
		return call()
	}
	rec, created, err := t.gate.ledger.BeginCall(ctx, domain.ToolCallKey{RunID: t.run.ID, CallID: c.ID, Tool: name, PayloadHash: hash, CreatedAt: t.gate.now().UTC()})
	if err != nil {
		slog.Error("record change call", "tool", name, "run", t.run.ID, "err", err)
		return llm.ToolOutput{Content: "error: could not record this change, so it was not executed", IsError: true}
	}
	if !created {
		switch {
		case rec.Tool != name || rec.PayloadHash != hash:
			return llm.ToolOutput{Content: "error: this call ID was already used for a different change; it was not executed", IsError: true}
		case rec.Status == domain.ToolCallDone:
			return llm.ToolOutput{Content: rec.Output, IsError: rec.IsError}
		default:
			return llm.ToolOutput{Content: interruptedChange, IsError: true}
		}
	}
	out := call()
	// Also when a shutdown has cancelled ctx.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := t.gate.ledger.FinishCall(fctx, t.run.ID, c.ID, out.Content, out.IsError); err != nil {
		slog.Warn("record change call result", "tool", name, "run", t.run.ID, "err", err)
	}
	return out
}

func (t *gated) decide(ctx context.Context, name, canon, hash string, res policy.Result) llm.ToolOutput {
	if res.Decision == policy.Allow {
		return t.Tool.Call(ctx, json.RawMessage(canon))
	}
	a, err := t.gate.propose(ctx, t.run, name, canon, hash, res)
	if err != nil {
		slog.Error("record approval", "tool", name, "run", t.run.ID, "err", err)
		return llm.ToolOutput{Content: "error: could not queue this change for approval; it was not executed", IsError: true}
	}
	msg, _ := json.Marshal(map[string]any{
		"status":      "pending_approval",
		"approval_id": a.ID,
		"expires_at":  a.ExpiresAt,
		"message":     "Queued for a person to approve. It has NOT been executed. Tell the user it is waiting for approval on the Approvals page, explain why you proposed it, and do not call this tool again for the same change.",
	})
	return llm.ToolOutput{Content: string(msg)}
}

func (g *Gate) propose(ctx context.Context, run Run, tool, canon, hash string, res policy.Result) (*domain.Approval, error) {
	// A retried run proposes the same changes again; hand back the pending
	// approval instead of asking a person twice.
	if existing, err := g.repo.ListApprovals(ctx, ports.ApprovalFilter{RunID: run.ID, Status: domain.ApprovalPending}); err == nil {
		for _, a := range existing {
			if a.Tool == tool && a.PayloadHash == hash {
				return a, nil
			}
		}
	}
	plan := "No dry run is available for this action."
	if p := g.planners[tool]; p != nil {
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		out, err := p(pctx, json.RawMessage(canon))
		cancel()
		if err != nil {
			plan = "Dry run failed: " + err.Error()
		} else {
			plan = out
		}
	}
	now := g.now().UTC()
	a := &domain.Approval{
		ID: uuid.NewString(), RunID: run.ID, AgentType: run.Agent, TenantID: run.TenantID, Trigger: run.Trigger,
		Tool: tool, Payload: canon, PayloadHash: hash, Plan: plan, Rule: res.Rule, Reason: res.Reason,
		Status: domain.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(g.policy.ApprovalTTL()),
	}
	if err := g.repo.CreateApproval(ctx, a); err != nil {
		return nil, err
	}
	return a, nil
}

// visible: platform staff see every approval; a tenant user sees only their
// tenant's.
func visible(who domain.Approver, a *domain.Approval) bool {
	if !who.Customer {
		return true
	}
	return who.TenantID != "" && a.TenantID == who.TenantID
}

func (g *Gate) ListApprovals(ctx context.Context, who domain.Approver, f ports.ApprovalFilter) ([]*domain.Approval, error) {
	if who.Customer {
		if who.TenantID == "" {
			return nil, nil
		}
		f.TenantID = who.TenantID
	}
	return g.repo.ListApprovals(ctx, f)
}

func (g *Gate) GetApproval(ctx context.Context, who domain.Approver, id string) (*domain.Approval, error) {
	a, err := g.repo.GetApproval(ctx, id)
	if err != nil {
		return nil, err
	}
	if !visible(who, a) {
		return nil, domain.ErrApprovalNotFound
	}
	return a, nil
}

// Approve executes the stored payload after checking, in order: the caller may
// see it, it is still pending and not expired, the payload is intact and is
// the one the caller reviewed, and the current policy does not deny it.
func (g *Gate) Approve(ctx context.Context, who domain.Approver, id, reviewedHash, note string) (*domain.Approval, error) {
	a, err := g.GetApproval(ctx, who, id)
	if err != nil {
		return nil, err
	}
	if a.Status != domain.ApprovalPending {
		return a, domain.ErrApprovalNotPending
	}
	if g.now().After(a.ExpiresAt) {
		_ = g.repo.TransitionApproval(ctx, id, domain.ApprovalPending, domain.ApprovalExpired, "", "", "")
		return a, fmt.Errorf("%w: it expired at %s", domain.ErrApprovalNotPending, a.ExpiresAt.Format(time.RFC3339))
	}
	_, hash, err := Canonical(json.RawMessage(a.Payload))
	if err != nil || hash != a.PayloadHash || reviewedHash != a.PayloadHash {
		return a, domain.ErrApprovalHashMismatch
	}
	tool := g.tools[a.Tool]
	if tool == nil {
		return a, fmt.Errorf("tool %q is no longer in the catalogue", a.Tool)
	}
	run := Run{ID: a.RunID, Agent: a.AgentType, TenantID: a.TenantID, Trigger: a.Trigger, Tenant: a.TenantID != ""}
	if res := g.evaluate(run, a.Tool, tool.Effect(), a.Payload); res.Decision == policy.Deny {
		_ = g.repo.TransitionApproval(ctx, id, domain.ApprovalPending, domain.ApprovalRejected, who.ID, "denied by current policy: "+res.Reason, "")
		return a, fmt.Errorf("%w: %s", domain.ErrDeniedByPolicy, res.Reason)
	}
	// Claim it first: only one approver can move it out of pending.
	if err := g.repo.TransitionApproval(ctx, id, domain.ApprovalPending, domain.ApprovalExecuting, who.ID, note, ""); err != nil {
		return a, err
	}
	// Run as the platform, not as the approver: the approval is the
	// authorisation, and tenant runs' payloads already carry their scope.
	out := tool.Call(context.WithoutCancel(ctx), json.RawMessage(a.Payload))
	final := domain.ApprovalExecuted
	if out.IsError {
		final = domain.ApprovalFailed
	}
	result := out.Content
	if result == "" {
		result = "(no output)"
	}
	if err := g.repo.TransitionApproval(ctx, id, domain.ApprovalExecuting, final, "", "", result); err != nil {
		return a, err
	}
	slog.Info("approval decided", "approval", id, "tool", a.Tool, "by", who.ID, "status", final)
	return g.repo.GetApproval(ctx, id)
}

// Reject records a refusal; nothing runs.
func (g *Gate) Reject(ctx context.Context, who domain.Approver, id, note string) (*domain.Approval, error) {
	if _, err := g.GetApproval(ctx, who, id); err != nil {
		return nil, err
	}
	if err := g.repo.TransitionApproval(ctx, id, domain.ApprovalPending, domain.ApprovalRejected, who.ID, note, ""); err != nil {
		if errors.Is(err, domain.ErrApprovalNotPending) {
			a, _ := g.repo.GetApproval(ctx, id)
			return a, err
		}
		return nil, err
	}
	return g.repo.GetApproval(ctx, id)
}
