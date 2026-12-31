package services

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// AggregateStatusContext is the one commit status branch protection
// requires: which services a change runs differs per commit, so a
// required status per service can't work.
const AggregateStatusContext = "kubeopera/ci"

// WithGitHost makes the service post commit statuses for platform runs:
// one per pipeline ("kubeopera/<name>") and AggregateStatusContext over
// every run of the commit. runURL, if set, is the run page with "{run_id}"
// substituted.
// WithDefaultGitopsRepository sets the gitops repository used by platform
// pipeline environments that name none, so a public repository's
// pipelines.yaml needn't name the private one it deploys through.
func (s *PipelineService) WithDefaultGitopsRepository(repository string) *PipelineService {
	s.defaultGitopsRepository = domain.NormalizeRepository(repository)
	return s
}

func (s *PipelineService) WithGitHost(host ports.GitHost, runURL string) *PipelineService {
	s.gitHost = host
	s.runURL = runURL
	return s
}

// commitLocks serializes the posts for one commit within this process,
// and each post reads the run's current state, so a slow "pending" can't
// land after the "failure" that replaced it.
var commitLocks sync.Map // commit sha -> *sync.Mutex

func lockCommit(sha string) func() {
	m, _ := commitLocks.LoadOrStore(sha, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func commitState(status domain.RunStatus) string {
	switch status {
	case domain.StatusSuccess, domain.StatusSkipped:
		return ports.CommitStateSuccess
	case domain.StatusFailed:
		return ports.CommitStateFailure
	case domain.StatusCancelled:
		return ports.CommitStateError
	default: // queued, running, awaiting_approval
		return ports.CommitStatePending
	}
}

func (s *PipelineService) targetURL(runID string) string {
	if s.runURL == "" {
		return ""
	}
	return strings.ReplaceAll(s.runURL, "{run_id}", runID)
}

// reportCommitStatus posts a run's statuses in the background: GitHub
// being slow or down must never hold up a webhook or a build report.
func (s *PipelineService) reportCommitStatus(ctx context.Context, run *domain.PipelineRun) {
	if s.gitHost == nil || run.Commit == "" {
		return
	}
	// Only the identity crosses into the goroutine: the caller keeps using
	// run, and the poster reads the current state itself.
	runID, commit := run.ID, run.Commit
	ctx = context.WithoutCancel(ctx)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.postCommitStatuses(ctx, runID, commit); err != nil {
			slog.Warn("post commit status", "run_id", runID, "commit", commit, "error", err)
		}
	}()
}

func (s *PipelineService) postCommitStatuses(ctx context.Context, runID, commit string) error {
	defer lockCommit(commit)()
	run, err := s.repo.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	p, err := s.repo.GetPipelineUnscoped(ctx, run.PipelineID)
	if err != nil {
		return err
	}
	// The platform GitHub App is installed only on platform repositories.
	if p.TenantID != domain.PlatformTenantID {
		return nil
	}
	desc := string(run.Status)
	if run.StatusReason != "" {
		desc += ": " + run.StatusReason
	}
	if err := s.gitHost.SetCommitStatus(ctx, p.Repository, run.Commit, ports.CommitStatus{
		State: commitState(run.Status), Context: "kubeopera/" + p.Name,
		Description: desc, TargetURL: s.targetURL(run.ID),
	}); err != nil {
		return err
	}
	return s.postAggregateStatus(ctx, p.Repository, run.Commit)
}

// postAggregateStatus sets AggregateStatusContext from the latest run of
// each platform pipeline at commit.
func (s *PipelineService) postAggregateStatus(ctx context.Context, repository, commit string) error {
	runs, err := s.repo.ListRunsByCommit(ctx, domain.PlatformTenantID, repository, commit)
	if err != nil {
		return err
	}
	latest := map[string]*domain.PipelineRun{}
	for _, r := range runs {
		if cur, ok := latest[r.PipelineID]; !ok || r.StartedAt.After(cur.StartedAt) {
			latest[r.PipelineID] = r
		}
	}
	return s.gitHost.SetCommitStatus(ctx, repository, commit, aggregate(latest))
}

func aggregate(latest map[string]*domain.PipelineRun) ports.CommitStatus {
	var failed, pending, passed int
	for _, r := range latest {
		switch commitState(r.Status) {
		case ports.CommitStateSuccess:
			passed++
		case ports.CommitStatePending:
			pending++
		default:
			failed++
		}
	}
	st := ports.CommitStatus{Context: AggregateStatusContext}
	switch {
	case failed > 0:
		st.State = ports.CommitStateFailure
		st.Description = fmt.Sprintf("%d of %d services failed", failed, len(latest))
	case pending > 0:
		st.State = ports.CommitStatePending
		st.Description = fmt.Sprintf("%d of %d services still running", pending, len(latest))
	case passed == 0:
		st.State = ports.CommitStateSuccess
		st.Description = "no service changed"
	default:
		st.State = ports.CommitStateSuccess
		st.Description = fmt.Sprintf("%d services passed", passed)
	}
	return st
}

// ReportNoPipelines marks a commit that no platform pipeline ran for as
// passing, so a required AggregateStatusContext doesn't block the merge of
// a change that touches no service (docs, CI config).
func (s *PipelineService) ReportNoPipelines(ctx context.Context, repository, commit string) {
	if s.gitHost == nil || commit == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		defer lockCommit(commit)()
		if err := s.postAggregateStatus(ctx, repository, commit); err != nil {
			slog.Warn("post commit status", "commit", commit, "error", err)
		}
	}()
}
