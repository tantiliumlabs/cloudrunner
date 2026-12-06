package services

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/pricing"
)

// CostMeter records, every interval, what each app's running pods reserve
// (CPU and memory requests) in every Ready vCluster of every cloudspace
// that has apps. Pods in a vCluster that belong to no app (the vCluster
// itself, DNS, GitOps agents) are recorded as shared.
//
// A pod running when a window is metered counts for the whole window, which
// is close enough for pods that stay up. It isn't for a job, whose run may fit
// between two looks at the pods, or be seen every time at the same hour and be
// charged for a whole window. So with a run history, jobs are metered from it
// instead: each run counts for the time it was going in the window.
// Windows are aligned to the interval, so every replica meters the same
// windows and the repository keeps the first sample of each.
type CostMeter struct {
	apps     ports.AppRepository
	pods     ports.HostPodLister
	usage    ports.UsageRepository
	interval time.Duration
	logger   *zap.Logger
	now      func() time.Time
	runs     ports.RunUsageReader
}

// runMeterSettle is how long after a window ends its runs are metered: runs
// are recorded by a sync every 30s, and a sample can't be corrected later.
const runMeterSettle = time.Minute

// runMeterWindows is how many finished windows each pass meters. One would do
// if ticks were exact, but a tick landing just either side of a boundary could
// skip a window. The repository ignores windows it already has.
const runMeterWindows = 2

// WithRuns meters jobs from their run history instead of their running pods.
func (m *CostMeter) WithRuns(runs ports.RunUsageReader) *CostMeter {
	m.runs = runs
	return m
}

func NewCostMeter(apps ports.AppRepository, pods ports.HostPodLister, usage ports.UsageRepository, interval time.Duration, logger *zap.Logger) *CostMeter {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &CostMeter{apps: apps, pods: pods, usage: usage, interval: interval, logger: logger, now: time.Now}
}

func (m *CostMeter) Run(ctx context.Context) {
	tick := time.NewTicker(m.interval)
	defer tick.Stop()
	for {
		m.MeterOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// MeterOnce records the current window for every cloudspace.
func (m *CostMeter) MeterOnce(ctx context.Context) {
	now := m.now().UTC()
	window := now.Truncate(m.interval)
	bySpace, err := m.appsByCloudSpace(ctx)
	if err != nil {
		m.logger.Warn("cost meter: list apps failed", zap.Error(err))
		return
	}
	for spaceID, apps := range bySpace {
		samples, err := m.meterCloudSpace(ctx, spaceID, apps, window)
		if err != nil {
			m.logger.Warn("cost meter: cloudspace skipped", zap.String("cloud_space_id", spaceID), zap.Error(err))
			continue
		}
		samples = append(samples, m.meterRuns(ctx, spaceID, apps, now)...)
		if err := m.usage.RecordUsage(ctx, samples); err != nil {
			m.logger.Warn("cost meter: record failed", zap.String("cloud_space_id", spaceID), zap.Error(err))
		}
	}
}

func (m *CostMeter) appsByCloudSpace(ctx context.Context) (map[string][]*models.App, error) {
	const perPage = 100
	out := make(map[string][]*models.App)
	for page := 1; ; page++ {
		apps, _, err := m.apps.FindAll(ctx, ports.AppFilter{Page: page, PerPage: perPage})
		if err != nil {
			return nil, err
		}
		for _, a := range apps {
			if a.CloudSpaceID != "" {
				out[a.CloudSpaceID] = append(out[a.CloudSpaceID], a)
			}
		}
		if len(apps) < perPage {
			return out, nil
		}
	}
}

type appKey struct{ namespace, name string }

func (m *CostMeter) meterCloudSpace(ctx context.Context, spaceID string, apps []*models.App, window time.Time) ([]models.UsageSample, error) {
	vcs, err := m.pods.VClusterNamespaces(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	tenantID := apps[0].TenantID
	secs := int(m.interval / time.Second)

	var out []models.UsageSample
	for _, vc := range vcs {
		// Apps pinned to this vCluster, or not pinned at all.
		byKey := make(map[appKey]*models.App)
		for _, a := range apps {
			if a.TenantCRName == "" || a.TenantCRName == vc.CRName {
				byKey[appKey{a.Namespace, a.Name}] = a
			}
		}
		pods, err := m.pods.RunningPods(ctx, vc.HostNamespace)
		if err != nil {
			m.logger.Warn("cost meter: list pods failed", zap.String("namespace", vc.HostNamespace), zap.Error(err))
			continue
		}
		// Actual usage is optional: reservations are what's charged, so a
		// metrics-server outage must not stop metering.
		var used map[string]ports.PodUsage
		if reader, ok := m.pods.(ports.PodUsageReader); ok {
			if used, err = reader.PodUsage(ctx, vc.HostNamespace); err != nil {
				m.logger.Warn("cost meter: read pod usage failed", zap.String("namespace", vc.HostNamespace), zap.Error(err))
				used = nil
			}
		}
		volumes, err := m.pods.BoundVolumes(ctx, vc.HostNamespace)
		if err != nil {
			// CPU and memory can still be metered, and samples can't be redone.
			m.logger.Warn("cost meter: list volumes failed", zap.String("namespace", vc.HostNamespace), zap.Error(err))
		}
		perApp := make(map[string]*models.UsageSample)
		sample := func(appID, appName string) *models.UsageSample {
			s, ok := perApp[appID]
			if !ok {
				s = &models.UsageSample{
					CloudSpaceID: spaceID, TenantID: tenantID, HostNamespace: vc.HostNamespace,
					AppID: appID, AppName: appName, PeriodStart: window, PeriodSecs: secs,
					UsageMeasured: used != nil,
				}
				perApp[appID] = s
			}
			return s
		}
		for _, p := range pods {
			var s *models.UsageSample
			if a, ok := byKey[appKey{p.VirtualNamespace, p.AppName}]; ok && p.VirtualNamespace != "" {
				if m.meteredByRuns(a) {
					continue
				}
				s = sample(a.ID, a.Name)
			} else {
				s = sample("", "")
			}
			s.CPUCoreSeconds += p.CPUCores * float64(secs)
			s.MemGBSeconds += p.MemGB * float64(secs)
			s.Pods++
			if u, ok := used[p.Name]; ok {
				s.CPUUsedCoreSeconds += u.CPUCores * float64(secs)
				s.MemUsedGBSeconds += u.MemGB * float64(secs)
			}
		}
		// A disk costs the same with no pods running, for example a job between
		// runs, so it isn't tied to them.
		for _, v := range volumes {
			for key, a := range byKey {
				if key.namespace == v.VirtualNamespace {
					s := sample(a.ID, a.Name)
					s.DiskGBSeconds += v.GB * float64(secs)
					s.DiskSecs = secs
					break
				}
			}
		}
		for _, s := range perApp {
			out = append(out, *s)
		}
	}
	return out, nil
}

func (m *CostMeter) meteredByRuns(app *models.App) bool {
	return m.runs != nil && app.EffectiveKind().IsBatch()
}

// meterRuns prices the cloudspace's jobs for the finished windows that have
// settled. A job in an environment that isn't Ready right now is skipped, as
// its pods would be.
func (m *CostMeter) meterRuns(ctx context.Context, spaceID string, apps []*models.App, now time.Time) []models.UsageSample {
	if m.runs == nil {
		return nil
	}
	vcs, err := m.pods.VClusterNamespaces(ctx, spaceID)
	if err != nil || len(vcs) == 0 {
		return nil
	}
	jobs := make(map[string]*models.App)
	ids := []string{}
	for _, a := range apps {
		if m.meteredByRuns(a) {
			jobs[a.ID] = a
			ids = append(ids, a.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	secs := int(m.interval / time.Second)
	newest := now.Add(-runMeterSettle).Truncate(m.interval).Add(-m.interval)
	var out []models.UsageSample
	for i := 0; i < runMeterWindows; i++ {
		from := newest.Add(-time.Duration(i) * m.interval)
		to := from.Add(m.interval)
		runs, err := m.runs.RunsDuring(ctx, ids, from, to)
		if err != nil {
			m.logger.Warn("cost meter: list runs failed", zap.String("cloud_space_id", spaceID), zap.Error(err))
			continue
		}
		perApp := make(map[string]*models.UsageSample)
		for _, run := range runs {
			app, ok := jobs[run.AppID]
			if !ok {
				continue
			}
			ns := hostNamespaceFor(app, vcs)
			going := runSecondsIn(run, from, to)
			if ns == "" || going <= 0 {
				continue
			}
			s, ok := perApp[app.ID]
			if !ok {
				s = &models.UsageSample{
					CloudSpaceID: spaceID, TenantID: app.TenantID, HostNamespace: ns,
					AppID: app.ID, AppName: app.Name, PeriodStart: from, PeriodSecs: secs,
				}
				perApp[app.ID] = s
			}
			cores, gb, pods := m.runReservation(app)
			s.CPUCoreSeconds += cores * going
			s.MemGBSeconds += gb * going
			s.Pods += pods
		}
		for _, s := range perApp {
			out = append(out, *s)
		}
	}
	return out
}

// hostNamespaceFor is where an app's usage is recorded: its environment, or
// the cloudspace's first if the app isn't pinned to one.
func hostNamespaceFor(app *models.App, vcs []ports.VClusterNamespace) string {
	if app.TenantCRName == "" {
		return vcs[0].HostNamespace
	}
	for _, vc := range vcs {
		if vc.CRName == app.TenantCRName {
			return vc.HostNamespace
		}
	}
	return ""
}

// runSecondsIn counts from when the run's first pod started: time spent waiting
// for a node reserves nothing. A run that never got a pod isn't charged.
func runSecondsIn(run *models.AppRun, from, to time.Time) float64 {
	if run.RunningAt == nil {
		return 0
	}
	start, end := *run.RunningAt, to
	if start.Before(from) {
		start = from
	}
	if run.FinishedAt != nil && run.FinishedAt.Before(to) {
		end = *run.FinishedAt
	}
	return end.Sub(start).Seconds()
}

// runReservation is what a run of the app reserves while going, as requests
// are what is priced. An app with no requests reserves nothing, as its pods
// would be metered.
func (m *CostMeter) runReservation(app *models.App) (cores, gb float64, pods int) {
	requests := app.Configuration.Resources.Requests
	pods = 1
	if app.Workload != nil && app.Workload.Parallelism != nil && *app.Workload.Parallelism > 0 {
		pods = *app.Workload.Parallelism
	}
	if v, err := pricing.ParseCPU(requests.CPU); err == nil {
		cores = v * float64(pods)
	}
	if v, err := pricing.ParseMemoryGB(requests.Memory); err == nil {
		gb = v * float64(pods)
	}
	return cores, gb, pods
}
