package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// ErrExecutorUnavailable: engine=argo needs build-service configured
// (BUILD_SERVICE_BASE_URL) to execute anything.
var ErrExecutorUnavailable = errors.New("pipeline executor not configured")

// Actor is who performed a run-control action (from kubeopera-api's JWT).
type Actor struct {
	UserID string
	Email  string
}

func (a Actor) String() string {
	if a.Email != "" {
		return a.Email
	}
	return a.UserID
}

// RunService drives engine=argo runs: it records each run and decision
// here, and tells the executor (build-service) what to do. It never talks
// to a cluster itself.
type RunService struct {
	pipelines *PipelineService
	repo      ports.PipelineRepository
	executor  ports.RunExecutor
}

// NewRunService creates a RunService. executor may be nil (argo runs then
// fail to start with ErrExecutorUnavailable).
func NewRunService(pipelines *PipelineService, repo ports.PipelineRepository, executor ports.RunExecutor) *RunService {
	return &RunService{pipelines: pipelines, repo: repo, executor: executor}
}

// Dispatch hands a freshly created (queued) argo run to the executor. A
// failure to start is recorded on the run itself -- the webhook that
// triggered it has nobody to report an error to.
func (s *RunService) Dispatch(ctx context.Context, p *domain.Pipeline, run *domain.PipelineRun) error {
	var err error
	if s.executor == nil {
		err = ErrExecutorUnavailable
	} else {
		err = s.executor.StartRun(ctx, p, run)
	}
	if err != nil {
		slog.Error("start argo run", "run_id", run.ID, "pipeline_id", p.ID, "error", err)
		// Record the failure even when ctx is the reason for it: a run left
		// queued shows as pending on the commit for ever.
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if uerr := s.pipelines.UpdateRun(uctx, run.ID, domain.RunUpdate{
			Status:       domain.StatusFailed,
			StatusReason: "failed to start: " + err.Error(),
		}); uerr != nil {
			slog.Error("record failed start", "run_id", run.ID, "error", uerr)
		}
		return err
	}
	return nil
}

// TriggerRun starts a manual run of an argo pipeline. An empty commit runs
// the head of branch (default: the pipeline's branch), resolved by the
// executor.
func (s *RunService) TriggerRun(ctx context.Context, tenantID, pipelineID, branch, commit string, actor Actor) (*domain.PipelineRun, error) {
	p, err := s.repo.GetPipeline(ctx, tenantID, pipelineID)
	if err != nil {
		return nil, ErrNotFound
	}
	if p.Engine != domain.EngineArgo {
		return nil, fmt.Errorf("%w: only KubeOpera-run (argo) pipelines can be triggered here", ErrConflict)
	}
	if branch == "" {
		branch = p.Branch
	}
	run := &domain.PipelineRun{
		PipelineID:  p.ID,
		ClusterID:   p.ClusterID,
		TriggerType: domain.TriggerManual,
		Commit:      commit,
		Branch:      branch,
		Author:      actor.String(),
		Message:     "manual run",
		TriggeredBy: actor.String(),
	}
	if err := s.pipelines.CreateRun(ctx, run); err != nil {
		return nil, err
	}
	_ = s.Dispatch(ctx, p, run)
	if updated, err := s.repo.GetRun(ctx, run.ID); err == nil {
		return updated, nil
	}
	return run, nil
}

// GetRun returns a run only if it belongs to one of tenantID's pipelines
// (empty tenantID = platform admin, any tenant).
func (s *RunService) GetRun(ctx context.Context, tenantID, runID string) (*domain.PipelineRun, *domain.Pipeline, error) {
	run, err := s.repo.GetRun(ctx, runID)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	p, err := s.repo.GetPipeline(ctx, tenantID, run.PipelineID)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	return run, p, nil
}

// pendingGate returns the run, pipeline and environment of an approval
// gate that is currently waiting, after checking the caller may decide it.
func (s *RunService) pendingGate(ctx context.Context, tenantID, runID, env string, actor Actor) (*domain.PipelineRun, *domain.PipelineEnvironment, error) {
	run, p, err := s.GetRun(ctx, tenantID, runID)
	if err != nil {
		return nil, nil, err
	}
	stage := run.Stage(domain.ApprovalStageName(env))
	if run.IsTerminal() || stage == nil || stage.Status != domain.StatusAwaitingApproval {
		return nil, nil, fmt.Errorf("%w: environment %q is not awaiting approval", ErrConflict, env)
	}
	environment := p.Environment(env)
	if environment == nil {
		return nil, nil, fmt.Errorf("%w: unknown environment %q", ErrNotFound, env)
	}
	if !environment.CanApprove(actor.UserID) {
		return nil, nil, ErrForbidden
	}
	return run, environment, nil
}

// Approve releases the gate in front of environment env.
func (s *RunService) Approve(ctx context.Context, tenantID, runID, env string, actor Actor, comment string) error {
	run, _, err := s.pendingGate(ctx, tenantID, runID, env, actor)
	if err != nil {
		return err
	}
	if s.executor == nil {
		return ErrExecutorUnavailable
	}
	if err := s.executor.ResumeRun(ctx, run.ID, env); err != nil {
		return fmt.Errorf("resume run: %w", err)
	}
	s.record(ctx, run, env, domain.DecisionApproved, actor, comment)
	return nil
}

// Reject stops the run at environment env's gate; it finishes as failed.
func (s *RunService) Reject(ctx context.Context, tenantID, runID, env string, actor Actor, comment string) error {
	run, _, err := s.pendingGate(ctx, tenantID, runID, env, actor)
	if err != nil {
		return err
	}
	return s.stopAtGate(ctx, run, env, domain.DecisionRejected, actor, comment,
		fmt.Sprintf("promotion to %s rejected by %s", env, actor))
}

func (s *RunService) stopAtGate(ctx context.Context, run *domain.PipelineRun, env, decision string, actor Actor, comment, reason string) error {
	if s.executor == nil {
		return ErrExecutorUnavailable
	}
	if err := s.executor.StopRun(ctx, run.ID, reason); err != nil {
		return fmt.Errorf("stop run: %w", err)
	}
	s.record(ctx, run, env, decision, actor, comment)
	// The executor reports the run's final status as the Workflow winds
	// down; the reason is only known here.
	_ = s.pipelines.UpdateRun(ctx, run.ID, domain.RunUpdate{StatusReason: reason})
	return nil
}

func (s *RunService) record(ctx context.Context, run *domain.PipelineRun, env, decision string, actor Actor, comment string) {
	a := &domain.StageApproval{
		PipelineRunID: run.ID,
		Environment:   env,
		Decision:      decision,
		ActorUserID:   actor.UserID,
		ActorEmail:    actor.Email,
		Comment:       comment,
		CreatedAt:     time.Now().UTC(),
	}
	if err := s.repo.CreateApproval(ctx, a); err != nil {
		slog.Error("record approval decision", "run_id", run.ID, "environment", env, "error", err)
	}
	s.pipelines.publishEvent(ctx, "pipeline.run."+decision, a)
}

// Cancel terminates a run wherever it is.
func (s *RunService) Cancel(ctx context.Context, tenantID, runID string, actor Actor) error {
	run, p, err := s.GetRun(ctx, tenantID, runID)
	if err != nil {
		return err
	}
	if run.IsTerminal() {
		return fmt.Errorf("%w: run already finished", ErrConflict)
	}
	if p.Engine != domain.EngineArgo {
		return fmt.Errorf("%w: only KubeOpera-run (argo) pipelines can be cancelled here", ErrConflict)
	}
	if s.executor == nil {
		return ErrExecutorUnavailable
	}
	if err := s.executor.CancelRun(ctx, run.ID); err != nil {
		return fmt.Errorf("cancel run: %w", err)
	}
	return s.pipelines.UpdateRun(ctx, run.ID, domain.RunUpdate{StatusReason: "cancelled by " + actor.String()})
}

// ExpireApprovals stops every run whose approval gate has waited longer
// than its environment's approval_timeout_hours.
func (s *RunService) ExpireApprovals(ctx context.Context, now time.Time) {
	pending, err := s.repo.ListPendingApprovals(ctx)
	if err != nil {
		slog.Error("list pending approvals", "error", err)
		return
	}
	for _, pa := range pending {
		if now.Sub(pa.WaitingSince) < time.Duration(pa.TimeoutHours)*time.Hour {
			continue
		}
		run, err := s.repo.GetRun(ctx, pa.RunID)
		if err != nil {
			continue
		}
		reason := fmt.Sprintf("approval for %s expired after %dh", pa.Environment, pa.TimeoutHours)
		if err := s.stopAtGate(ctx, run, pa.Environment, domain.DecisionExpired, Actor{UserID: "system"}, "", reason); err != nil {
			slog.Error("expire approval", "run_id", pa.RunID, "environment", pa.Environment, "error", err)
		}
	}
}

// RunExpiryLoop calls ExpireApprovals every interval until ctx is done.
func (s *RunService) RunExpiryLoop(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.ExpireApprovals(ctx, now)
		}
	}
}
