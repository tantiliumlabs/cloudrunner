package ports

import (
	"context"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
)

// Handoff is agent-runtime's answer for one anomaly.
type Handoff struct {
	// Status is started, already_active, ignored or unknown_owner.
	Status   string `json:"status"`
	RunID    string `json:"run_id,omitempty"`
	TenantID string `json:"tenant_id,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// AgentRuns hands an anomaly to agent-runtime, which may start an
// automatic run for it. Automatic runs change nothing without approval.
type AgentRuns interface {
	Investigate(ctx context.Context, event *domain.AnomalyEvent, suggested domain.ActionType) (Handoff, error)
}
