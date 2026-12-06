package services

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type fakeUptimeRepo struct {
	mu      sync.Mutex
	samples []models.UptimeSample
	totals  []models.UptimeTotal
	err     error

	everUp    map[string]bool
	everUpErr error
}

func (f *fakeUptimeRepo) RecordUptime(_ context.Context, s []models.UptimeSample) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.samples = append(f.samples, s...)
	return nil
}

func (f *fakeUptimeRepo) UptimeByAppDay(context.Context, string, string, time.Time, time.Time) ([]models.UptimeTotal, error) {
	return f.totals, f.err
}

func (f *fakeUptimeRepo) HasBeenUp(_ context.Context, appID string) (bool, error) {
	if f.everUpErr != nil {
		return false, f.everUpErr
	}
	return f.everUp[appID], nil
}

func (f *fakeUptimeRepo) PruneUptime(context.Context, time.Time) error { return nil }

type fakeReportSpend struct {
	reports map[string]*SpendReport
	err     map[string]error
	args    []string
}

func (f *fakeReportSpend) Spend(_ context.Context, tenantID, cloudSpaceID, month, region, currency string) (*SpendReport, error) {
	f.args = append(f.args, strings.Join([]string{tenantID, cloudSpaceID, month, region, currency}, "|"))
	if err := f.err[cloudSpaceID]; err != nil {
		return nil, err
	}
	return f.reports[cloudSpaceID], nil
}

type fakeDeployCounter struct {
	n   int
	err error
}

func (f fakeDeployCounter) CountDeploys(context.Context, string, string, time.Time, time.Time) (int, error) {
	return f.n, f.err
}

type fakeIncidentReporter struct {
	counts *ports.IncidentCounts
	err    error
	auth   string
}

func (f *fakeIncidentReporter) Counts(_ context.Context, authorization, _ string, _, _ time.Time) (*ports.IncidentCounts, error) {
	f.auth = authorization
	return f.counts, f.err
}

func reportDay(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }

func TestBuildUptimeReport(t *testing.T) {
	rep := buildUptimeReport([]models.UptimeTotal{
		{Day: reportDay(2), AppID: "a", AppName: "shop", Checks: 1440, UpChecks: 1430},
		{Day: reportDay(1), AppID: "a", AppName: "shop", Checks: 1440, UpChecks: 1440},
		{Day: reportDay(1), AppID: "b", AppName: "api", Checks: 1440, UpChecks: 1440},
	})
	if rep.Checks != 4320 || rep.DownMinutes != 10 || rep.Pct != 99.76 {
		t.Fatalf("overall = %+v", rep)
	}
	if len(rep.Days) != 2 || rep.Days[0].Date != "2026-11-01" || rep.Days[0].Pct != 100 || rep.Days[1].DownMinutes != 10 {
		t.Fatalf("days = %+v", rep.Days)
	}
	if len(rep.Apps) != 2 || rep.Apps[0].AppName != "shop" || rep.Apps[1].Pct != 100 {
		t.Fatalf("apps = %+v", rep.Apps)
	}
}

func TestUptimeNeverRoundsUpToPerfect(t *testing.T) {
	rep := buildUptimeReport([]models.UptimeTotal{{Day: reportDay(1), AppID: "a", Checks: 100000, UpChecks: 99999}})
	if rep.Pct != 99.99 {
		t.Fatalf("pct = %v", rep.Pct)
	}
}

func TestMonthlyReportKeepsWhatItCanRead(t *testing.T) {
	spend := &fakeReportSpend{reports: map[string]*SpendReport{"cs1": {Month: "2026-11", From: reportDay(1), To: reportDay(1).AddDate(0, 1, 0)}}}
	incidents := &fakeIncidentReporter{err: errors.New("incident-manager is down")}
	s := NewMonthlyReportService(&fakeUptimeRepo{err: errors.New("db")}, spend, fakeDeployCounter{n: 7}, incidents)
	rep, err := s.Report(context.Background(), "Bearer t", "t1", "cs1", "2026-11", "eu-west-2", "GBP")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Uptime != nil || rep.Incidents != nil || rep.Deploys == nil || *rep.Deploys != 7 || rep.Spend == nil {
		t.Fatalf("report = %+v", rep)
	}
	if incidents.auth != "Bearer t" {
		t.Fatalf("authorization = %q", incidents.auth)
	}
	if want := "t1|cs1|2026-10|eu-west-2|GBP"; spend.args[1] != want {
		t.Fatalf("previous month args = %q, want %q", spend.args[1], want)
	}
}

func TestMonthlyReportInvalidMonth(t *testing.T) {
	spend := &fakeReportSpend{err: map[string]error{"cs1": ErrInvalidMonth}}
	s := NewMonthlyReportService(&fakeUptimeRepo{}, spend, fakeDeployCounter{}, nil)
	if _, err := s.Report(context.Background(), "", "t1", "cs1", "nope", "", ""); !errors.Is(err, ErrInvalidMonth) {
		t.Fatalf("err = %v", err)
	}
}

type uptimeApps struct {
	ports.AppRepository
	apps []*models.App
}

func (u uptimeApps) FindAll(_ context.Context, f ports.AppFilter) ([]*models.App, int, error) {
	if f.Page > 1 {
		return nil, 0, nil
	}
	return u.apps, len(u.apps), nil
}

func TestUptimeProberChecksOnlyAppsMeantToServe(t *testing.T) {
	web := func(id string, status models.AppStatus) *models.App {
		return &models.App{ID: id, Name: id, Status: status, TenantID: "t", CloudSpaceID: "c", Kind: models.AppKindWeb}
	}
	worker := web("worker", models.AppStatusRunning)
	worker.Kind = models.AppKind("worker")
	noTenant := web("no-tenant", models.AppStatusRunning)
	noTenant.TenantID = ""
	custom := web("custom", models.AppStatusRunning)
	custom.Configuration.Domain = "custom.test"
	repo := &fakeUptimeRepo{everUp: map[string]bool{"erroring": true}}
	var mu sync.Mutex
	probed := map[string]bool{}
	p := NewUptimeProber(uptimeApps{apps: []*models.App{
		web("up", models.AppStatusRunning), web("erroring", models.AppStatusError), web("rolling", models.AppStatusDeploying),
		web("stopped", models.AppStatusStopped), web("creating", models.AppStatusCreating), worker, noTenant, custom,
	}}, repo, func(_ context.Context, host string) bool {
		mu.Lock()
		defer mu.Unlock()
		probed[host] = true
		return host != "erroring.test"
	}, func(a *models.App) string { return a.ID + ".test" }, zap.NewNop())
	p.now = func() time.Time { return time.Date(2026, 11, 5, 12, 0, 42, 0, time.UTC) }

	p.ProbeOnce(context.Background())

	want := map[string]bool{"up.test": true, "erroring.test": true, "rolling.test": true, "custom.test": true}
	if len(probed) != len(want) {
		t.Fatalf("probed = %v", probed)
	}
	for host := range want {
		if !probed[host] {
			t.Errorf("%s not probed", host)
		}
	}
	for _, s := range repo.samples {
		if s.Up != (s.AppID != "erroring") {
			t.Errorf("sample = %+v", s)
		}
		if !s.Minute.Equal(time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)) {
			t.Errorf("minute = %v", s.Minute)
		}
	}
}

func TestUptimeProberDropsAnInterruptedCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	repo := &fakeUptimeRepo{}
	p := NewUptimeProber(uptimeApps{apps: []*models.App{{ID: "a", Status: models.AppStatusRunning, TenantID: "t", CloudSpaceID: "c", Kind: models.AppKindWeb}}},
		repo, func(context.Context, string) bool { cancel(); return false }, func(*models.App) string { return "a.test" }, zap.NewNop())
	p.ProbeOnce(ctx)
	if len(repo.samples) != 0 {
		t.Fatalf("samples = %+v", repo.samples)
	}
}

func TestUptimeProberIgnoresFailuresBeforeTheFirstAnswer(t *testing.T) {
	app := &models.App{ID: "new", Name: "new", Status: models.AppStatusRunning, TenantID: "t", CloudSpaceID: "c", Kind: models.AppKindWeb}
	repo := &fakeUptimeRepo{}
	up := false
	p := NewUptimeProber(uptimeApps{apps: []*models.App{app}}, repo,
		func(context.Context, string) bool { return up }, func(*models.App) string { return "new.test" }, zap.NewNop())

	p.ProbeOnce(context.Background())
	if len(repo.samples) != 0 {
		t.Fatalf("a new app's failure counted: %+v", repo.samples)
	}
	up = true
	p.ProbeOnce(context.Background())
	up = false
	p.ProbeOnce(context.Background())
	if len(repo.samples) != 2 || !repo.samples[0].Up || repo.samples[1].Up {
		t.Fatalf("samples = %+v", repo.samples)
	}
}

func TestUptimeProberCountsAFailureWhenTheHistoryCannotBeRead(t *testing.T) {
	app := &models.App{ID: "a", Status: models.AppStatusRunning, TenantID: "t", CloudSpaceID: "c", Kind: models.AppKindWeb}
	repo := &fakeUptimeRepo{everUpErr: errors.New("db")}
	p := NewUptimeProber(uptimeApps{apps: []*models.App{app}}, repo,
		func(context.Context, string) bool { return false }, func(*models.App) string { return "a.test" }, zap.NewNop())
	p.ProbeOnce(context.Background())
	if len(repo.samples) != 1 {
		t.Fatalf("samples = %+v", repo.samples)
	}
}
