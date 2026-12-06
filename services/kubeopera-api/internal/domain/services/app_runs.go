package services

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

const (
	// A run that ended longer ago than this is history, not news: the first
	// sync of an old job mustn't open incidents for runs from days ago.
	runSignalRecency = 10 * time.Minute
	// A running row with no Job is only treated as gone once it's older than
	// this: its Job may have been created after the list was read.
	runOrphanGrace = 2 * time.Minute
)

// RunService starts, stops and records runs of jobs. History lives in
// Postgres because Kubernetes deletes finished Jobs. Each sync reads the live
// Jobs and saves what changed; the watcher does that on an interval, and
// reads do it first so the page is never behind.
type RunService struct {
	apps    *AppService
	repo    ports.AppRunRepository
	runner  ports.JobRunner
	signals ports.AppSignalPublisher // optional
	hosts   ports.AppHostNamespaces  // optional
	logger  *zap.Logger
	now     func() time.Time
}

func NewRunService(apps *AppService, repo ports.AppRunRepository, runner ports.JobRunner, signals ports.AppSignalPublisher, hosts ports.AppHostNamespaces, logger *zap.Logger) *RunService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &RunService{apps: apps, repo: repo, runner: runner, signals: signals, hosts: hosts, logger: logger, now: time.Now}
}

func (s *RunService) jobApp(ctx context.Context, appID, tenantID string) (*models.App, error) {
	app, err := s.apps.GetApp(ctx, appID, tenantID)
	if err != nil {
		return nil, err
	}
	if !app.EffectiveKind().IsBatch() {
		return nil, pkgerrors.NewValidationError("Only jobs have runs")
	}
	return app, nil
}

// RunNow starts a run from the job's live template.
func (s *RunService) RunNow(ctx context.Context, appID, tenantID string) (*models.AppRun, error) {
	app, err := s.jobApp(ctx, appID, tenantID)
	if err != nil {
		return nil, err
	}
	switch app.Status {
	case models.AppStatusCreating, models.AppStatusDeploying, models.AppStatusError:
		return nil, pkgerrors.NewConflictError("This job isn't ready to run yet: its latest change is still being applied")
	}
	if err := s.sync(ctx, app); err != nil {
		return nil, fmt.Errorf("read current runs: %w", err)
	}
	if !allowsOverlap(app) {
		active, err := s.repo.List(ctx, ports.AppRunFilter{TenantID: tenantID, AppID: appID, Status: string(models.RunRunning), Limit: 1})
		if err != nil {
			return nil, err
		}
		if len(active) > 0 {
			return nil, pkgerrors.NewConflictError("A run is already going. Wait for it to finish, or cancel it")
		}
	}
	actor := models.ActorFrom(ctx)
	triggeredBy := actor.Email
	if triggeredBy == "" {
		triggeredBy = actor.ID
	}
	run, err := s.runner.StartRun(ctx, app, triggeredBy)
	if err != nil {
		return nil, fmt.Errorf("start run: %w", err)
	}
	if run == nil {
		return nil, pkgerrors.NewConflictError("This job isn't ready to run yet: it hasn't reached the environment")
	}
	run.AppID, run.TenantID = app.ID, app.TenantID
	if _, err := s.repo.Upsert(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

// allowsOverlap: only a schedule explicitly set to "run both" can have two
// runs at once. Replace is about the schedule, and Run now never stops a run
// someone may be relying on.
func allowsOverlap(app *models.App) bool {
	if app.EffectiveKind() == models.AppKindJobOnDeploy {
		return false
	}
	return models.ApplyWorkloadDefaults(app.EffectiveKind(), app.Workload).ConcurrencyPolicy == models.ConcurrencyAllow
}

// ListRuns returns an app's runs, newest first.
func (s *RunService) ListRuns(ctx context.Context, appID, tenantID, status string, limit int) ([]*models.AppRun, error) {
	app, err := s.jobApp(ctx, appID, tenantID)
	if err != nil {
		return nil, err
	}
	if err := s.sync(ctx, app); err != nil {
		// History is still right up to the last sync.
		s.logger.Warn("sync runs failed", zap.String("app", appID), zap.Error(err))
	}
	return s.repo.List(ctx, ports.AppRunFilter{TenantID: tenantID, AppID: appID, Status: status, Limit: limit})
}

func (s *RunService) GetRun(ctx context.Context, appID, tenantID, runID string) (*models.App, *models.AppRun, error) {
	app, err := s.jobApp(ctx, appID, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if err := s.sync(ctx, app); err != nil {
		s.logger.Warn("sync runs failed", zap.String("app", appID), zap.Error(err))
	}
	run, err := s.repo.Find(ctx, tenantID, appID, runID)
	if err != nil {
		return nil, nil, pkgerrors.NewNotFoundError("run not found")
	}
	return app, run, nil
}

// CancelRun stops a run that's still going.
func (s *RunService) CancelRun(ctx context.Context, appID, tenantID, runID string) (*models.AppRun, error) {
	app, run, err := s.GetRun(ctx, appID, tenantID, runID)
	if err != nil {
		return nil, err
	}
	if run.FinishedAt != nil {
		return nil, pkgerrors.NewConflictError("This run has already finished")
	}
	stop := s.runner.CancelRun
	if app.EffectiveKind() == models.AppKindJobOnDeploy && run.JobName == app.Name {
		// The Job a release starts belongs to Flux. Run now's copies don't.
		stop = s.runner.SuspendRun
	}
	if err := stop(ctx, app, run.JobName); err != nil {
		return nil, fmt.Errorf("cancel run: %w", err)
	}
	run.Finish(models.RunCancelled, models.RunReasonCancelled, s.now())
	if _, err := s.repo.Upsert(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

// RunPods names a run's pods, oldest attempt first. Empty once Kubernetes has
// cleaned up the finished run.
func (s *RunService) RunPods(ctx context.Context, app *models.App, run *models.AppRun) ([]string, error) {
	return s.runner.RunPods(ctx, app, run.JobName)
}

// sync saves what the live Jobs say about an app's runs.
func (s *RunService) sync(ctx context.Context, app *models.App) error {
	live, err := s.runner.ListRuns(ctx, app)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(live))
	for _, run := range live {
		seen[run.ID] = true
		run.AppID, run.TenantID = app.ID, app.TenantID
		s.save(ctx, app, run)
	}
	going, err := s.repo.List(ctx, ports.AppRunFilter{TenantID: app.TenantID, AppID: app.ID, Status: string(models.RunRunning), Limit: 100})
	if err != nil {
		return err
	}
	now := s.now()
	for _, run := range going {
		if !seen[run.ID] && now.Sub(run.StartedAt) > runOrphanGrace {
			run.Finish(models.RunCancelled, models.RunReasonRemoved, now)
			s.save(ctx, app, run)
		}
	}
	return nil
}

func (s *RunService) save(ctx context.Context, app *models.App, run *models.AppRun) {
	finishedNow, err := s.repo.Upsert(ctx, run)
	if err != nil {
		s.logger.Warn("save run failed", zap.String("run", run.ID), zap.Error(err))
		return
	}
	if finishedNow {
		s.signalFinished(ctx, app, run)
	}
}

// signalFinished opens an incident for a failed run, through the same app
// signals as a crashing app, and closes the loop when a later run succeeds.
func (s *RunService) signalFinished(ctx context.Context, app *models.App, run *models.AppRun) {
	if s.signals == nil || run.FinishedAt == nil || s.now().Sub(*run.FinishedAt) > runSignalRecency {
		return
	}
	signal := &models.AppSignal{
		ID: uuid.NewString(), TenantID: app.TenantID, CloudSpaceID: app.CloudSpaceID, AppID: app.ID, AppName: app.Name,
		DetectedAt: s.now().UTC(),
		Evidence:   []models.SignalEvidence{{Kind: "run", Label: "run " + run.JobName, Ref: "job/" + app.Namespace + "/" + run.JobName}},
	}
	switch run.Status {
	case models.RunFailed:
		signal.Kind, signal.Severity = models.SignalJobFailed, "high"
		signal.Summary = app.Name + " " + describeRunFailure(run)
	case models.RunSucceeded:
		if !s.previousRunFailed(ctx, app, run) {
			return
		}
		signal.Kind = models.SignalRecovered
		signal.Summary = app.Name + " ran successfully again."
	default:
		return
	}
	if s.hosts != nil {
		if ns, err := s.hosts.HostNamespace(ctx, app); err == nil {
			signal.HostNamespace = ns
		}
	}
	s.signals.PublishSignal(ctx, signal)
}

func (s *RunService) previousRunFailed(ctx context.Context, app *models.App, run *models.AppRun) bool {
	runs, err := s.repo.List(ctx, ports.AppRunFilter{TenantID: app.TenantID, AppID: app.ID, Limit: 20})
	if err != nil {
		return false
	}
	for _, other := range runs {
		if other.ID == run.ID || other.FinishedAt == nil || other.Status == models.RunCancelled || other.FinishedAt.After(*run.FinishedAt) {
			continue
		}
		return other.Status == models.RunFailed
	}
	return false
}

func describeRunFailure(run *models.AppRun) string {
	switch run.Reason {
	case models.RunReasonOOMKilled:
		return "ran out of memory on its last run."
	case "DeadlineExceeded":
		return "hit its time limit on its last run."
	}
	if run.ExitCode != nil {
		return fmt.Sprintf("failed on its last run, with exit code %d.", *run.ExitCode)
	}
	return "failed on its last run."
}

// Watch keeps run history current and raises signals when nobody is looking,
// until ctx is cancelled.
func (s *RunService) Watch(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		s.SyncAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// SyncAll syncs every job once.
func (s *RunService) SyncAll(ctx context.Context) {
	const perPage = 200
	for page := 1; ; page++ {
		apps, _, err := s.apps.appRepo.FindAll(ctx, ports.AppFilter{Page: page, PerPage: perPage})
		if err != nil {
			s.logger.Warn("run sync: list apps failed", zap.Error(err))
			return
		}
		for _, app := range apps {
			if !app.EffectiveKind().IsBatch() || app.Status == models.AppStatusCreating {
				continue
			}
			if err := s.sync(ctx, app); err != nil {
				// Can't see the vCluster right now: try again next interval.
				s.logger.Debug("run sync failed", zap.String("app", app.ID), zap.Error(err))
			}
		}
		if len(apps) < perPage {
			return
		}
	}
}

// SetScheduleSuspended pauses or resumes a scheduled job, through git like any
// other change to it.
func (s *AppService) SetScheduleSuspended(ctx context.Context, appID, tenantID string, suspended bool) (*models.App, error) {
	app, err := s.GetApp(ctx, appID, tenantID)
	if err != nil {
		return nil, err
	}
	if app.EffectiveKind() != models.AppKindCron {
		return nil, pkgerrors.NewValidationError("Only scheduled jobs can be paused")
	}
	app.Workload = models.ApplyWorkloadDefaults(models.AppKindCron, app.Workload)
	app.Workload.Suspended = suspended
	if err := s.UpdateApp(ctx, app, tenantID); err != nil {
		return nil, err
	}
	return app, nil
}
