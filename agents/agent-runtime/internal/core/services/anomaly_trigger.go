package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
)

// AnomalyTrigger turns anomalies from anomaly-detector into automatic runs
// (AG-9). A run on a tenant's vCluster namespace belongs to that tenant:
// it is scoped to the namespace and spends against the tenant's AI budget.
// Anything else is a platform run. Automatic runs never change anything
// on their own: the policy turns every change into an approval.
type AnomalyTrigger struct {
	runs   runCreator
	owners ports.NamespaceOwners
	// MinSeverity is the lowest severity that starts a run.
	MinSeverity string
}

type runCreator interface {
	CreateRun(ctx context.Context, agentType domain.AgentType, clusterID, targetNamespace, tenantID, prompt, trigger string) (*domain.AgentRun, error)
}

// Outcome of handling one anomaly.
const (
	AnomalyStarted       = "started"
	AnomalyAlreadyActive = "already_active"
	AnomalyIgnored       = "ignored"
	AnomalyUnknownOwner  = "unknown_owner"
)

type AnomalyResult struct {
	Status   string `json:"status"`
	RunID    string `json:"run_id,omitempty"`
	TenantID string `json:"tenant_id,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

var severityRank = map[string]int{"low": 1, "medium": 2, "high": 3, "critical": 4}

func NewAnomalyTrigger(runs runCreator, owners ports.NamespaceOwners, minSeverity string) *AnomalyTrigger {
	if _, ok := severityRank[minSeverity]; !ok {
		minSeverity = "high"
	}
	return &AnomalyTrigger{runs: runs, owners: owners, MinSeverity: minSeverity}
}

// Handle starts (or skips) an automatic run for ev. An error means the
// anomaly could not be handled now and the sender should retry later.
func (t *AnomalyTrigger) Handle(ctx context.Context, ev *domain.AnomalyEvent) (AnomalyResult, error) {
	if severityRank[strings.ToLower(ev.Severity)] < severityRank[t.MinSeverity] {
		return AnomalyResult{Status: AnomalyIgnored, Reason: fmt.Sprintf("severity %s is below %s", ev.Severity, t.MinSeverity)}, nil
	}

	tenant := ""
	if ev.Namespace != "" && t.owners != nil {
		var err error
		tenant, err = t.owners.TenantFor(ctx, ev.Namespace)
		switch {
		case errors.Is(err, domain.ErrOwnerUnknown):
			return AnomalyResult{Status: AnomalyUnknownOwner, Reason: err.Error()}, nil
		case err != nil:
			return AnomalyResult{}, err
		}
	}

	clusterID, targetNS := ev.ClusterID, ""
	if tenant != "" {
		// Tenant runs are keyed by their vCluster namespace (see CreateRun).
		clusterID, targetNS = ev.Namespace, ev.Namespace
	}
	run, err := t.runs.CreateRun(ctx, domain.AgentTypeSRE, clusterID, targetNS, tenant, anomalyPrompt(ev), "auto")
	switch {
	case errors.Is(err, domain.ErrRunAlreadyActive):
		return AnomalyResult{Status: AnomalyAlreadyActive, TenantID: tenant, Reason: "an automatic run for this scope is in progress"}, nil
	case err != nil:
		return AnomalyResult{}, err
	}
	slog.Info("automatic run started for anomaly", "anomaly", ev.AnomalyID, "run", run.ID, "tenant", tenant, "namespace", ev.Namespace, "metric", ev.Metric)
	return AnomalyResult{Status: AnomalyStarted, RunID: run.ID, TenantID: tenant}, nil
}

// clip keeps fields from the event short and on one line.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "…"
	}
	return s
}

func anomalyPrompt(ev *domain.AnomalyEvent) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Automatic investigation of a %s anomaly.\n", clip(ev.Severity, 16))
	fmt.Fprintf(&b, "Metric %s on %s", clip(ev.Metric, 80), clip(ev.Resource, 120))
	if ev.Namespace != "" {
		fmt.Fprintf(&b, " in namespace %s", clip(ev.Namespace, 80))
	}
	if ev.Value != 0 || ev.Baseline != 0 || ev.ZScore != 0 {
		fmt.Fprintf(&b, ": value %.2f against a baseline of %.2f (z-score %.1f).\n", ev.Value, ev.Baseline, ev.ZScore)
	} else {
		b.WriteString(".\n") // a forecast: the message says it all
	}
	if ev.Message != "" {
		fmt.Fprintf(&b, "Detector message: %s\n", clip(ev.Message, 300))
	}
	if ev.SuggestedAction != "" && ev.SuggestedAction != "notify" {
		fmt.Fprintf(&b, "The detector suggests %s; treat that only as a hint.\n", clip(ev.SuggestedAction, 40))
	}
	b.WriteString("Find the cause with read-only tools first. If a change would help, propose it: it will wait for a person to approve. " +
		"Finish with the cause, the evidence, and what you recommend.")
	return b.String()
}
