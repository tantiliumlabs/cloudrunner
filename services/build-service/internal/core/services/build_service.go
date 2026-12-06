package services

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/cicdgateway"
	githubadapter "github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/github"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

// stagePollInterval matches the wizard's own existing build-status poll
// interval on the frontend -- no reason for the backend reporter to be
// finer-grained than what a user watching the wizard would ever see.
const stagePollInterval = 4 * time.Second

// imageRegistry is KubeOpera's own self-hosted OCI registry (see the
// platform plan's "Revised Phase 9") -- replaces an earlier design that
// pushed to a shared path prefix under GHCR, abandoned after GHCR's
// per-tenant access scoping was empirically confirmed not to work via any
// mechanism (App installation tokens, fine-grained PATs, package-level
// access grants all failed a live prototype). Tenant isolation here is
// real, enforced by auth-service's token issuer at pull/push time (Stage
// 1/2), not just by path convention -- but BuildService still always
// computes this path itself, never trusting a client-supplied image ref,
// since the "tenant-<id>" prefix is exactly what a tenant's push
// credential is scoped to.
// It is set once at startup from CLUSTER_REGISTRY_HOST through
// SetImageRegistry and must equal kubeopera-api's value.
var imageRegistry = DefaultImageRegistry

// DefaultImageRegistry is a placeholder. Every installation sets its own
// registry through CLUSTER_REGISTRY_HOST.
const DefaultImageRegistry = "registry.example.com:5000"

// SetImageRegistry replaces the registry host (host:port). Blank keeps the
// current value. Call it before serving.
func SetImageRegistry(host string) {
	if host = strings.TrimSpace(host); host != "" {
		imageRegistry = strings.TrimSuffix(host, "/")
	}
}

type BuildService struct {
	repo       ports.BuildRepository
	configRepo ports.BuildConfigRepository
	runner     ports.JobRunner
	// cicd reports a build's progress into cicd-gateway when the build
	// carries a PipelineID -- nil in an environment with no
	// CICD_GATEWAY_BASE_URL/API_KEY configured, in which case reporting is
	// silently skipped (see reportPipelineProgress).
	cicd *cicdgateway.Client

	// watching holds the IDs of builds a watchPipelineRun goroutine in
	// this process is following, so the reconciler never starts a second.
	watching sync.Map
	// settled holds the IDs of builds whose run is known to be terminal
	// in cicd-gateway, so the reconciler stops asking about them.
	settled sync.Map
}

func NewBuildService(repo ports.BuildRepository, configRepo ports.BuildConfigRepository, runner ports.JobRunner, cicd *cicdgateway.Client) *BuildService {
	return &BuildService{repo: repo, configRepo: configRepo, runner: runner, cicd: cicd}
}

// CreateBuild persists the build row, computes its destination image ref,
// and launches the Kaniko Job. tenantID/cloudSpaceID/appID are always
// caller-supplied by the trusted proxy (kubeopera-api's BuildHandler),
// never asserted by an end user directly. gitToken (private-repo clones
// only) is never persisted -- passed straight through to the runner,
// which provisions and later cleans up an ephemeral per-build Secret for
// it (see ports.JobRunner). pipelineID, when non-empty, is the
// cicd-gateway Pipeline this build should report its progress into --
// see reportPipelineProgress.
func (s *BuildService) CreateBuild(ctx context.Context, tenantID, appID, cloudSpaceID, repository, branch, commit, dockerfilePath, buildContext, gitToken, pipelineID string) (*domain.Build, error) {
	return s.createBuild(ctx, tenantID, appID, cloudSpaceID, repository, branch, commit, "", "", dockerfilePath, buildContext, gitToken, "", pipelineID)
}

// createBuild is the shared implementation behind both CreateBuild (direct
// API call, a caller-supplied one-off gitToken) and CreateBuildFromConfig
// (webhook-triggered, an existing persistent existingGitSecretName from
// the matched BuildConfig) -- exactly one of the two is ever non-empty.
func (s *BuildService) createBuild(ctx context.Context, tenantID, appID, cloudSpaceID, repository, branch, commit, author, message, dockerfilePath, buildContext, gitToken, existingGitSecretName, pipelineID string) (*domain.Build, error) {
	if dockerfilePath == "" {
		dockerfilePath = "Dockerfile"
	}
	if buildContext == "" {
		buildContext = "."
	}
	if branch == "" {
		branch = "main"
	}

	b := &domain.Build{
		TenantID:       tenantID,
		AppID:          appID,
		CloudSpaceID:   cloudSpaceID,
		Repository:     repository,
		Branch:         branch,
		Commit:         commit,
		Author:         author,
		Message:        message,
		DockerfilePath: dockerfilePath,
		BuildContext:   buildContext,
		Status:         domain.StatusQueued,
		CreatedAt:      time.Now(),
		GitSecretName:  existingGitSecretName,
		PipelineID:     pipelineID,
	}
	b.ImageRef = fmt.Sprintf("%s/tenant-%s/%s:%d", imageRegistry, tenantID, appID, time.Now().Unix())

	// Resolve the branch's real HEAD commit before creating the Job, so the
	// pipeline run reported below (reportPipelineProgress) carries the same
	// real commit SHA/author/message a tenant's own CI would send, instead
	// of leaving them blank -- nothing else in this request tells us a
	// specific commit. Best-effort and only bothered with when there's
	// actually a pipeline to report into; a failure here (rate limit,
	// private repo without a usable token, network) just leaves these
	// fields blank, matching today's behavior.
	if pipelineID != "" && commit == "" {
		if head, err := githubadapter.ResolveHeadCommit(ctx, repository, branch, gitToken); err == nil {
			b.Commit = head.SHA
			b.Author = head.Author
			b.Message = head.Message
		}
	}

	if err := s.repo.Create(ctx, b); err != nil {
		return nil, fmt.Errorf("create build: %w", err)
	}

	jobName, err := s.runner.StartBuild(ctx, b, gitToken)
	if err != nil {
		_ = s.repo.UpdateStatus(ctx, b.ID, domain.StatusFailed, "", err.Error())
		b.Status = domain.StatusFailed
		b.Error = err.Error()
		return b, nil // the build row itself was created successfully; report the launch failure on the row, not as a request error
	}

	b.JobName = jobName
	b.Status = domain.StatusBuilding
	now := time.Now()
	b.StartedAt = &now
	if err := s.repo.SetJobName(ctx, b.ID, jobName); err != nil {
		return nil, fmt.Errorf("set job name: %w", err)
	}
	if err := s.repo.UpdateStatus(ctx, b.ID, domain.StatusBuilding, "", ""); err != nil {
		return nil, fmt.Errorf("update build status: %w", err)
	}

	if s.cicd != nil && b.PipelineID != "" {
		// Deliberately backgrounded on its own context, not ctx (the
		// inbound HTTP request's context, which is cancelled the moment
		// this handler returns) -- this is exactly the mechanism that lets
		// a run stay correctly reported even if the wizard/browser that
		// started the deploy is closed before the Kaniko Job finishes.
		go s.reportPipelineProgress(context.Background(), b)
	}
	return b, nil
}

// reportPipelineProgress creates a PipelineRun for b in cicd-gateway, then
// polls the Kaniko Job's two-stage timing (clone, build-and-push) until it
// reaches a terminal state, PATCHing cicd-gateway on every observed
// change. Runs entirely server-side, independent of any frontend poll
// loop -- see the platform plan's Phase 10 context for why that
// independence is the point of this feature, not an implementation detail.
// Best-effort throughout: a reporting failure never affects the build
// itself, only logs a warning.
func (s *BuildService) reportPipelineProgress(ctx context.Context, b *domain.Build) {
	runID, err := s.cicd.CreateRun(ctx, b.PipelineID, b.Commit, b.Branch, b.Author, b.Message)
	if err != nil {
		slog.Warn("report pipeline progress: create run failed", "build_id", b.ID, "pipeline_id", b.PipelineID, "error", err)
		return
	}
	if err := s.repo.SetPipelineRunID(ctx, b.ID, runID); err != nil {
		slog.Warn("report pipeline progress: persist run id failed", "build_id", b.ID, "run_id", runID, "error", err)
	}
	s.watchPipelineRun(ctx, b, runID)
}

// watchPipelineRun follows b's Kaniko Job until it ends, reporting stage
// changes and the final status into the existing cicd-gateway run runID.
// Started by reportPipelineProgress for a new build, and by the
// reconciler for a build whose watcher died with an earlier process.
func (s *BuildService) watchPipelineRun(ctx context.Context, b *domain.Build, runID string) {
	if _, already := s.watching.LoadOrStore(b.ID, struct{}{}); already {
		return
	}
	defer s.watching.Delete(b.ID)

	var lastClone, lastBuild domain.StageState
	commitReported := false
	ticker := time.NewTicker(stagePollInterval)
	defer ticker.Stop()
	for {
		status, errMsg, err := s.runner.JobStatus(ctx, b.JobName)
		if err != nil {
			slog.Warn("report pipeline progress: job status failed", "build_id", b.ID, "error", err)
			<-ticker.C
			continue
		}
		terminal := domain.IsTerminal(status)

		clone, buildAndPush, stageErr := s.runner.StageTimestamps(ctx, b.JobName)
		if stageErr != nil {
			slog.Warn("report pipeline progress: stage timestamps failed", "build_id", b.ID, "error", stageErr)
		}
		changed := stageErr == nil && (!clone.Equal(lastClone) || !buildAndPush.Equal(lastBuild))

		if !commitReported && clone.Commit != nil {
			commitReported = s.reportClonedCommit(ctx, b, runID, clone.Commit)
		}

		// Report whenever the stages moved OR this is the terminal
		// transition -- terminal reports unconditionally, even if the
		// stages happened to already be settled on the poll where the Job
		// itself flips to Succeeded/Failed, since this is the one and only
		// chance the run's overall status ever gets flipped out of
		// "running". Gating this the same way as an intermediate update
		// (only on stage change) was a real bug: a run could reach
		// terminal with no accompanying stage delta and never get its
		// final status reported at all.
		if changed || terminal {
			runStatus := "running"
			if terminal {
				runStatus = map[domain.BuildStatus]string{
					domain.StatusSucceeded: "success",
					domain.StatusFailed:    "failed",
					domain.StatusCancelled: "cancelled",
				}[status]
			}
			stages := []cicdgateway.StageReport{
				{Name: "clone", Status: clone.Status, StartedAt: clone.StartedAt, FinishedAt: clone.FinishedAt},
				{Name: "build-and-push", Status: buildAndPush.Status, StartedAt: buildAndPush.StartedAt, FinishedAt: buildAndPush.FinishedAt},
			}
			// errMsg (JobStatus's own diagnostic -- e.g. "git clone
			// failed: ..." or Kaniko's real error tail, see
			// podFailureReason) is only meaningful once the Job has
			// actually failed. Attach it to whichever stage's own
			// container-level status independently came back "failed" --
			// clone and kaniko fail through different code paths, and this
			// is the one point where both are already resolved.
			if status == domain.StatusFailed && errMsg != "" {
				for i := range stages {
					if stages[i].Status == "failed" {
						stages[i].ErrorMessage = &errMsg
					}
				}
			}
			if terminal {
				// The very last report this goroutine will ever make --
				// unlike an intermediate update (superseded by the next
				// poll if it fails), losing this one strands the run
				// showing "running" forever. Live-confirmed: a transient
				// cicd-gateway 500 (Postgres briefly unreachable) at
				// exactly this moment did precisely that with no retry.
				if err := s.updateRunWithRetry(ctx, runID, runStatus, stages); err != nil {
					slog.Error("report pipeline progress: final update failed after retries; the reconciler will retry", "build_id", b.ID, "run_id", runID, "error", err)
				} else {
					s.settled.Store(b.ID, struct{}{})
				}
			} else if err := s.cicd.UpdateRun(ctx, runID, runStatus, stages); err != nil {
				slog.Warn("report pipeline progress: update run failed", "build_id", b.ID, "run_id", runID, "error", err)
			}
			if stageErr == nil {
				lastClone, lastBuild = clone, buildAndPush
			}
		}

		if terminal {
			// This goroutine is the only thing watching a pipeline-linked
			// build all the way to completion -- reporting the terminal
			// status to cicd-gateway (above) makes the Pipeline's own run
			// history correct, but the local Build row itself was never
			// touched here, only ever synced on an explicit GetBuild(id)
			// call. Nothing calls that for most builds (the Pipelines
			// dashboard's own "last build" status pill goes through
			// ListBuilds, which reads the row as-is, no sync) -- so a
			// finished build's status pill was stuck showing "Building"
			// forever. Mirror GetBuild's own terminal handling here so the
			// row converges to the truth without requiring a view.
			if err := s.repo.UpdateStatus(ctx, b.ID, status, b.ImageRef, errMsg); err != nil {
				slog.Warn("report pipeline progress: persist terminal build status failed", "build_id", b.ID, "error", err)
			}
			_ = s.runner.CleanupBuild(ctx, b.JobName)
			return
		}
		<-ticker.C
	}
}

// reportClonedCommit gives the run the commit the clone really checked
// out, plus its author and message, which createBuild often couldn't
// resolve (private repo, no token at request time). Reported fields that
// are empty leave the run's own values alone. Returns false to retry on
// the next poll.
func (s *BuildService) reportClonedCommit(ctx context.Context, b *domain.Build, runID string, c *domain.ClonedCommit) bool {
	if c.SHA == b.Commit && b.Author != "" && b.Message != "" {
		return true
	}
	report := cicdgateway.RunReport{Commit: c.SHA, Author: truncate(c.Author, 255), Message: c.Message}
	if err := s.cicd.ReportRun(ctx, runID, report); err != nil {
		slog.Warn("report pipeline progress: report cloned commit failed", "build_id", b.ID, "run_id", runID, "error", err)
		return false
	}
	if c.SHA != b.Commit {
		if err := s.repo.SetCommit(ctx, b.ID, c.SHA); err != nil {
			slog.Warn("report pipeline progress: persist cloned commit failed", "build_id", b.ID, "error", err)
		}
	}
	b.Commit, b.Author, b.Message = c.SHA, c.Author, c.Message
	return true
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// Stuck-run reconciliation.
//
// watchPipelineRun lives only in memory, so a build-service restart
// mid-build (rollout, OOM, node drain), or a final report that fails
// every retry, used to leave the cicd-gateway run "running" forever while
// the build itself finished -- the Pipelines page then spun on a build
// whose status pill said Succeeded. The reconciler closes both gaps.
const (
	// reconcileWindow bounds how far back the reconciler looks. Older
	// runs that are still stuck need fixing by hand.
	reconcileWindow = 14 * 24 * time.Hour
	// reconcileInterval is how often it looks after the startup pass.
	reconcileInterval = 5 * time.Minute
)

var runStatusForBuild = map[domain.BuildStatus]string{
	domain.StatusSucceeded: "success",
	domain.StatusFailed:    "failed",
	domain.StatusCancelled: "cancelled",
}

var terminalRunStatuses = map[string]bool{"success": true, "failed": true, "cancelled": true}

// RunPipelineReconcileLoop reconciles once at startup, then every
// reconcileInterval until ctx ends. A no-op without a cicd-gateway client.
func (s *BuildService) RunPipelineReconcileLoop(ctx context.Context) {
	if s.cicd == nil {
		return
	}
	s.ReconcilePipelineRuns(ctx)
	ticker := time.NewTicker(reconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.ReconcilePipelineRuns(ctx)
		}
	}
}

// ReconcilePipelineRuns finds recent builds whose cicd-gateway run is not
// terminal and no goroutine here is watching, then either reports the
// build's own terminal status or, for a build still going, starts
// watching its Job again.
func (s *BuildService) ReconcilePipelineRuns(ctx context.Context) {
	builds, err := s.repo.ListWithPipelineRun(ctx, time.Now().Add(-reconcileWindow))
	if err != nil {
		slog.Warn("reconcile pipeline runs: list builds failed", "error", err)
		return
	}
	for _, b := range builds {
		if ctx.Err() != nil {
			return
		}
		if _, ok := s.settled.Load(b.ID); ok {
			continue
		}
		if _, ok := s.watching.Load(b.ID); ok {
			continue
		}
		runStatus, err := s.cicd.GetRunStatus(ctx, b.TenantID, b.PipelineRunID)
		if err != nil {
			slog.Warn("reconcile pipeline runs: get run failed", "build_id", b.ID, "run_id", b.PipelineRunID, "error", err)
			continue
		}
		if terminalRunStatuses[runStatus] {
			s.settled.Store(b.ID, struct{}{})
			continue
		}

		if domain.IsTerminal(b.Status) {
			report := cicdgateway.RunReport{
				Status:     runStatusForBuild[b.Status],
				FinishedAt: b.FinishedAt,
			}
			if b.Status == domain.StatusFailed && b.Error != "" {
				report.StatusReason = b.Error
			}
			if err := s.cicd.ReportRun(ctx, b.PipelineRunID, report); err != nil {
				slog.Warn("reconcile pipeline runs: report final status failed", "build_id", b.ID, "run_id", b.PipelineRunID, "error", err)
				continue
			}
			s.settled.Store(b.ID, struct{}{})
			slog.Info("reconcile pipeline runs: closed stuck run", "build_id", b.ID, "run_id", b.PipelineRunID, "status", report.Status)
			continue
		}

		if b.JobName == "" {
			// Never got a Job, so there is nothing to watch; the build row
			// is as stuck as the run. Leave both for a person to look at.
			continue
		}
		// Still building as far as the row knows, and nobody is watching:
		// pick the Job back up. If it has already been cleaned up,
		// JobStatus reports it failed ("build job no longer exists").
		slog.Info("reconcile pipeline runs: resuming watcher", "build_id", b.ID, "run_id", b.PipelineRunID)
		go s.watchPipelineRun(ctx, b, b.PipelineRunID)
	}
}

// updateRunWithRetry retries the terminal-state report a few times with a
// short linear backoff -- only used for the final update (see
// reportPipelineProgress), where there is no next poll to fall back on.
func (s *BuildService) updateRunWithRetry(ctx context.Context, runID, status string, stages []cicdgateway.StageReport) error {
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		if err := s.cicd.UpdateRun(ctx, runID, status, stages); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

// GetBuild syncs live status off the Kaniko Job before returning --
// mirrors kubeopera-api's AppService.getAppSynced convention (derive
// live status from the real underlying resource, persist the merge back)
// rather than trusting a row that can go stale the moment a Job actually
// finishes.
func (s *BuildService) GetBuild(ctx context.Context, tenantID, id string) (*domain.Build, error) {
	b, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if domain.IsTerminal(b.Status) || b.JobName == "" {
		return b, nil
	}

	status, errMsg, err := s.runner.JobStatus(ctx, b.JobName)
	if err != nil {
		// Job status is transiently unreadable -- return what's stored
		// rather than failing the whole request.
		return b, nil
	}
	if status != b.Status {
		if err := s.repo.UpdateStatus(ctx, b.ID, status, b.ImageRef, errMsg); err != nil {
			return b, nil
		}
		b.Status = status
		b.Error = errMsg
		if domain.IsTerminal(status) {
			now := time.Now()
			b.FinishedAt = &now
			// Best-effort: a tenant's git token (if any) must not outlive
			// their build. Don't fail the read over cleanup trouble.
			_ = s.runner.CleanupBuild(ctx, b.JobName)
		}
	}
	return b, nil
}

func (s *BuildService) ListBuilds(ctx context.Context, tenantID, appID string, limit int) ([]*domain.Build, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	return s.repo.List(ctx, tenantID, appID, limit)
}

func (s *BuildService) GetLogs(ctx context.Context, tenantID, id string) (string, error) {
	b, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return "", err
	}
	if b.JobName == "" {
		return "", fmt.Errorf("build has no job yet")
	}
	return s.runner.Logs(ctx, b.JobName)
}

// RegisterBuildConfig registers a repository+branch for webhook-triggered
// auto-rebuild. tenantID/cloudSpaceID/appID are caller-supplied by the
// trusted proxy, same as CreateBuild. gitToken, when non-empty, gets a
// persistent per-config Secret (unlike CreateBuild's ephemeral, one-use
// credential) so every future webhook trigger for a private repo can
// reuse it -- there's no live request at webhook time to source a fresh
// one from. Idempotent by repository+branch (there's already a DB unique
// index on that pair): a repeat call for an already-registered
// repository+branch returns the existing config rather than erroring --
// lets a github-source app deploy call this unconditionally on every
// first build, matching cicd-gateway's CreatePipeline precedent. pipelineID,
// when non-empty, is carried onto this config so future builds created
// from it (webhook-triggered rebuilds) keep reporting into the same
// Pipeline.
func (s *BuildService) RegisterBuildConfig(ctx context.Context, tenantID, appID, cloudSpaceID, repository, branch, dockerfilePath, buildContext, gitToken, pipelineID string) (*domain.BuildConfig, error) {
	if branch == "" {
		branch = "main"
	}
	if dockerfilePath == "" {
		dockerfilePath = "Dockerfile"
	}
	if buildContext == "" {
		buildContext = "."
	}
	if existing, err := s.configRepo.FindBuildConfigByRepository(ctx, repository, branch); err == nil && existing != nil {
		// The idempotent-return path must not silently leave this config
		// pointing at stale registration details -- a re-deploy of the same
		// repository under a renamed/different app_id (or a different
		// cloud space, dockerfile, or a Pipeline that was deleted and
		// recreated) otherwise always finds this same pre-existing config
		// but hands it back completely unchanged: future builds keep
		// launching under the OLD app_id, and the Pipelines dashboard's
		// "last build" status pill keeps reading that old app_id's builds
		// forever -- confirmed live: a config left behind from an app
		// later renamed "mpayer" -> "mpayer-app" kept reporting a build
		// that had been stuck mid-flight for a day, entirely unrelated to
		// the real, currently-succeeding builds happening under the app's
		// real (new) id.
		if existing.AppID != appID || existing.CloudSpaceID != cloudSpaceID || existing.DockerfilePath != dockerfilePath ||
			existing.BuildContext != buildContext || (pipelineID != "" && existing.PipelineID != pipelineID) {
			newPipelineID := existing.PipelineID
			if pipelineID != "" {
				newPipelineID = pipelineID
			}
			if err := s.configRepo.UpdateBuildConfigRegistration(ctx, existing.ID, appID, cloudSpaceID, dockerfilePath, buildContext, newPipelineID); err != nil {
				return nil, fmt.Errorf("refresh build config registration: %w", err)
			}
			existing.AppID = appID
			existing.CloudSpaceID = cloudSpaceID
			existing.DockerfilePath = dockerfilePath
			existing.BuildContext = buildContext
			existing.PipelineID = newPipelineID
		}
		return existing, nil
	}
	cfg := &domain.BuildConfig{
		TenantID:       tenantID,
		AppID:          appID,
		CloudSpaceID:   cloudSpaceID,
		Repository:     repository,
		Branch:         branch,
		DockerfilePath: dockerfilePath,
		BuildContext:   buildContext,
		PipelineID:     pipelineID,
		CreatedAt:      time.Now(),
	}
	if err := s.configRepo.CreateBuildConfig(ctx, cfg); err != nil {
		return nil, fmt.Errorf("register build config: %w", err)
	}

	if gitToken != "" {
		secretName, err := s.runner.EnsureConfigGitSecret(ctx, cfg.ID, gitToken)
		if err != nil {
			return nil, fmt.Errorf("provision git credentials: %w", err)
		}
		if err := s.configRepo.SetBuildConfigGitSecret(ctx, cfg.ID, secretName); err != nil {
			return nil, fmt.Errorf("save git credential reference: %w", err)
		}
		cfg.GitSecretName = secretName
	}
	return cfg, nil
}

func (s *BuildService) ListBuildConfigs(ctx context.Context, tenantID string) ([]*domain.BuildConfig, error) {
	return s.configRepo.ListBuildConfigs(ctx, tenantID)
}

// DeleteBuildConfig removes the config row and, best-effort, its
// persistent git credential (a delete of a config that never had one is
// already a no-op -- see DeleteConfigGitSecret).
func (s *BuildService) DeleteBuildConfig(ctx context.Context, tenantID, id string) error {
	if err := s.configRepo.DeleteBuildConfig(ctx, tenantID, id); err != nil {
		return err
	}
	_ = s.runner.DeleteConfigGitSecret(ctx, id)
	return nil
}

// FindBuildConfigByRepository is used by WebhookService to correlate an
// incoming push with a registered config -- unscoped, since a webhook
// carries no tenant context.
func (s *BuildService) FindBuildConfigByRepository(ctx context.Context, repository, branch string) (*domain.BuildConfig, error) {
	return s.configRepo.FindBuildConfigByRepository(ctx, repository, branch)
}

// CreateBuildFromConfig launches a build from a registered config (a
// webhook-triggered auto-rebuild), reusing its persistent git credential
// (if any) rather than a one-off token -- see createBuild.
// commit/author/message come from the push webhook's payload; all empty
// for a manual "Build Now".
func (s *BuildService) CreateBuildFromConfig(ctx context.Context, cfg *domain.BuildConfig, commit, author, message string) (*domain.Build, error) {
	return s.createBuild(ctx, cfg.TenantID, cfg.AppID, cfg.CloudSpaceID, cfg.Repository, cfg.Branch, commit, author, message, cfg.DockerfilePath, cfg.BuildContext, "", cfg.GitSecretName, cfg.PipelineID)
}

// TriggerBuildConfig is CreateBuildFromConfig's manual-trigger counterpart
// (a "Build Now" action on a registered config) -- resolves the config
// tenant-scoped exactly like GetBuildConfig, then launches a build the
// same way a webhook-triggered rebuild would, with no commit pinned (the
// real HEAD commit is resolved inside createBuild when a pipeline is
// attached, same as the webhook path).
func (s *BuildService) TriggerBuildConfig(ctx context.Context, tenantID, id string) (*domain.Build, error) {
	cfg, err := s.configRepo.GetBuildConfig(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return s.CreateBuildFromConfig(ctx, cfg, "", "", "")
}
