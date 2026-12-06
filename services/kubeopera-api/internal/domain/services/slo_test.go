package services

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// ---- fakes ----

type sloRepoFake struct {
	mu       sync.Mutex
	slos     map[string]*models.SLO
	samples  map[string]map[int64]models.SLOSample
	defaults map[string]bool
	alerts   map[string]bool
}

func newSLORepoFake() *sloRepoFake {
	return &sloRepoFake{slos: map[string]*models.SLO{}, samples: map[string]map[int64]models.SLOSample{}, defaults: map[string]bool{}, alerts: map[string]bool{}}
}

func (f *sloRepoFake) CreateSLO(_ context.Context, s *models.SLO) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, x := range f.slos {
		if x.AppID == s.AppID && x.Kind == s.Kind {
			return ports.ErrSLOExists
		}
	}
	c := *s
	f.slos[s.ID] = &c
	return nil
}
func (f *sloRepoFake) UpdateSLO(_ context.Context, s *models.SLO) error {
	c := *s
	f.slos[s.ID] = &c
	return nil
}
func (f *sloRepoFake) DeleteSLO(_ context.Context, tenantID, id string) error {
	if s, ok := f.slos[id]; ok && s.TenantID == tenantID {
		delete(f.slos, id)
	}
	return nil
}
func (f *sloRepoFake) GetSLO(_ context.Context, tenantID, id string) (*models.SLO, error) {
	s, ok := f.slos[id]
	if !ok || s.TenantID != tenantID {
		return nil, ports.ErrSLONotFound
	}
	c := *s
	return &c, nil
}
func (f *sloRepoFake) ListSLOs(_ context.Context, tenantID, cs string) ([]models.SLO, error) {
	var out []models.SLO
	for _, s := range f.slos {
		if s.TenantID == tenantID && s.CloudSpaceID == cs {
			out = append(out, *s)
		}
	}
	return out, nil
}
func (f *sloRepoFake) ListEnabledSLOs(context.Context) ([]models.SLO, error) {
	var out []models.SLO
	for _, s := range f.slos {
		if s.Enabled {
			out = append(out, *s)
		}
	}
	return out, nil
}
func (f *sloRepoFake) RecordSLOSamples(_ context.Context, samples []models.SLOSample) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range samples {
		if f.samples[s.SLOID] == nil {
			f.samples[s.SLOID] = map[int64]models.SLOSample{}
		}
		if _, dup := f.samples[s.SLOID][s.Hour.Unix()]; !dup {
			f.samples[s.SLOID][s.Hour.Unix()] = s
		}
	}
	return nil
}
func (f *sloRepoFake) SLOSamples(_ context.Context, ids []string, from, to time.Time) ([]models.SLOSample, error) {
	var out []models.SLOSample
	for _, id := range ids {
		for _, s := range f.samples[id] {
			if !s.Hour.Before(from) && s.Hour.Before(to) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}
func (f *sloRepoFake) SampledHours(_ context.Context, id string, from, to time.Time) (map[int64]bool, error) {
	out := map[int64]bool{}
	for k, s := range f.samples[id] {
		if !s.Hour.Before(from) && s.Hour.Before(to) {
			out[k] = true
		}
	}
	return out, nil
}
func (f *sloRepoFake) PruneSLOSamples(context.Context, time.Time) error { return nil }
func (f *sloRepoFake) MarkDefaultsApplied(_ context.Context, appID string) (bool, error) {
	first := !f.defaults[appID]
	f.defaults[appID] = true
	return first, nil
}
func (f *sloRepoFake) MarkSLOAlert(_ context.Context, id, sev string, p time.Time) (bool, error) {
	k := id + sev + p.String()
	first := !f.alerts[k]
	f.alerts[k] = true
	return first, nil
}
func (f *sloRepoFake) UnmarkSLOAlert(_ context.Context, id, sev string, p time.Time) error {
	delete(f.alerts, id+sev+p.String())
	return nil
}

// seriesFake answers instant queries with a function of the query.
type seriesFake struct {
	mu      sync.Mutex
	queries []string
	answer  func(q string, at time.Time) []ports.VectorSample
	err     error
}

func (s *seriesFake) QueryVector(_ context.Context, q string, at time.Time) ([]ports.VectorSample, error) {
	s.mu.Lock()
	s.queries = append(s.queries, q)
	s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return s.answer(q, at), nil
}
func (s *seriesFake) QueryRangeSeries(context.Context, string, time.Time, time.Time, time.Duration) ([]ports.RangeSeries, error) {
	return nil, s.err
}

func one(v float64) []ports.VectorSample {
	return []ports.VectorSample{{Labels: map[string]string{}, Value: v}}
}

type uptimeFake struct{ checks, up int }

func (u uptimeFake) UptimeCounts(context.Context, string, time.Time, time.Time) (int, int, error) {
	return u.checks, u.up, nil
}

type signalsFake struct {
	mu   sync.Mutex
	sent []*models.AppSignal
}

func (s *signalsFake) PublishSignal(_ context.Context, sig *models.AppSignal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sig)
}

type emailFake struct{ to []string }

func (e *emailFake) SendEmail(_ context.Context, to, _, _, _ string) error {
	e.to = append(e.to, to)
	return nil
}

var sloNow = time.Date(2026, 11, 18, 12, 30, 0, 0, time.UTC)

var shopApp = &models.App{
	ID: "app-1", Name: "shop", TenantID: "t1", CloudSpaceID: "cs-1", Namespace: "shop",
	TenantCRName: "cs-1-dev", Status: models.AppStatusRunning, Kind: models.AppKindWeb,
}

func newSLOService(repo *sloRepoFake, prom *seriesFake, up ports.UptimeCounter) *SLOService {
	var series ports.MetricsSeriesQuerier
	if prom != nil {
		series = prom
	}
	s := NewSLOService(repo, appsFake{apps: map[string]*models.App{"app-1": shopApp}}, twoEnvs, series, up, zap.NewNop())
	s.now = func() time.Time { return sloNow }
	return s
}

func f(v float64) *float64 { return &v }

// ---- budget arithmetic ----

func TestBudgetArithmetic(t *testing.T) {
	g := GoodTotal{Good: 9990, Total: 10000} // 99.9% against 99.5%
	if b, _ := BurnRate(g, 0.995); math.Abs(b-0.2) > 1e-9 {
		t.Errorf("burn = %v, want 0.2", b)
	}
	if r, _ := BudgetRemaining(g, 0.995); math.Abs(r-0.8) > 1e-9 {
		t.Errorf("remaining = %v, want 0.8", r)
	}
	over := GoodTotal{Good: 980, Total: 1000} // 98% against 99.5%: 4x the budget
	if r, _ := BudgetRemaining(over, 0.995); math.Abs(r-(-3)) > 1e-9 {
		t.Errorf("overspent remaining = %v, want -3", r)
	}
	if _, ok := (GoodTotal{}).SLI(); ok {
		t.Error("no events must be no data, not 0% or 100%")
	}
	if m := AllowedBadMinutes(0.995, 30); math.Abs(m-216) > 1e-9 {
		t.Errorf("allowed minutes = %v, want 216", m)
	}
}

func TestBurnAlertNeedsBothWindows(t *testing.T) {
	cases := []struct {
		burns map[string]*float64
		want  string
	}{
		{map[string]*float64{"1h": f(20), "5m": f(15), "6h": f(3), "30m": f(3)}, "critical"},
		{map[string]*float64{"1h": f(20), "5m": f(2)}, ""}, // over already
		{map[string]*float64{"6h": f(7), "30m": f(6.5), "1h": f(7), "5m": f(1)}, "high"},
		{map[string]*float64{"6h": f(7)}, ""}, // short window missing
		{map[string]*float64{}, ""},
	}
	for i, c := range cases {
		if got := BurnAlert(c.burns); got != c.want {
			t.Errorf("case %d: got %q, want %q", i, got, c.want)
		}
	}
}

func TestSLOStatus(t *testing.T) {
	if s := SLOStatus(GoodTotal{}, 0.995, nil); s != SLOStatusNoData {
		t.Errorf("no data: %s", s)
	}
	if s := SLOStatus(GoodTotal{Good: 98, Total: 100}, 0.995, nil); s != SLOStatusBreaching {
		t.Errorf("breaching: %s", s)
	}
	if s := SLOStatus(GoodTotal{Good: 9999, Total: 10000}, 0.995, f(3)); s != SLOStatusAtRisk {
		t.Errorf("fast 6h burn: %s", s)
	}
	if s := SLOStatus(GoodTotal{Good: 99600, Total: 100000}, 0.995, f(0.5)); s != SLOStatusAtRisk {
		t.Errorf("under a quarter of budget left: %s", s)
	}
	if s := SLOStatus(GoodTotal{Good: 9999, Total: 10000}, 0.995, f(0.5)); s != SLOStatusHealthy {
		t.Errorf("healthy: %s", s)
	}
}

func TestLatencyThresholdSnapsToABucket(t *testing.T) {
	for in, want := range map[int]int{1: 5, 300: 500, 500: 500, 501: 1000, 10000: 10000, 10001: 0, 0: 0, -5: 0} {
		if got := SnapLatencyThreshold(in); got != want {
			t.Errorf("snap(%d) = %d, want %d", in, got, want)
		}
	}
	if m := leMatcher(500); m != `le=~"^(?:0\\.5)$"` {
		t.Errorf("le for 500ms: %s", m)
	}
	if m := leMatcher(1000); m != `le=~"^(?:1|1\\.0)$"` {
		t.Errorf("le for 1s must match both formats: %s", m)
	}
}

// ---- definitions ----

func TestCreateSLOValidatesAndOwnsTheApp(t *testing.T) {
	ctx := context.Background()
	s := newSLOService(newSLORepoFake(), nil, nil)

	if _, err := s.Create(ctx, "t2", "cs-1", "u", "a@x.io", SLOInput{AppID: "app-1", Kind: models.SLOAvailability, Target: 0.99}); !errors.Is(err, ErrUnknownApp) {
		t.Fatalf("another tenant's app: %v", err)
	}
	if _, err := s.Create(ctx, "t1", "cs-other", "u", "a@x.io", SLOInput{AppID: "app-1", Kind: models.SLOAvailability, Target: 0.99}); !errors.Is(err, ErrUnknownApp) {
		t.Fatalf("app in another cloudspace: %v", err)
	}
	if _, err := s.Create(ctx, "t1", "cs-1", "u", "a@x.io", SLOInput{AppID: "app-1", Kind: models.SLOAvailability, Target: 0.5}); !errors.Is(err, ErrSLOInvalid) {
		t.Fatalf("target 50%%: %v", err)
	}
	if _, err := s.Create(ctx, "t1", "cs-1", "u", "a@x.io", SLOInput{AppID: "app-1", Kind: "throughput", Target: 0.99}); !errors.Is(err, ErrSLOInvalid) {
		t.Fatalf("unknown kind: %v", err)
	}

	lat, err := s.Create(ctx, "t1", "cs-1", "u", "a@x.io", SLOInput{AppID: "app-1", Kind: models.SLOLatency, Target: 0.95, LatencyThresholdMs: 300, Source: models.SLOSourceUptime})
	if err != nil {
		t.Fatal(err)
	}
	if lat.LatencyThresholdMs != 500 || lat.Source != models.SLOSourceRequests || lat.WindowDays != 30 || lat.NotifyEmail != "a@x.io" {
		t.Fatalf("defaults: %+v", lat)
	}
	if _, err := s.Create(ctx, "t1", "cs-1", "u", "a@x.io", SLOInput{AppID: "app-1", Kind: models.SLOLatency, Target: 0.99, LatencyThresholdMs: 100}); !errors.Is(err, ErrSLOExists) {
		t.Fatalf("second latency SLO: %v", err)
	}

	// Another tenant or cloudspace can't see, change or delete it.
	if _, err := s.Update(ctx, "t2", "cs-1", lat.ID, SLOInput{Target: 0.99}); !errors.Is(err, ErrSLONotFound) {
		t.Fatalf("update by another tenant: %v", err)
	}
	if err := s.Delete(ctx, "t1", "cs-other", lat.ID); !errors.Is(err, ErrSLONotFound) {
		t.Fatalf("delete through another cloudspace: %v", err)
	}
	none := ""
	upd, err := s.Update(ctx, "t1", "cs-1", lat.ID, SLOInput{Target: 0.99, NotifyEmail: &none})
	if err != nil || upd.Target != 0.99 || upd.NotifyEmail != "" || upd.Kind != models.SLOLatency {
		t.Fatalf("update: %+v %v", upd, err)
	}
}

// ---- measuring ----

func TestSLIQueriesArePinnedToTheApp(t *testing.T) {
	sel := selectorsFor([]string{"vcluster-dev"}, "shop").ingress
	for _, slo := range []*models.SLO{
		{Kind: models.SLOAvailability},
		{Kind: models.SLOLatency, LatencyThresholdMs: 250},
	} {
		good, total, bad := sliQueries(slo, sel, time.Hour)
		for _, q := range []string{good, total, bad} {
			if q == "" {
				continue
			}
			if !strings.Contains(q, `exported_namespace=~"^(?:vcluster-dev)$"`) || !strings.Contains(q, `ingress=~".+-x-shop-x-.+"`) || !strings.Contains(q, "[3600s]") {
				t.Errorf("%s query not pinned: %s", slo.Kind, q)
			}
		}
	}
}

func TestAutoAvailabilityFallsBackToChecksWhenQuiet(t *testing.T) {
	ctx := context.Background()
	slo := &models.SLO{AppID: "app-1", Kind: models.SLOAvailability, Source: models.SLOSourceAuto, Target: 0.995}
	tgt := &sloTarget{ingressSel: "x"}

	quiet := &seriesFake{answer: func(q string, at time.Time) []ports.VectorSample {
		if strings.Contains(q, `status=~"5.."`) {
			return one(1)
		}
		return one(3) // 3 requests, one failed: too few to judge by
	}}
	s := newSLOService(newSLORepoFake(), quiet, uptimeFake{checks: 60, up: 60})
	g, src, err := s.measure(ctx, slo, tgt, sloNow, time.Hour)
	if err != nil || src != models.SLOSourceUptime || g.Total != 60 || g.Good != 60 {
		t.Fatalf("quiet hour: %+v %s %v", g, src, err)
	}

	busy := &seriesFake{answer: func(q string, at time.Time) []ports.VectorSample {
		if strings.Contains(q, `status=~"5.."`) {
			return one(10)
		}
		return one(1000)
	}}
	s = newSLOService(newSLORepoFake(), busy, uptimeFake{checks: 60, up: 60})
	g, src, err = s.measure(ctx, slo, tgt, sloNow, time.Hour)
	if err != nil || src != models.SLOSourceRequests || g.Good != 990 || g.Total != 1000 {
		t.Fatalf("busy hour: %+v %s %v", g, src, err)
	}

	// Prometheus down: availability still runs on checks.
	s = newSLOService(newSLORepoFake(), &seriesFake{err: errors.New("down")}, uptimeFake{checks: 60, up: 59})
	g, src, err = s.measure(ctx, slo, tgt, sloNow, time.Hour)
	if err != nil || src != models.SLOSourceUptime || g.Good != 59 {
		t.Fatalf("Prometheus down: %+v %s %v", g, src, err)
	}
}

// ---- background ----

func TestSamplerFillsGapsOnceAndSkipsEmptyHours(t *testing.T) {
	ctx := context.Background()
	repo := newSLORepoFake()
	created := sloNow.Add(-48 * time.Hour)
	repo.slos["s1"] = &models.SLO{ID: "s1", TenantID: "t1", CloudSpaceID: "cs-1", AppID: "app-1", Kind: models.SLOAvailability,
		Source: models.SLOSourceRequests, Target: 0.995, WindowDays: 30, Enabled: true, CreatedAt: created}
	end := sloNow.Add(-sloSampleAfter).Truncate(time.Hour)
	// Two hours already recorded by another replica.
	_ = repo.RecordSLOSamples(ctx, []models.SLOSample{
		{SLOID: "s1", Hour: end.Add(-time.Hour), Good: 1, Total: 1},
		{SLOID: "s1", Hour: end.Add(-5 * time.Hour), Good: 1, Total: 1},
	})
	prom := &seriesFake{answer: func(q string, at time.Time) []ports.VectorSample {
		if at.Hour()%4 == 0 {
			return nil // a quiet hour: no requests at all
		}
		if strings.Contains(q, `status=~"5.."`) {
			return one(2)
		}
		return one(200)
	}}
	s := newSLOService(repo, prom, nil)
	s.SampleOnce(ctx)
	got := len(repo.samples["s1"])
	if got < 18 || got > 24 {
		t.Fatalf("after one run: %d samples, want 22 minus quiet hours", got)
	}
	if repo.samples["s1"][end.Add(-time.Hour).Unix()].Total != 1 {
		t.Fatal("an hour sampled before was counted again")
	}
	for _, smp := range repo.samples["s1"] {
		if smp.Total == 0 {
			t.Fatal("an hour with no requests must be a gap, not a sample")
		}
		if !smp.Hour.Before(end) {
			t.Fatalf("unfinished hour sampled: %v", smp.Hour)
		}
	}
	before := len(prom.queries)
	quietHours := 22 - (got - 2)
	s.SampleOnce(ctx)
	// Only the quiet hours are asked again; nothing new is stored.
	if len(repo.samples["s1"]) != got || len(prom.queries)-before > quietHours*2+2 {
		t.Fatalf("second run: %d samples, %d queries", len(repo.samples["s1"]), len(prom.queries)-before)
	}
}

func TestDefaultsAreAppliedOnce(t *testing.T) {
	ctx := context.Background()
	repo := newSLORepoFake()
	s := newSLOService(repo, nil, nil)
	s.apps = appsListFake{appsFake: appsFake{apps: map[string]*models.App{"app-1": shopApp}}}
	s.ApplyDefaults(ctx)
	if len(repo.slos) != 2 {
		t.Fatalf("want availability and latency defaults, got %d", len(repo.slos))
	}
	for id := range repo.slos {
		delete(repo.slos, id)
	}
	s.ApplyDefaults(ctx)
	if len(repo.slos) != 0 {
		t.Fatal("deleted defaults came back")
	}
}

func TestBurnAlertGoesOutOncePerPeriod(t *testing.T) {
	ctx := context.Background()
	repo := newSLORepoFake()
	repo.slos["s1"] = &models.SLO{ID: "s1", TenantID: "t1", CloudSpaceID: "cs-1", AppID: "app-1", AppName: "shop",
		Kind: models.SLOAvailability, Source: models.SLOSourceRequests, Target: 0.995, WindowDays: 30,
		NotifyEmail: "ops@x.io", Enabled: true}
	// Half the requests fail: a burn of 100x in every window.
	prom := &seriesFake{answer: func(q string, at time.Time) []ports.VectorSample {
		if strings.Contains(q, `status=~"5.."`) {
			return one(500)
		}
		return one(1000)
	}}
	signals, email := &signalsFake{}, &emailFake{}
	s := newSLOService(repo, prom, nil).WithAlerts(signals, email, "https://app.example")
	s.EvaluateOnce(ctx)
	s.EvaluateOnce(ctx)
	if len(signals.sent) != 1 || len(email.to) != 1 {
		t.Fatalf("want one signal and one email, got %d and %d", len(signals.sent), len(email.to))
	}
	sig := signals.sent[0]
	if sig.Kind != models.SignalSLOBurn || sig.Severity != "critical" || sig.HostNamespace != "vcluster-dev" || sig.AppID != "app-1" {
		t.Fatalf("signal: %+v", sig)
	}
	if email.to[0] != "ops@x.io" {
		t.Fatalf("email to %v", email.to)
	}

	// A healthy SLO alerts nothing.
	healthy := &seriesFake{answer: func(q string, at time.Time) []ports.VectorSample {
		if strings.Contains(q, `status=~"5.."`) {
			return nil
		}
		return one(1000)
	}}
	signals2 := &signalsFake{}
	newSLOService(repo, healthy, nil).WithAlerts(signals2, nil, "").EvaluateOnce(ctx)
	if len(signals2.sent) != 0 {
		t.Fatal("a healthy SLO alerted")
	}
}

func TestReportAndHistoryFromSamples(t *testing.T) {
	ctx := context.Background()
	repo := newSLORepoFake()
	repo.slos["s1"] = &models.SLO{ID: "s1", TenantID: "t1", CloudSpaceID: "cs-1", AppID: "app-1", AppName: "shop",
		Kind: models.SLOAvailability, Source: models.SLOSourceUptime, Target: 0.99, WindowDays: 7, Enabled: true}
	hour := sloNow.Truncate(time.Hour)
	var samples []models.SLOSample
	for i := 1; i <= 48; i++ {
		samples = append(samples, models.SLOSample{SLOID: "s1", Hour: hour.Add(-time.Duration(i) * time.Hour), Good: 59, Total: 60, Source: models.SLOSourceUptime})
	}
	_ = repo.RecordSLOSamples(ctx, samples)
	s := newSLOService(repo, nil, uptimeFake{checks: 60, up: 60})

	list, err := s.List(ctx, "t1", "cs-1", "", "")
	if err != nil || len(list.SLOs) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	r := list.SLOs[0]
	if r.SLI == nil || math.Abs(*r.SLI-59.0/60) > 1e-9 || r.HoursCounted != 48 || r.Environment != "vcluster-dev" {
		t.Fatalf("report: %+v", r)
	}
	// 1.67% errors against a 1% budget: breaching.
	if r.Status != SLOStatusBreaching || list.Summary["breaching"] != 1 || list.Summary["total"] != 1 {
		t.Fatalf("status %s, summary %v", r.Status, list.Summary)
	}
	if other, _ := s.List(ctx, "t2", "cs-1", "", ""); len(other.SLOs) != 0 {
		t.Fatal("another tenant listed the SLO")
	}

	hist, err := s.History(ctx, "t1", "cs-1", "s1", "7d")
	if err != nil || len(hist.Points) != 7 {
		t.Fatalf("history: %+v %v", hist, err)
	}
	last := hist.Points[len(hist.Points)-1]
	if last.SLI == nil || last.BudgetRemaining == nil {
		t.Fatalf("last day: %+v", last)
	}
	if hist.Points[0].SLI != nil {
		t.Fatal("a day with no samples must have no SLI")
	}
	if _, err := s.History(ctx, "t1", "cs-1", "s1", "1y"); !errors.Is(err, ErrInvalidRange) {
		t.Fatalf("bad range: %v", err)
	}
}

// appsListFake lists its apps.
type appsListFake struct{ appsFake }

func (a appsListFake) FindAll(context.Context, ports.AppFilter) ([]*models.App, int, error) {
	var out []*models.App
	for _, app := range a.apps {
		out = append(out, app)
	}
	return out, len(out), nil
}
