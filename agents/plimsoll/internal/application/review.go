package application

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

// A plan that removes more than a fifth of a pool is reviewed before any of
// it is done. The capacity-reviewer agent is given the facts and answers yes
// or no with its reasons; a person can decide instead, or over it. Anything
// but a clear yes is a no. The Guard's other rules still apply to an
// approved plan.

// agentName signs the agent's opinions.
const agentName = "capacity-reviewer"

// maxReason bounds what is kept of the agent's reason.
const maxReason = 2000

func (o *Observer) askReview(ctx context.Context, p domain.Plan, c domain.Cluster, pool domain.Pool, s domain.Settings) {
	k, now := p.PoolKey, o.now()
	r := domain.Review{PoolKey: k, CreatedAt: now, ExpiresAt: now.Add(domain.ReviewFor),
		Nodes: -p.NodesDelta, PoolNodes: pool.Nodes, Plan: p}
	if o.reviewer == nil {
		r.AgentError = "no reviewing agent is configured"
	}
	// Stored first: an agent run nobody remembers would be asked for again
	// every step.
	id, err := o.reviews.SaveReview(ctx, r)
	if err != nil {
		o.log.Warn("saving a review failed", zap.String("pool", k.String()), zap.Error(err))
		return
	}
	o.metrics.Review(k, "asked")
	o.log.Info("asked for a review", zap.String("pool", k.String()), zap.Int64("review", id), zap.Int("nodes", r.Nodes), zap.Int("of", r.PoolNodes))
	if o.reviewer == nil {
		return
	}
	changes, err := o.history.Changes(ctx, k, now.Add(-24*time.Hour))
	if err != nil {
		o.log.Warn("reading recent changes for a review failed", zap.String("pool", k.String()), zap.Error(err))
	}
	// A tenant reads the agent's reasons, so on their cluster the agent must
	// not see anyone else's incidents.
	run, err := o.reviewer.Ask(ctx, k.Cluster, c.TenantID != "", ReviewPrompt(p, c, pool, s, changes))
	if err == nil {
		err = o.reviews.SetReviewRun(ctx, id, run)
	}
	if err != nil {
		o.log.Warn("asking the reviewing agent failed", zap.String("pool", k.String()), zap.Error(err))
		o.noAnswer(ctx, domain.Review{ID: id, PoolKey: k}, "the agent couldn't be asked")
	}
}

// followReviews collects the agent's answers, every minute.
func (o *Observer) followReviews(ctx context.Context) {
	if o.reviewer == nil {
		return
	}
	open, err := o.reviews.UnansweredReviews(ctx, o.now())
	if err != nil {
		o.log.Warn("reading open reviews failed", zap.Error(err))
		return
	}
	for _, r := range open {
		late := o.now().Sub(r.CreatedAt) >= domain.ReviewTimeout
		if r.RunID == "" {
			// Plimsoll stopped between saving the review and asking.
			if late {
				o.noAnswer(ctx, r, "the agent wasn't asked")
			}
			continue
		}
		a, err := o.reviewer.Answer(ctx, r.RunID)
		switch {
		case err == nil && a.Done && a.Failed:
			o.noAnswer(ctx, r, "the agent's run failed")
		case err == nil && a.Done:
			approve, reason, ok := ParseVerdict(a.Text)
			if !ok {
				o.noAnswer(ctx, r, "the agent gave no clear answer")
				continue
			}
			if err := o.reviews.SetReviewAgent(ctx, r.ID, &domain.Opinion{Approve: approve, Reason: reason, By: agentName, At: o.now()}, ""); err != nil {
				o.log.Warn("saving a review's answer failed", zap.Int64("review", r.ID), zap.Error(err))
				continue
			}
			outcome := "rejected"
			if approve {
				outcome = "approved"
			}
			o.metrics.Review(r.PoolKey, outcome)
			o.log.Info("review answered", zap.String("pool", r.String()), zap.Int64("review", r.ID), zap.String("answer", outcome), zap.String("reason", reason))
		case late:
			o.noAnswer(ctx, r, fmt.Sprintf("the agent didn't answer within %d minutes", int(domain.ReviewTimeout.Minutes())))
		case err != nil:
			o.log.Warn("reading a review's answer failed", zap.Int64("review", r.ID), zap.Error(err))
		}
	}
}

// noAnswer leaves the review to a person. Until one approves, it's a no.
func (o *Observer) noAnswer(ctx context.Context, r domain.Review, why string) {
	o.metrics.Review(r.PoolKey, "no_answer")
	if err := o.reviews.SetReviewAgent(ctx, r.ID, nil, why); err != nil {
		o.log.Warn("saving a review failed", zap.Int64("review", r.ID), zap.Error(err))
	}
}

// ParseVerdict reads the agent's answer: one JSON object with verdict
// (approve or reject) and reason. Anything else isn't an answer.
func ParseVerdict(text string) (approve bool, reason string, ok bool) {
	text = strings.TrimSpace(text)
	if t, fenced := strings.CutPrefix(text, "```"); fenced {
		text = strings.TrimSuffix(strings.TrimPrefix(t, "json"), "```")
	}
	var v struct {
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
	}
	if json.Unmarshal([]byte(text), &v) != nil {
		return false, "", false
	}
	reason = strings.TrimSpace(v.Reason)
	if r := []rune(reason); len(r) > maxReason {
		reason = string(r[:maxReason])
	}
	if reason == "" || v.Verdict != "approve" && v.Verdict != "reject" {
		return false, "", false
	}
	return v.Verdict == "approve", reason, true
}

type amount struct {
	CPUCores  float64 `json:"cpu_cores"`
	MemoryGiB float64 `json:"memory_gib"`
}

func amountOf(r domain.Resources) amount {
	return amount{float64(r.CPUMillis) / 1000, float64(r.MemoryBytes) / (1 << 30)}
}

type outlook struct {
	Model   string  `json:"model"`
	Trusted bool    `json:"trusted"`
	P50     float64 `json:"p50"`
	P90     float64 `json:"p90"`
	P99     float64 `json:"p99"`
	Peak2h  float64 `json:"highest_in_next_2_hours"`
}

func outlookOf(f domain.ForecastSummary, unit float64) outlook {
	return outlook{f.Model, f.Healthy, f.P50 / unit, f.P90 / unit, f.P99 / unit, f.Peak2h / unit}
}

type planFacts struct {
	Cluster      string   `json:"cluster"`
	Pool         string   `json:"pool"`
	At           string   `json:"at"`
	Action       string   `json:"action"`
	NodesDelta   int      `json:"nodes_delta"`
	Reasons      []string `json:"reasons"`
	Headroom     amount   `json:"headroom_wanted"`
	ForecastCPU  outlook  `json:"forecast_cpu_cores"`
	ForecastMem  outlook  `json:"forecast_memory_gib"`
	LeadMinutes  int      `json:"minutes_a_new_node_takes"`
	ExpandOnly   bool     `json:"data_not_trusted"`
	Placeholders amount   `json:"placeholders_held_now"`
}

func factsOf(p domain.Plan) planFacts {
	return planFacts{Cluster: p.Cluster, Pool: p.Pool, At: p.At.UTC().Format(time.RFC3339), Action: string(p.Action), NodesDelta: p.NodesDelta,
		Reasons: p.Reasons, Headroom: amountOf(p.HeadroomTarget), ForecastCPU: outlookOf(p.ForecastCPU, 1000),
		ForecastMem: outlookOf(p.ForecastMemory, 1<<30), LeadMinutes: p.LeadSteps * int(domain.SampleStep.Minutes()),
		ExpandOnly: p.ExpandOnly, Placeholders: amountOf(p.CurrentPlaceholders)}
}

func prompt(task string, facts any) string {
	b, err := json.MarshalIndent(facts, "", " ")
	if err != nil { // a NaN in a forecast, say
		b = []byte(`{"error": "the facts couldn't be written down"}`)
	}
	return "Task: " + task + "\n\nFacts:\n" + string(b)
}

// ReviewPrompt asks the agent to review a plan.
func ReviewPrompt(p domain.Plan, c domain.Cluster, pool domain.Pool, s domain.Settings, changes []domain.Decision) string {
	recent := []map[string]any{}
	for _, d := range changes {
		if len(recent) == 20 {
			break
		}
		recent = append(recent, map[string]any{"at": d.Plan.At.UTC().Format(time.RFC3339), "method": d.Change.Method,
			"nodes_added": d.Change.NodesAdded, "nodes_removed": d.Change.NodesRemoved, "applied": d.Applied, "rollback": d.Change.Rollback})
	}
	h := s.HeadroomFor(p.PoolKey)
	return prompt("review", map[string]any{
		"plan":                  factsOf(p),
		"tenant_cluster":        c.TenantID != "",
		"nodes_now":             pool.Nodes,
		"nodes_to_remove":       -p.NodesDelta,
		"spot_nodes":            pool.SpotNodes,
		"capacity_for_pods":     amountOf(domain.Resources{CPUMillis: pool.Allocatable.CPUMillis - pool.System.CPUMillis, MemoryBytes: pool.Allocatable.MemoryBytes - pool.System.MemoryBytes}),
		"requested_now":         amountOf(pool.Demand),
		"floor_set_by_people":   amountOf(h.Floor),
		"changes_last_24_hours": recent,
	})
}

// ExplainPrompt asks the agent to explain a decision.
func ExplainPrompt(d domain.Decision) string {
	return prompt("explain", map[string]any{"plan": factsOf(d.Plan), "mode": d.Mode, "applied": d.Applied, "verdict": d.Verdict, "change": d.Change})
}
