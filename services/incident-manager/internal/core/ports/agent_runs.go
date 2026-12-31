package ports

import (
	"context"
	"time"
)

// Investigation is what an agent is asked to look into.
type Investigation struct {
	ID         string // the signal's, so a run can be traced back to it
	Namespace  string // the app's vCluster namespace on the host cluster
	AppName    string
	Metric     string
	Severity   string
	Message    string
	DetectedAt time.Time
}

// InvestigationResult is agent-runtime's answer.
type InvestigationResult struct {
	// Status is started, already_active, ignored or unknown_owner.
	Status string
	RunID  string
	Reason string
}

// AgentRuns asks agent-runtime to start an automatic run. Automatic runs
// change nothing: a fix they propose waits for a person.
type AgentRuns interface {
	Investigate(ctx context.Context, in Investigation) (InvestigationResult, error)
}
