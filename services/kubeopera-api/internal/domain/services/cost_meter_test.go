package services

import (
	"context"
	"errors"
	"math"
	"sort"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/pricing"
)

type meterPods struct {
	vcs  map[string][]ports.VClusterNamespace
	pods map[string][]ports.HostPod
	err  map[string]error

	volumes   map[string][]ports.HostVolume
	volumeErr error
}

func (m *meterPods) VClusterNamespaces(_ context.Context, spaceID string) ([]ports.VClusterNamespace, error) {
	return m.vcs[spaceID], nil
}

func (m *meterPods) BoundVolumes(_ context.Context, ns string) ([]ports.HostVolume, error) {
	return m.volumes[ns], m.volumeErr
}

func (m *meterPods) RunningPods(_ context.Context, ns string) ([]ports.HostPod, error) {
	return m.pods[ns], m.err[ns]
}

type meterUsage struct{ samples []models.UsageSample }

func (m *meterUsage) RecordUsage(_ context.Context, s []models.UsageSample) error {
	m.samples = append(m.samples, s...)
	return nil
}

func (m *meterUsage) Utilization(context.Context, string, string, string, time.Time, time.Time, int) ([]models.UtilizationRow, error) {
	return nil, nil
}

func (m *meterUsage) UsageByAppDay(context.Context, string, string, time.Time, time.Time) ([]models.UsageTotal, models.UsageCoverage, error) {
	return nil, models.UsageCoverage{}, nil
}

func TestCostMeterAttributesPodsToAppsAndTheRestToShared(t *testing.T) {
	apps := []*models.App{
		{ID: "a1", Name: "web", Namespace: "default", CloudSpaceID: "cs1", TenantID: "t1"},
		{ID: "a2", Name: "worker", Namespace: "jobs", CloudSpaceID: "cs1", TenantID: "t1", TenantCRName: "cs1-prod"},
		{ID: "a3", Name: "web", Namespace: "default", CloudSpaceID: "cs2", TenantID: "t2"}, // its vCluster isn't Ready
	}
	pods := &meterPods{
		vcs: map[string][]ports.VClusterNamespace{"cs1": {{CRName: "cs1-prod", HostNamespace: "vcluster-prod"}}},
		pods: map[string][]ports.HostPod{"vcluster-prod": {
			{VirtualNamespace: "default", AppName: "web", CPUCores: 0.5, MemGB: 1},
			{VirtualNamespace: "default", AppName: "web", CPUCores: 0.5, MemGB: 1},
			{VirtualNamespace: "jobs", AppName: "worker", CPUCores: 0.25, MemGB: 0.5},
			{VirtualNamespace: "kube-system", AppName: "coredns", CPUCores: 0.1, MemGB: 0.0625},
			{CPUCores: 0.2, MemGB: 0.25},                                       // the vCluster itself
			{VirtualNamespace: "other", AppName: "web", CPUCores: 1, MemGB: 1}, // same name, not the app's namespace
		}},
	}
	usage := &meterUsage{}
	m := NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil)
	m.now = func() time.Time { return time.Date(2026, 11, 3, 10, 7, 30, 0, time.UTC) }
	m.MeterOnce(context.Background())

	sort.Slice(usage.samples, func(i, j int) bool { return usage.samples[i].AppID < usage.samples[j].AppID })
	if len(usage.samples) != 3 {
		t.Fatalf("samples %+v", usage.samples)
	}
	want := []struct {
		id       string
		cpu, mem float64
		pods     int
	}{
		{"", (0.1 + 0.2 + 1) * 300, (0.0625 + 0.25 + 1) * 300, 3},
		{"a1", 1 * 300, 2 * 300, 2},
		{"a2", 0.25 * 300, 0.5 * 300, 1},
	}
	for i, w := range want {
		s := usage.samples[i]
		if s.AppID != w.id || s.CPUCoreSeconds != w.cpu || s.MemGBSeconds != w.mem || s.Pods != w.pods {
			t.Errorf("sample %d = %+v, want %+v", i, s, w)
		}
		if !s.PeriodStart.Equal(time.Date(2026, 11, 3, 10, 5, 0, 0, time.UTC)) || s.PeriodSecs != 300 {
			t.Errorf("window %v/%d", s.PeriodStart, s.PeriodSecs)
		}
		if s.TenantID != "t1" || s.CloudSpaceID != "cs1" || s.HostNamespace != "vcluster-prod" {
			t.Errorf("owner %+v", s)
		}
	}
}

func TestCostMeterSkipsAVClusterItCantRead(t *testing.T) {
	apps := []*models.App{{ID: "a1", Name: "web", Namespace: "default", CloudSpaceID: "cs1", TenantID: "t1"}}
	pods := &meterPods{
		vcs:  map[string][]ports.VClusterNamespace{"cs1": {{CRName: "a", HostNamespace: "ns-a"}, {CRName: "b", HostNamespace: "ns-b"}}},
		pods: map[string][]ports.HostPod{"ns-b": {{VirtualNamespace: "default", AppName: "web", CPUCores: 1, MemGB: 1}}},
		err:  map[string]error{"ns-a": errors.New("forbidden")},
	}
	usage := &meterUsage{}
	NewCostMeter(&watchApps{apps: apps}, pods, usage, time.Minute, nil).MeterOnce(context.Background())
	if len(usage.samples) != 1 || usage.samples[0].HostNamespace != "ns-b" {
		t.Fatalf("samples %+v", usage.samples)
	}
}

func TestSpendReportPricesUsageLikeAQuote(t *testing.T) {
	rates := pricing.DefaultRates()
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	now := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC) // 48 h into the month
	day1, day2 := from, from.AddDate(0, 0, 1)
	// "web": 1 core + 2 GB for 24 h each day; shared: 0.5 core for 24 h on day 2.
	totals := []models.UsageTotal{
		{AppID: "a1", AppName: "web", Day: day1, CPUCoreSeconds: 86400, MemGBSeconds: 2 * 86400},
		{AppID: "a1", AppName: "web", Day: day2, CPUCoreSeconds: 86400, MemGBSeconds: 2 * 86400},
		{Day: day2, CPUCoreSeconds: 0.5 * 86400},
	}
	cov := models.UsageCoverage{Windows: 576, WindowSecs: 300} // 48 metered hours
	mult, fx, cur, err := rates.UsageFactors("eu-west-1", "GBP")
	if err != nil {
		t.Fatal(err)
	}
	rep := buildSpendReport(rates, from, to, now, totals, cov, mult, fx, cur)

	webDaily := (1*0.03 + 2*0.004) * 24 * 1.1 * 0.79 // what the quote's hourly price x 24 gives
	sharedDay := 0.5 * 0.03 * 24 * 1.1 * 0.79
	if got, want := rep.PerApp[0].Cost, money(2*webDaily); got != want {
		t.Errorf("web cost %v, want %v", got, want)
	}
	if rep.PerApp[0].CPUCoreHours != 48 || rep.PerApp[0].MemoryGBHours != 96 {
		t.Errorf("web usage %+v", rep.PerApp[0])
	}
	if got, want := rep.Shared.Cost, money(sharedDay); got != want {
		t.Errorf("shared %v, want %v", got, want)
	}
	toDate := 2*webDaily + sharedDay
	if rep.ToDate != money(toDate) || rep.Currency != "GBP" {
		t.Errorf("to date %v %s, want %v", rep.ToDate, rep.Currency, money(toDate))
	}
	if len(rep.Daily) != 2 || rep.Daily[1].Date != "2026-11-02" || rep.Daily[1].Cost != money(webDaily+sharedDay) {
		t.Errorf("daily %+v", rep.Daily)
	}
	hourly := toDate / 48
	if rep.DailyAvg != money(hourly*24) || rep.ForecastMonthEnd != money(toDate+hourly*28*24) {
		t.Errorf("avg %v forecast %v", rep.DailyAvg, rep.ForecastMonthEnd)
	}
	if rep.Coverage.MeteredHours != 48 || rep.Coverage.ElapsedHours != 48 {
		t.Errorf("coverage %+v", rep.Coverage)
	}

	// Metering only ran for the last 24 of those 48 hours: the gap is
	// forecast at the average too, never left out of the month.
	half := buildSpendReport(rates, from, to, now, totals[1:], models.UsageCoverage{Windows: 288, WindowSecs: 300}, mult, fx, cur)
	halfToDate := webDaily + sharedDay
	if half.ForecastMonthEnd != money(halfToDate/24*(30*24)) || half.Coverage.MeteredHours != 24 {
		t.Errorf("gap forecast %v, want %v (coverage %+v)", half.ForecastMonthEnd, money(halfToDate/24*(30*24)), half.Coverage)
	}
}

func TestSpendReportPastMonthHasNoForecastBeyondItsTotal(t *testing.T) {
	rates := pricing.DefaultRates()
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	totals := []models.UsageTotal{{AppID: "a1", AppName: "web", Day: from, CPUCoreSeconds: 3600}}
	rep := buildSpendReport(rates, from, from.AddDate(0, 1, 0), now, totals, models.UsageCoverage{Windows: 12, WindowSecs: 300}, 1, 1, "USD")
	if rep.ForecastMonthEnd != rep.ToDate || len(rep.Daily) != 31 {
		t.Errorf("forecast %v to date %v days %d", rep.ForecastMonthEnd, rep.ToDate, len(rep.Daily))
	}
}

func TestSpendRejectsBadMonthAndCurrency(t *testing.T) {
	rates := pricing.DefaultRates()
	s := NewSpendService(&meterUsage{}, &rates)
	s.now = func() time.Time { return time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC) }
	for _, tc := range []struct{ month, currency string }{{"2026-13", ""}, {"2026-12", ""}, {"nov", ""}, {"", "JPY"}} {
		if _, err := s.Spend(context.Background(), "t1", "cs1", tc.month, "", tc.currency); err == nil {
			t.Errorf("%+v: no error", tc)
		}
	}
	rep, err := s.Spend(context.Background(), "t1", "cs1", "", "", "")
	if err != nil || rep.Month != "2026-11" || rep.ToDate != 0 || len(rep.Daily) != 2 {
		t.Fatalf("empty month %+v %v", rep, err)
	}
}

type meterRuns struct{ runs []*models.AppRun }

func (m *meterRuns) RunsDuring(_ context.Context, ids []string, from, to time.Time) ([]*models.AppRun, error) {
	out := []*models.AppRun{}
	for _, r := range m.runs {
		wanted := false
		for _, id := range ids {
			wanted = wanted || id == r.AppID
		}
		if wanted && r.StartedAt.Before(to) && (r.FinishedAt == nil || r.FinishedAt.After(from)) {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestCostMeterChargesJobsForTheTimeTheyRan(t *testing.T) {
	at := func(h, m, s int) time.Time { return time.Date(2026, 11, 3, h, m, s, 0, time.UTC) }
	ptr := func(v time.Time) *time.Time { return &v }
	two := 2
	requests := models.Configuration{Resources: models.Resources{Requests: models.ResourceSpec{CPU: "1", Memory: "2Gi"}}}
	apps := []*models.App{
		{ID: "web", Name: "web", Namespace: "web", CloudSpaceID: "cs1", TenantID: "t1", Kind: models.AppKindWeb, Configuration: requests},
		{ID: "nightly", Name: "nightly", Namespace: "nightly", CloudSpaceID: "cs1", TenantID: "t1", Kind: models.AppKindCron, Configuration: requests},
		{ID: "wide", Name: "wide", Namespace: "wide", CloudSpaceID: "cs1", TenantID: "t1", TenantCRName: "prod", Kind: models.AppKindJob, Configuration: requests, Workload: &models.Workload{Parallelism: &two}},
		{ID: "elsewhere", Name: "elsewhere", Namespace: "elsewhere", CloudSpaceID: "cs1", TenantID: "t1", TenantCRName: "not-ready", Kind: models.AppKindJob, Configuration: requests},
	}
	pods := &meterPods{
		vcs: map[string][]ports.VClusterNamespace{"cs1": {{CRName: "prod", HostNamespace: "vc-prod"}}},
		pods: map[string][]ports.HostPod{"vc-prod": {
			{VirtualNamespace: "web", AppName: "web", CPUCores: 1, MemGB: 2},
			// Going as the meter looks: charged from its run, not for 5 minutes.
			{VirtualNamespace: "nightly", AppName: "nightly", CPUCores: 1, MemGB: 2},
			{VirtualNamespace: "wide", AppName: "wide", CPUCores: 1, MemGB: 2},
		}},
	}
	runs := &meterRuns{runs: []*models.AppRun{
		// Inside the 10:00 window, between two looks at the pods: 60s.
		{AppID: "nightly", StartedAt: at(9, 58, 0), RunningAt: ptr(at(10, 1, 0)), FinishedAt: ptr(at(10, 2, 0))}, // waited 3 minutes for a node
		// Two short runs in one window add up: 30s more.
		{AppID: "nightly", StartedAt: at(10, 3, 0), RunningAt: ptr(at(10, 3, 0)), FinishedAt: ptr(at(10, 3, 30))},
		// Cancelled while waiting: never had a pod, so no charge.
		{AppID: "nightly", StartedAt: at(10, 3, 0), FinishedAt: ptr(at(10, 4, 0))},
		// Across the 10:00 window's end: 60s of it there, 120s in the next. x2 pods.
		{AppID: "wide", StartedAt: at(10, 4, 0), RunningAt: ptr(at(10, 4, 0)), FinishedAt: ptr(at(10, 7, 0))},
		// In an environment that isn't Ready: skipped.
		{AppID: "elsewhere", StartedAt: at(10, 1, 0), RunningAt: ptr(at(10, 1, 0)), FinishedAt: ptr(at(10, 2, 0))},
		// Long finished: not in either window.
		{AppID: "nightly", StartedAt: at(9, 0, 0), RunningAt: ptr(at(9, 0, 0)), FinishedAt: ptr(at(9, 1, 0))},
	}}
	usage := &meterUsage{}
	m := NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil).WithRuns(runs)
	m.now = func() time.Time { return at(10, 11, 30) } // settled: 10:05 and 10:00
	m.MeterOnce(context.Background())

	type key struct {
		id     string
		window time.Time
	}
	got := map[key]models.UsageSample{}
	for _, s := range usage.samples {
		got[key{s.AppID, s.PeriodStart}] = s
	}
	check := func(id string, window time.Time, seconds float64, n int) {
		t.Helper()
		s, ok := got[key{id, window}]
		if !ok {
			t.Fatalf("no sample for %s at %v: %+v", id, window, usage.samples)
		}
		if s.CPUCoreSeconds != seconds || s.MemGBSeconds != 2*seconds || s.Pods != n || s.PeriodSecs != 300 || s.HostNamespace != "vc-prod" {
			t.Errorf("%s at %v: %+v, want %vs", id, window, s, seconds)
		}
	}
	check("nightly", at(10, 0, 0), 90, 2)
	check("wide", at(10, 0, 0), 60*2, 2)
	check("wide", at(10, 5, 0), 120*2, 2)
	check("web", at(10, 10, 0), 300, 1) // web apps are metered as before

	if len(usage.samples) != 4 {
		t.Errorf("want 4 samples (no snapshot of job pods, none in shared), got %+v", usage.samples)
	}
}

func TestCostMeterChargesARunStillGoingUpToTheWindowEnd(t *testing.T) {
	apps := []*models.App{{ID: "j", Name: "j", Namespace: "j", CloudSpaceID: "cs1", TenantID: "t1", Kind: models.AppKindCron,
		Configuration: models.Configuration{Resources: models.Resources{Requests: models.ResourceSpec{CPU: "1", Memory: "1Gi"}}}}}
	pods := &meterPods{vcs: map[string][]ports.VClusterNamespace{"cs1": {{CRName: "a", HostNamespace: "ns"}}}}
	start := time.Date(2026, 11, 3, 10, 4, 0, 0, time.UTC)
	usage := &meterUsage{}
	m := NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil).WithRuns(&meterRuns{runs: []*models.AppRun{{AppID: "j", StartedAt: start, RunningAt: &start}, {AppID: "j", StartedAt: start}}})
	m.now = func() time.Time { return time.Date(2026, 11, 3, 10, 11, 30, 0, time.UTC) }
	m.MeterOnce(context.Background())

	total := 0.0
	for _, s := range usage.samples {
		total += s.CPUCoreSeconds
	}
	if total != 60+300 { // 10:04-10:05, then all of 10:05-10:10
		t.Fatalf("metered %v core-seconds: %+v", total, usage.samples)
	}
}

func TestCostMeterWithoutRunHistoryMetersJobPodsAsBefore(t *testing.T) {
	apps := []*models.App{{ID: "j", Name: "j", Namespace: "j", CloudSpaceID: "cs1", TenantID: "t1", Kind: models.AppKindCron}}
	pods := &meterPods{
		vcs:  map[string][]ports.VClusterNamespace{"cs1": {{CRName: "a", HostNamespace: "ns"}}},
		pods: map[string][]ports.HostPod{"ns": {{VirtualNamespace: "j", AppName: "j", CPUCores: 1, MemGB: 1}}},
	}
	usage := &meterUsage{}
	NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil).MeterOnce(context.Background())
	if len(usage.samples) != 1 || usage.samples[0].AppID != "j" || usage.samples[0].CPUCoreSeconds != 300 {
		t.Fatalf("samples %+v", usage.samples)
	}
}

func TestCostMeterRecordsDiskEvenWithNoPods(t *testing.T) {
	apps := []*models.App{
		{ID: "q", Name: "queue", Namespace: "queue", CloudSpaceID: "cs1", TenantID: "t1"},
		{ID: "elsewhere", Name: "other", Namespace: "other", CloudSpaceID: "cs1", TenantID: "t1", TenantCRName: "not-this-one"},
	}
	pods := &meterPods{
		vcs: map[string][]ports.VClusterNamespace{"cs1": {{CRName: "prod", HostNamespace: "vc"}}},
		volumes: map[string][]ports.HostVolume{"vc": {
			{VirtualNamespace: "queue", GB: 5}, {VirtualNamespace: "queue", GB: 1},
			{VirtualNamespace: "other", GB: 9},     // pinned to another environment
			{VirtualNamespace: "unrelated", GB: 7}, // belongs to no app: not charged
		}},
	}
	usage := &meterUsage{}
	NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil).MeterOnce(context.Background())
	if len(usage.samples) != 1 {
		t.Fatalf("samples %+v", usage.samples)
	}
	s := usage.samples[0]
	if s.AppID != "q" || s.DiskGBSeconds != 6*300 || s.DiskSecs != 300 || s.Pods != 0 || s.CPUCoreSeconds != 0 {
		t.Fatalf("sample %+v", s)
	}
}

func TestCostMeterKeepsMeteringPodsIfDisksCantBeRead(t *testing.T) {
	apps := []*models.App{{ID: "a", Name: "web", Namespace: "web", CloudSpaceID: "cs1", TenantID: "t1"}}
	pods := &meterPods{
		vcs:       map[string][]ports.VClusterNamespace{"cs1": {{CRName: "prod", HostNamespace: "vc"}}},
		pods:      map[string][]ports.HostPod{"vc": {{VirtualNamespace: "web", AppName: "web", CPUCores: 1, MemGB: 1}}},
		volumeErr: errors.New("forbidden"),
	}
	usage := &meterUsage{}
	NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil).MeterOnce(context.Background())
	if len(usage.samples) != 1 || usage.samples[0].CPUCoreSeconds != 300 {
		t.Fatalf("samples %+v", usage.samples)
	}
}

func TestSpendPricesDiskBeyondTheIncludedAllowance(t *testing.T) {
	rates := pricing.Rates{DiskPerGBHourUSD: 0.1, DiskIncludedGB: 5}
	day := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	cost := func(gb float64) (float64, float64) {
		rep := buildSpendReport(rates, from, from.AddDate(0, 1, 0), day.Add(time.Hour), []models.UsageTotal{
			{AppID: "q", AppName: "queue", Day: day, DiskGBSeconds: gb * 3600, DiskSecs: 3600},
		}, models.UsageCoverage{Windows: 12, WindowSecs: 300}, 2, 0.5, "USD")
		return rep.PerApp[0].Cost, rep.PerApp[0].DiskGBHours
	}
	if c, h := cost(5); c != 0 || h != 5 {
		t.Errorf("at the allowance: cost %v, hours %v", c, h)
	}
	// 10 GB over for an hour x 0.1 x 2 x 0.5.
	if c, h := cost(15); c != 1 || h != 15 {
		t.Errorf("over it: cost %v, hours %v", c, h)
	}
}

type meterPodsWithUsage struct {
	meterPods
	used map[string]ports.PodUsage
	err  error
}

func (m *meterPodsWithUsage) PodUsage(context.Context, string) (map[string]ports.PodUsage, error) {
	return m.used, m.err
}

func TestCostMeterRecordsActualUsageNextToReservations(t *testing.T) {
	apps := []*models.App{{ID: "a1", Name: "web", Namespace: "default", CloudSpaceID: "cs1", TenantID: "t1"}}
	base := meterPods{
		vcs: map[string][]ports.VClusterNamespace{"cs1": {{CRName: "cs1-prod", HostNamespace: "vcluster-prod"}}},
		pods: map[string][]ports.HostPod{"vcluster-prod": {
			{Name: "web-1", VirtualNamespace: "default", AppName: "web", CPUCores: 0.5, MemGB: 1},
			{Name: "web-2", VirtualNamespace: "default", AppName: "web", CPUCores: 0.5, MemGB: 1},
			{Name: "vc-0", CPUCores: 0.2, MemGB: 0.25},
		}},
	}
	byID := func(s []models.UsageSample) map[string]models.UsageSample {
		out := map[string]models.UsageSample{}
		for _, x := range s {
			out[x.AppID] = x
		}
		return out
	}

	usage := &meterUsage{}
	pods := &meterPodsWithUsage{meterPods: base, used: map[string]ports.PodUsage{
		"web-1": {CPUCores: 0.1, MemGB: 0.5}, "web-2": {CPUCores: 0.2, MemGB: 0.25}, "vc-0": {CPUCores: 0.05, MemGB: 0.125},
	}}
	NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil).MeterOnce(context.Background())
	got := byID(usage.samples)
	if w := got["a1"]; !w.UsageMeasured || math.Abs(w.CPUUsedCoreSeconds-0.3*300) > 1e-9 || w.MemUsedGBSeconds != 0.75*300 || w.CPUCoreSeconds != 300 {
		t.Errorf("web = %+v", w)
	}
	if s := got[""]; !s.UsageMeasured || s.CPUUsedCoreSeconds != 0.05*300 {
		t.Errorf("shared = %+v", s)
	}

	// metrics-server down: reservations are still metered, usage is unknown.
	usage = &meterUsage{}
	pods = &meterPodsWithUsage{meterPods: base, err: errors.New("metrics unavailable")}
	NewCostMeter(&watchApps{apps: apps}, pods, usage, 5*time.Minute, nil).MeterOnce(context.Background())
	if w := byID(usage.samples)["a1"]; w.UsageMeasured || w.CPUCoreSeconds != 300 {
		t.Errorf("web without metrics = %+v", w)
	}
}
