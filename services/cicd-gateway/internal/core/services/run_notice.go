package services

import (
	"context"
	"log/slog"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// WithNotifier announces platform runs' status changes. Tenants' runs are
// never announced: the channel is the platform team's.
func (s *PipelineService) WithNotifier(n ports.RunNotifier) *PipelineService {
	s.notifier = n
	return s
}

func (s *PipelineService) notifyRun(ctx context.Context, run *domain.PipelineRun, previous domain.RunStatus) {
	if s.notifier == nil {
		return
	}
	p, err := s.repo.GetPipelineUnscoped(ctx, run.PipelineID)
	if err != nil {
		slog.Warn("run notice: load pipeline", "run_id", run.ID, "error", err)
		return
	}
	if p.TenantID != domain.PlatformTenantID {
		return
	}
	s.notifier.NotifyRun(ports.RunNotice{Pipeline: p, Run: run, Previous: previous})
}
