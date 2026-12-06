package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// ErrNotOwned means the run exists but belongs to a different tenant --
// handlers should respond 404, not 403, to avoid confirming a run ID
// exists outside the caller's own tenant.
var ErrNotOwned = errors.New("run not owned by caller")

type RunService struct {
	repo       ports.RunRepository
	runner     ports.AgentRunner
	runManager runBroadcaster
	// queue makes runs durable. Without one (tests, local tools) a run
	// executes in a goroutine and is lost if the process stops.
	queue ports.RunQueue
	usage ports.UsageRepository
}

type runBroadcaster interface {
	NewSink(runID string) (chan<- domain.SSEEvent, func())
	Subscribe(runID string) <-chan domain.SSEEvent
	Unsubscribe(runID string, ch <-chan domain.SSEEvent)
}

// Option configures a RunService.
type Option func(*RunService)

// WithQueue executes runs from a durable queue.
func WithQueue(q ports.RunQueue) Option { return func(s *RunService) { s.queue = q } }

// WithUsage fills a finished run's tokens and cost from the metered calls.
func WithUsage(u ports.UsageRepository) Option { return func(s *RunService) { s.usage = u } }

func NewRunService(repo ports.RunRepository, runner ports.AgentRunner, mgr runBroadcaster, opts ...Option) *RunService {
	s := &RunService{repo: repo, runner: runner, runManager: mgr}
	for _, o := range opts {
		o(s)
	}
	return s
}

// SetQueue attaches the durable queue after construction (the queue's worker
// needs the service, so the two are built in turn).
func (s *RunService) SetQueue(q ports.RunQueue) { s.queue = q }

// CreateRun starts a new agent run. tenantID/targetNamespace are empty for
// a super_admin-triggered or system-triggered (ProcessInsight) run --
// clusterID is then whatever the caller supplied, unrestricted, same as
// before. For a customer-triggered run, the handler has already validated
// targetNamespace against the caller's own Ready vClusters and derived
// tenantID from auth; clusterID is set equal to targetNamespace so every
// generic cluster_id-keyed downstream call (analysis-agent-srv,
// observability-agent-srv, tools) resolves to the same tenant scope.
//
// With a queue, the run is stored and queued in one transaction and a worker
// (possibly on another replica) executes it; it survives restarts.
func (s *RunService) CreateRun(ctx context.Context, agentType domain.AgentType, clusterID, targetNamespace, tenantID, prompt, trigger string) (*domain.AgentRun, error) {
	run := &domain.AgentRun{
		ID:              uuid.New().String(),
		AgentType:       agentType,
		ClusterID:       clusterID,
		TargetNamespace: targetNamespace,
		TenantID:        tenantID,
		Trigger:         trigger,
		Prompt:          prompt,
		Status:          domain.RunStatusPending,
		StartedAt:       time.Now().UTC(),
	}
	if s.queue != nil {
		if err := s.queue.Enqueue(ctx, run); err != nil {
			return nil, fmt.Errorf("create run: %w", err)
		}
		return run, nil
	}
	if err := s.repo.CreateRun(ctx, run); err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}
	go func() {
		if err := s.ExecuteRun(context.Background(), run.ID, 1, true); err != nil {
			slog.Error("agent run failed", "run_id", run.ID, "err", err)
		}
	}()
	return run, nil
}

// GetRun fetches a run by ID. callerTenantID empty means unrestricted
// (super_admin); non-empty means the run must belong to that tenant or
// ErrNotOwned is returned.
func (s *RunService) GetRun(ctx context.Context, id, callerTenantID string) (*domain.AgentRun, error) {
	run, err := s.repo.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if callerTenantID != "" && run.TenantID != callerTenantID {
		return nil, ErrNotOwned
	}
	return run, nil
}

func (s *RunService) ListRuns(ctx context.Context, filter ports.RunFilter) ([]*domain.AgentRun, error) {
	return s.repo.ListRuns(ctx, filter)
}

// ListToolCalls applies the same ownership check as GetRun before
// returning a run's tool calls.
func (s *RunService) ListToolCalls(ctx context.Context, runID, callerTenantID string) ([]*domain.AgentToolCall, error) {
	if callerTenantID != "" {
		if _, err := s.GetRun(ctx, runID, callerTenantID); err != nil {
			return nil, err
		}
	}
	return s.repo.ListToolCalls(ctx, runID)
}

func (s *RunService) Subscribe(runID string) <-chan domain.SSEEvent {
	return s.runManager.Subscribe(runID)
}

func (s *RunService) Unsubscribe(runID string, ch <-chan domain.SSEEvent) {
	s.runManager.Unsubscribe(runID, ch)
}

// ProcessInsight starts an automatic SRE run for a high-risk insight. While
// one is pending or running for the cluster, further insights are dropped.
func (s *RunService) ProcessInsight(insight *domain.InsightMessage) {
	if insight.RiskScore <= 70.0 {
		return
	}
	prompt := fmt.Sprintf(
		"Cluster %s has elevated risk score %.0f/100. Key anomalies: %d detected. Summary: %s. Investigate and recommend remediation.",
		insight.ClusterID, insight.RiskScore, len(insight.Anomalies), insight.Summary,
	)
	_, err := s.CreateRun(context.Background(), domain.AgentTypeSRE, insight.ClusterID, "", "", prompt, "auto")
	switch {
	case errors.Is(err, domain.ErrRunAlreadyActive):
		slog.Info("auto-trigger skipped: a run for this cluster is in progress", "cluster", insight.ClusterID)
	case err != nil:
		slog.Error("auto-trigger run failed", "cluster", insight.ClusterID, "err", err)
	}
}

// ExecuteRun executes one attempt of a stored run. It is safe to call again
// for the same run: a finished run is left alone, and change tools only ever
// create approvals, which the gate does not duplicate within a run.
//
// final is true on the last attempt the caller will make. A failure that
// another attempt could fix (a model provider outage, a shutdown) returns the
// error with the run back in pending, unless final. Any other failure fails
// the run and returns an error wrapping domain.ErrRunNotRetryable.
func (s *RunService) ExecuteRun(ctx context.Context, runID string, attempt int, final bool) error {
	run, err := s.repo.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("load run: %w", err)
	}
	if run.Status.Finished() {
		return nil
	}
	// Status writes must land even when ctx is cancelled by a shutdown.
	persist := context.WithoutCancel(ctx)

	run.Status = domain.RunStatusRunning
	run.Attempts = attempt
	if err := s.repo.UpdateRun(persist, run); err != nil {
		return fmt.Errorf("mark run running: %w", err)
	}

	sink, closeSink := s.runManager.NewSink(run.ID)
	if attempt > 1 {
		sink <- domain.SSEEvent{Type: "retry", RunID: run.ID, Payload: map[string]any{"attempt": attempt}}
	}
	execErr := s.runner.Execute(ctx, run, sink)
	closeSink()
	s.fillUsage(persist, run)

	retry := execErr != nil && !final && Retryable(ctx, execErr)
	switch {
	case execErr == nil:
		now := time.Now().UTC()
		run.Status = domain.RunStatusCompleted
		run.FinishedAt = &now
	case retry:
		run.Status = domain.RunStatusPending
		run.Summary = fmt.Sprintf("attempt %d failed (%s); retrying", attempt, execErr.Error())
	default:
		now := time.Now().UTC()
		run.Status = domain.RunStatusFailed
		run.Summary = fmt.Sprintf("failed: %s", execErr.Error())
		run.FinishedAt = &now
	}
	if err := s.repo.UpdateRun(persist, run); err != nil {
		slog.Error("update run on completion", "run_id", run.ID, "err", err)
	}
	switch {
	case execErr == nil:
		return nil
	case retry:
		return execErr
	default:
		return errors.Join(domain.ErrRunNotRetryable, execErr)
	}
}

// Retryable reports whether another attempt could succeed: the provider or
// another dependency was unavailable, or the run was interrupted by a
// shutdown (its context was cancelled, not timed out). Refusals, missing keys, exhausted budgets and
// timeouts would only repeat.
func Retryable(ctx context.Context, err error) bool {
	var userErr *domain.UserError
	switch {
	case errors.As(err, &userErr), errors.Is(err, llm.ErrRefused), errors.Is(err, domain.ErrRunNotRetryable):
		return false
	case errors.Is(err, domain.ErrRunInterrupted), errors.Is(err, domain.ErrTemporary):
		return true
	case errors.Is(ctx.Err(), context.Canceled):
		return true
	case errors.Is(err, context.DeadlineExceeded):
		return false
	}
	return llm.IsRetryable(err)
}

// fillUsage sets a run's totals from its metered calls, across attempts and
// fallbacks. Without metering the runner's own token count stays.
func (s *RunService) fillUsage(ctx context.Context, run *domain.AgentRun) {
	if s.usage == nil {
		return
	}
	t, model, err := s.usage.RunTotals(ctx, run.ID)
	if err != nil {
		slog.Warn("sum run usage", "run_id", run.ID, "err", err)
		return
	}
	if t.Calls == 0 {
		return
	}
	run.InputTokens, run.OutputTokens = t.InputTokens, t.OutputTokens
	run.CacheReadTokens, run.CacheWriteTokens = t.CacheReadTokens, t.CacheWriteTokens
	run.CostUSD = t.CostUSD
	run.TokensUsed = int(t.InputTokens + t.OutputTokens + t.CacheReadTokens + t.CacheWriteTokens)
	if model != "" {
		run.Model = model
	}
}

// ReapStaleRuns fails runs left pending or running for longer than any
// execution can take, so they stop blocking automatic runs and show their
// real state.
func (s *RunService) ReapStaleRuns(ctx context.Context, olderThan time.Duration) (int, error) {
	return s.repo.FailStaleRuns(ctx, time.Now().UTC().Add(-olderThan), "interrupted: the run stopped without finishing and was given up after its retries")
}
