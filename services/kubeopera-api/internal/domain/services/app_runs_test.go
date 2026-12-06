package services_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	pkgerrors "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/pkg/errors"
)

// fakeRuns keeps the repository's rule: a finished run never changes.
type fakeRuns struct {
	rows map[string]*models.AppRun
}

func (f *fakeRuns) Upsert(_ context.Context, run *models.AppRun) (bool, error) {
	if old := f.rows[run.ID]; old != nil && old.FinishedAt != nil {
		return false, nil
	}
	copied := *run
	f.rows[run.ID] = &copied
	return run.FinishedAt != nil, nil
}

func (f *fakeRuns) Find(_ context.Context, tenantID, appID, runID string) (*models.AppRun, error) {
	r := f.rows[runID]
	if r == nil || r.TenantID != tenantID || r.AppID != appID {
		return nil, errors.New("no rows")
	}
	copied := *r
	return &copied, nil
}

func (f *fakeRuns) List(_ context.Context, filter ports.AppRunFilter) ([]*models.AppRun, error) {
	out := []*models.AppRun{}
	for _, r := range f.rows {
		if r.TenantID == filter.TenantID && r.AppID == filter.AppID && (filter.Status == "" || string(r.Status) == filter.Status) {
			copied := *r
			out = append(out, &copied)
		}
	}
	// Newest first, as the repository does.
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j].StartedAt.After(out[i].StartedAt) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out, nil
}

type fakeRunner struct {
	live       []*models.AppRun
	listErr    error
	started    *models.AppRun
	startCalls int
	by         string
	cancelled  []string
	suspended  []string
}

func (f *fakeRunner) ListRuns(context.Context, *models.App) ([]*models.AppRun, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]*models.AppRun, len(f.live))
	for i, r := range f.live {
		copied := *r
		out[i] = &copied
	}
	return out, nil
}

func (f *fakeRunner) StartRun(_ context.Context, _ *models.App, by string) (*models.AppRun, error) {
	f.startCalls++
	f.by = by
	return f.started, nil
}

func (f *fakeRunner) CancelRun(_ context.Context, _ *models.App, job string) error {
	f.cancelled = append(f.cancelled, job)
	return nil
}

func (f *fakeRunner) SuspendRun(_ context.Context, _ *models.App, job string) error {
	f.suspended = append(f.suspended, job)
	return nil
}

func (f *fakeRunner) RunPods(context.Context, *models.App, string) ([]string, error) {
	return nil, nil
}

type fakeSignals struct{ got []*models.AppSignal }

func (f *fakeSignals) PublishSignal(_ context.Context, s *models.AppSignal) { f.got = append(f.got, s) }

type runFixture struct {
	svc     *services.RunService
	repo    *fakeRuns
	runner  *fakeRunner
	signals *fakeSignals
	app     *models.App
}

func newRunFixture(kind models.AppKind, status models.AppStatus, w *models.Workload) *runFixture {
	app := &models.App{ID: "app-1", Name: "report", Namespace: "report", TenantID: "tenant-a", Kind: kind, Status: status, Health: models.HealthHealthy, Workload: w}
	apps := &fakeAppRepository{apps: map[string]*models.App{"app-1": app}}
	f := &runFixture{repo: &fakeRuns{rows: map[string]*models.AppRun{}}, runner: &fakeRunner{}, signals: &fakeSignals{}, app: app}
	f.svc = services.NewRunService(services.NewAppService(apps, nil, nil, nil, nil, nil, nil), f.repo, f.runner, f.signals, nil, nil)
	return f
}

func liveRun(id string, status models.RunStatus, startedAgo time.Duration) *models.AppRun {
	start := time.Now().Add(-startedAgo)
	r := &models.AppRun{ID: id, JobName: "job-" + id, Trigger: models.TriggerSchedule, Status: models.RunRunning, StartedAt: start}
	if status != models.RunRunning {
		r.Finish(status, "", start.Add(time.Second))
	}
	return r
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var appErr *pkgerrors.AppError
	if !errors.As(err, &appErr) || appErr.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func TestRunNow(t *testing.T) {
	f := newRunFixture(models.AppKindJob, models.AppStatusPaused, nil)
	f.runner.started = liveRun("new", models.RunRunning, 0)
	ctx := models.WithActor(context.Background(), models.Actor{Kind: models.ActorUser, ID: "u1", Email: "maya@acme.test"})

	run, err := f.svc.RunNow(ctx, "app-1", "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if run.AppID != "app-1" || run.TenantID != "tenant-a" || f.runner.by != "maya@acme.test" || f.repo.rows["new"] == nil {
		t.Fatalf("run %+v by %q", run, f.runner.by)
	}
}

func TestRunNowRefusals(t *testing.T) {
	allow := &models.Workload{Schedule: "0 2 * * *", ConcurrencyPolicy: models.ConcurrencyAllow}
	replace := &models.Workload{Schedule: "0 2 * * *", ConcurrencyPolicy: models.ConcurrencyReplace}
	for _, tc := range []struct {
		name   string
		kind   models.AppKind
		status models.AppStatus
		w      *models.Workload
		live   []*models.AppRun
		start  bool // a template exists
		want   string
	}{
		{"web app", models.AppKindWeb, models.AppStatusRunning, nil, nil, true, "VALIDATION_ERROR"},
		{"worker", models.AppKindWorker, models.AppStatusRunning, nil, nil, true, "VALIDATION_ERROR"},
		{"still creating", models.AppKindJob, models.AppStatusCreating, nil, nil, true, "CONFLICT"},
		{"release not applied", models.AppKindJobOnDeploy, models.AppStatusDeploying, nil, nil, true, "CONFLICT"},
		{"couldn't deploy", models.AppKindJob, models.AppStatusError, nil, nil, true, "CONFLICT"},
		{"already running", models.AppKindJob, models.AppStatusPaused, nil, []*models.AppRun{liveRun("a", models.RunRunning, time.Minute)}, true, "CONFLICT"},
		{"replace never stops a run", models.AppKindCron, models.AppStatusScheduled, replace, []*models.AppRun{liveRun("a", models.RunRunning, time.Minute)}, true, "CONFLICT"},
		{"no template yet", models.AppKindJob, models.AppStatusPaused, nil, nil, false, "CONFLICT"},
		{"overlap allowed", models.AppKindCron, models.AppStatusScheduled, allow, []*models.AppRun{liveRun("a", models.RunRunning, time.Minute)}, true, ""},
		{"a finished run doesn't block", models.AppKindJob, models.AppStatusPaused, nil, []*models.AppRun{liveRun("a", models.RunSucceeded, time.Minute)}, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRunFixture(tc.kind, tc.status, tc.w)
			f.runner.live = tc.live
			if tc.start {
				f.runner.started = liveRun("new", models.RunRunning, 0)
			}
			_, err := f.svc.RunNow(context.Background(), "app-1", "tenant-a")
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantCode(t, err, tc.want)
			if tc.start && f.runner.startCalls != 0 {
				t.Fatal("started a run anyway")
			}
		})
	}
}

func TestRunNow_CantReadCurrentRuns_DoesNotStart(t *testing.T) {
	f := newRunFixture(models.AppKindJob, models.AppStatusPaused, nil)
	f.runner.listErr = errors.New("vCluster unreachable")
	if _, err := f.svc.RunNow(context.Background(), "app-1", "tenant-a"); err == nil || f.runner.startCalls != 0 {
		t.Fatalf("err %v, %d starts", err, f.runner.startCalls)
	}
}

func TestRunsOfAnotherTenantAreHidden(t *testing.T) {
	f := newRunFixture(models.AppKindJob, models.AppStatusPaused, nil)
	if _, err := f.svc.ListRuns(context.Background(), "app-1", "tenant-b", "", 0); err == nil {
		t.Fatal("listed another tenant's runs")
	}
	if _, err := f.svc.RunNow(context.Background(), "app-1", "tenant-b"); err == nil || f.runner.startCalls != 0 {
		t.Fatal("ran another tenant's job")
	}
}

func TestSyncKeepsHistoryAfterTheJobIsGone(t *testing.T) {
	f := newRunFixture(models.AppKindCron, models.AppStatusScheduled, nil)
	ctx := context.Background()
	f.runner.live = []*models.AppRun{liveRun("a", models.RunSucceeded, time.Hour)}
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	f.runner.live = nil
	runs, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0)
	if err != nil || len(runs) != 1 || runs[0].Status != models.RunSucceeded {
		t.Fatalf("%v %+v", err, runs)
	}
}

func TestSyncOrphanedRuns(t *testing.T) {
	f := newRunFixture(models.AppKindCron, models.AppStatusScheduled, nil)
	ctx := context.Background()
	f.runner.live = []*models.AppRun{liveRun("old", models.RunRunning, time.Hour), liveRun("fresh", models.RunRunning, time.Second)}
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	f.runner.live = nil
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	if r := f.repo.rows["old"]; r.Status != models.RunCancelled || r.Reason != models.RunReasonRemoved {
		t.Fatalf("old: %+v", r)
	}
	// Its Job may have been created after the list was read.
	if r := f.repo.rows["fresh"]; r.Status != models.RunRunning {
		t.Fatalf("fresh: %+v", r)
	}
}

func TestListRuns_ClusterUnreachable_StillReturnsHistory(t *testing.T) {
	f := newRunFixture(models.AppKindCron, models.AppStatusScheduled, nil)
	f.repo.rows["a"] = &models.AppRun{ID: "a", AppID: "app-1", TenantID: "tenant-a", Status: models.RunSucceeded}
	f.runner.listErr = errors.New("vCluster unreachable")
	runs, err := f.svc.ListRuns(context.Background(), "app-1", "tenant-a", "", 0)
	if err != nil || len(runs) != 1 {
		t.Fatalf("%v %+v", err, runs)
	}
}

func TestCancelRun(t *testing.T) {
	f := newRunFixture(models.AppKindJob, models.AppStatusPaused, nil)
	ctx := context.Background()
	f.runner.live = []*models.AppRun{liveRun("a", models.RunRunning, time.Minute)}
	run, err := f.svc.CancelRun(ctx, "app-1", "tenant-a", "a")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != models.RunCancelled || run.FinishedAt == nil || len(f.runner.cancelled) != 1 || f.runner.cancelled[0] != "job-a" {
		t.Fatalf("%+v %v", run, f.runner.cancelled)
	}
	// The Job can still be terminating: that doesn't undo the cancel.
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	if f.repo.rows["a"].Status != models.RunCancelled {
		t.Fatalf("after sync: %+v", f.repo.rows["a"])
	}
	_, err = f.svc.CancelRun(ctx, "app-1", "tenant-a", "a")
	wantCode(t, err, "CONFLICT")

	_, err = f.svc.CancelRun(ctx, "app-1", "tenant-a", "nope")
	wantCode(t, err, "NOT_FOUND")
}

func TestCancelRun_ReleaseRunIsSuspendedNotDeleted(t *testing.T) {
	f := newRunFixture(models.AppKindJobOnDeploy, models.AppStatusRunning, nil)
	ctx := context.Background()
	release := liveRun("a", models.RunRunning, time.Minute)
	release.JobName = f.app.Name
	f.runner.live = []*models.AppRun{release, liveRun("b", models.RunRunning, time.Minute)}

	run, err := f.svc.CancelRun(ctx, "app-1", "tenant-a", "a")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != models.RunCancelled || len(f.runner.cancelled) != 0 || len(f.runner.suspended) != 1 || f.runner.suspended[0] != f.app.Name {
		t.Fatalf("%+v cancelled=%v suspended=%v", run, f.runner.cancelled, f.runner.suspended)
	}

	// A Run now copy isn't Flux's, so it's deleted as usual.
	if _, err := f.svc.CancelRun(ctx, "app-1", "tenant-a", "b"); err != nil {
		t.Fatal(err)
	}
	if len(f.runner.cancelled) != 1 || f.runner.cancelled[0] != "job-b" || len(f.runner.suspended) != 1 {
		t.Fatalf("cancelled=%v suspended=%v", f.runner.cancelled, f.runner.suspended)
	}
}

func TestRunSignals(t *testing.T) {
	ctx := context.Background()
	f := newRunFixture(models.AppKindCron, models.AppStatusScheduled, nil)
	code := 137
	failed := liveRun("a", models.RunFailed, time.Minute)
	failed.Reason, failed.ExitCode = models.RunReasonOOMKilled, &code
	f.runner.live = []*models.AppRun{failed}

	// Seen on two page loads: one signal.
	for i := 0; i < 2; i++ {
		if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.signals.got) != 1 {
		t.Fatalf("%d signals", len(f.signals.got))
	}
	s := f.signals.got[0]
	if s.Kind != models.SignalJobFailed || s.Severity != "high" || s.Summary != "report ran out of memory on its last run." || s.AppID != "app-1" || s.TenantID != "tenant-a" {
		t.Fatalf("signal: %+v", s)
	}

	// Still failing: another signal, added to the same incident.
	f.runner.live = []*models.AppRun{liveRun("b", models.RunFailed, 30*time.Second)}
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	if len(f.signals.got) != 2 || f.signals.got[1].Kind != models.SignalJobFailed {
		t.Fatalf("second failure: %+v", f.signals.got)
	}

	// Success after a failure closes the loop, once.
	f.runner.live = []*models.AppRun{liveRun("c", models.RunSucceeded, 10*time.Second)}
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	if len(f.signals.got) != 3 || f.signals.got[2].Kind != models.SignalRecovered {
		t.Fatalf("recovery: %+v", f.signals.got)
	}

	// Success after a success is nothing to report.
	f.runner.live = []*models.AppRun{liveRun("d", models.RunSucceeded, time.Second)}
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	if len(f.signals.got) != 3 {
		t.Fatalf("%d signals", len(f.signals.got))
	}
}

func TestOldFailuresAndCancelsRaiseNoSignal(t *testing.T) {
	ctx := context.Background()
	f := newRunFixture(models.AppKindCron, models.AppStatusScheduled, nil)
	f.runner.live = []*models.AppRun{liveRun("old", models.RunFailed, 24*time.Hour)}
	if _, err := f.svc.ListRuns(ctx, "app-1", "tenant-a", "", 0); err != nil {
		t.Fatal(err)
	}
	f.runner.live = []*models.AppRun{liveRun("going", models.RunRunning, time.Minute)}
	if _, err := f.svc.CancelRun(ctx, "app-1", "tenant-a", "going"); err != nil {
		t.Fatal(err)
	}
	if len(f.signals.got) != 0 {
		t.Fatalf("signals: %+v", f.signals.got)
	}
}

func TestPauseOnlyAppliesToSchedules(t *testing.T) {
	ctx := context.Background()
	f := newRunFixture(models.AppKindCron, models.AppStatusScheduled, &models.Workload{Schedule: "0 2 * * *"})
	apps := &fakeAppRepository{apps: map[string]*models.App{"app-1": f.app}}
	svc := services.NewAppService(apps, nil, nil, nil, nil, nil, nil)
	app, err := svc.SetScheduleSuspended(ctx, "app-1", "tenant-a", true)
	if err != nil || !app.Workload.Suspended || app.Workload.Schedule != "0 2 * * *" {
		t.Fatalf("%v %+v", err, app)
	}
	apps.apps["app-1"].Kind = models.AppKindJob
	_, err = svc.SetScheduleSuspended(ctx, "app-1", "tenant-a", true)
	wantCode(t, err, "VALIDATION_ERROR")
}

func TestSchedulePreview(t *testing.T) {
	after := time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC)
	got, err := services.SchedulePreview("0 2 * * *", "Europe/London", 2, after)
	if err != nil {
		t.Fatal(err)
	}
	// London's clocks change on the 29th: it's still 02:00 there, in BST.
	if len(got) != 2 || got[1].Location().String() != "Europe/London" || got[1].Hour() != 2 {
		t.Fatalf("%v", got)
	}
	if got, err := services.SchedulePreview("0 * * * *", "", 0, after); err != nil || len(got) != 5 || got[0].Location() != time.UTC {
		t.Fatalf("defaults: %v %v", err, got)
	}
	if got, err := services.SchedulePreview("0 * * * *", "", 500, after); err != nil || len(got) != 20 {
		t.Fatalf("cap: %v %d", err, len(got))
	}
	if got, err := services.SchedulePreview("0 0 31 2 *", "", 5, after); err != nil || len(got) != 0 {
		t.Fatalf("never fires: %v %v", err, got)
	}
	for _, tc := range [][2]string{{"daily", ""}, {"", ""}, {"0 2 * * *", "Mars/Olympus"}, {"0 2 * * *", "Local"}} {
		_, err := services.SchedulePreview(tc[0], tc[1], 1, after)
		wantCode(t, err, "VALIDATION_ERROR")
	}
}
