package services

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// Forecasting when an app runs out of memory: a straight line through each
// container's recent memory use. It is for steady growth towards the limit
// (a leak), and says nothing unless the line fits well.
const (
	memoryStep = 15 * time.Second
	// memoryWarmUp is ignored after a copy starts: every app grows then.
	memoryWarmUp = time.Minute
	// memoryMinSpan is the least a line is drawn through.
	memoryMinSpan = 3 * time.Minute
	// memoryMinGrowth is how much of the limit the growth seen must amount
	// to: less is noise.
	memoryMinGrowth = 0.10
	// memoryMinFit is the lowest R² that counts as steady.
	memoryMinFit = 0.9
	// memoryGone: no figure for this long means the copy has stopped.
	memoryGone = 90 * time.Second
	// memoryTrendWindow is how far back an agent looks. It matches how long
	// before an incident a deploy is suspected, so the version before shows.
	memoryTrendWindow = 30 * time.Minute
)

// MemoryTrend is how one container of one copy of an app uses memory.
type MemoryTrend struct {
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Running   bool      `json:"running"`
	FirstSeen time.Time `json:"first_seen"` // in the period looked at
	LastSeen  time.Time `json:"last_seen"`
	LimitMiB  float64   `json:"limit_mib,omitempty"`
	StartMiB  float64   `json:"start_mib"`
	UsedMiB   float64   `json:"used_mib"`
	// SteadyGrowth is false for flat, jumpy or too little measured use, and
	// then there is no forecast.
	SteadyGrowth    bool     `json:"steady_growth"`
	GrowthMiBPerMin float64  `json:"growth_mib_per_minute,omitempty"`
	MinutesLeft     *float64 `json:"minutes_until_limit,omitempty"`
}

// AppMemoryTrend is an app's copies over the last half hour, oldest first.
type AppMemoryTrend struct {
	App           string        `json:"deployment_name"`
	WindowMinutes int           `json:"window_minutes"`
	Copies        []MemoryTrend `json:"copies"`
	// MinutesLeft is for the running copy that reaches its limit first.
	MinutesLeft *float64 `json:"minutes_until_first_copy_runs_out,omitempty"`
}

// MemoryTrendService reads memory trends from Prometheus.
type MemoryTrendService struct {
	prom ports.MetricsSeriesQuerier
	pods ports.HostPodLister
	now  func() time.Time
}

func NewMemoryTrendService(prom ports.MetricsSeriesQuerier, pods ports.HostPodLister) *MemoryTrendService {
	return &MemoryTrendService{prom: prom, pods: pods, now: time.Now}
}

// Trend measures app. Its namespaces are pinned from its own cloudspace.
func (s *MemoryTrendService) Trend(ctx context.Context, app *models.App) (*AppMemoryTrend, error) {
	out := &AppMemoryTrend{App: app.Name, WindowMinutes: int(memoryTrendWindow / time.Minute), Copies: []MemoryTrend{}}
	target, err := newTargetCache(s.pods).target(ctx, app)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return out, nil
	}
	trends, err := memoryTrends(ctx, s.prom, target.podSel, memoryTrendWindow, s.now().UTC())
	if err != nil {
		return nil, err
	}
	out.Copies = append(out.Copies, trends...)
	if next := firstToRunOut(trends); next != nil {
		out.MinutesLeft = next.MinutesLeft
	}
	return out, nil
}

// memoryTrends measures every container podSel matches over window.
func memoryTrends(ctx context.Context, prom ports.MetricsSeriesQuerier, podSel string, window time.Duration, now time.Time) ([]MemoryTrend, error) {
	start := now.Add(-window)
	used, err := prom.QueryRangeSeries(ctx, "max by (pod, container) (container_memory_working_set_bytes{"+podSel+`,container!="",container!="POD"})`, start, now, memoryStep)
	if err != nil {
		return nil, err
	}
	if len(used) == 0 {
		return nil, nil
	}
	limits, err := prom.QueryVector(ctx, "max by (pod, container) (kube_pod_container_resource_limits{"+podSel+`,resource="memory"})`, now)
	if err != nil {
		return nil, err
	}
	limit := map[[2]string]float64{}
	for _, l := range limits {
		limit[[2]string{l.Labels["pod"], l.Labels["container"]}] = l.Value
	}
	out := make([]MemoryTrend, 0, len(used))
	for _, u := range used {
		pod, container := u.Labels["pod"], u.Labels["container"]
		if t, ok := fitMemory(u.Values, limit[[2]string{pod, container}], start, now); ok {
			t.Pod, t.Container = pod, container
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FirstSeen.Equal(out[j].FirstSeen) {
			return out[i].FirstSeen.Before(out[j].FirstSeen)
		}
		return out[i].Pod+out[i].Container < out[j].Pod+out[j].Container
	})
	return out, nil
}

// fitMemory draws the line through one container's use in bytes, by unix
// second. limit is 0 when it has none. ok is false without any figures.
func fitMemory(values map[int64]float64, limit float64, start, now time.Time) (t MemoryTrend, ok bool) {
	times := make([]int64, 0, len(values))
	for ts, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			times = append(times, ts)
		}
	}
	if len(times) == 0 {
		return t, false
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	first, last := times[0], times[len(times)-1]
	t = MemoryTrend{
		FirstSeen: time.Unix(first, 0).UTC(), LastSeen: time.Unix(last, 0).UTC(),
		Running: now.Unix()-last <= int64(memoryGone/time.Second), LimitMiB: toMiB(limit),
		StartMiB: toMiB(values[first]), UsedMiB: toMiB(values[last]),
	}

	// A copy first seen well inside the period started in it.
	from := first
	if time.Unix(first, 0).Sub(start) > 2*memoryStep {
		from += int64(memoryWarmUp / time.Second)
	}
	var n, sx, sy, sxx, sxy, syy float64
	lo := int64(0)
	for _, ts := range times {
		if ts < from {
			continue
		}
		if n == 0 {
			lo = ts
		}
		x, y := float64(ts-last)/60, values[ts]
		n, sx, sy, sxx, sxy, syy = n+1, sx+x, sy+y, sxx+x*x, sxy+x*y, syy+y*y
	}
	span := time.Duration(last-lo) * time.Second
	if n < 3 || span < memoryMinSpan {
		return t, true
	}
	dx, dy, dxy := n*sxx-sx*sx, n*syy-sy*sy, n*sxy-sx*sy
	if dx <= 0 || dy <= 0 {
		return t, true
	}
	slope, fit := dxy/dx, dxy*dxy/(dx*dy)
	if slope <= 0 || fit < memoryMinFit || limit <= 0 || slope*span.Minutes() < memoryMinGrowth*limit {
		return t, true
	}
	t.SteadyGrowth, t.GrowthMiBPerMin = true, toMiB(slope)
	atEnd := (sy - slope*sx) / n // the line at x = 0, the latest figure
	left := math.Round(math.Max(0, limit-atEnd)/slope*10) / 10
	t.MinutesLeft = &left
	return t, true
}

func toMiB(b float64) float64 { return math.Round(b/mib*10) / 10 }

// firstToRunOut is the running copy with the least time left; nil when no
// running copy is growing steadily.
func firstToRunOut(trends []MemoryTrend) *MemoryTrend {
	var next *MemoryTrend
	for i := range trends {
		t := &trends[i]
		if t.Running && t.MinutesLeft != nil && (next == nil || *t.MinutesLeft < *next.MinutesLeft) {
			next = t
		}
	}
	return next
}

func minutesText(m float64) string {
	switch n := int(math.Round(m)); {
	case n <= 0:
		return "less than a minute"
	case n == 1:
		return "1 minute"
	default:
		return fmt.Sprintf("%d minutes", n)
	}
}

func forecastSummary(app string, t *MemoryTrend) string {
	return fmt.Sprintf("%s will run out of memory in about %s. It uses %.0f MiB of its %.0f MiB limit and grows by %.1f MiB a minute.",
		app, minutesText(*t.MinutesLeft), t.UsedMiB, t.LimitMiB, t.GrowthMiBPerMin)
}
