package services

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

const testLimit = 256 * mib

// memSeries makes a figure every step from ageMin minutes ago until now; use
// is MiB by minutes since the first.
func memSeries(now time.Time, ageMin float64, step time.Duration, use func(min float64) float64) map[int64]float64 {
	out := map[int64]float64{}
	start := now.Add(-time.Duration(ageMin * float64(time.Minute)))
	for at := start; !at.After(now); at = at.Add(step) {
		out[at.Unix()] = use(at.Sub(start).Minutes()) * mib
	}
	return out
}

func TestFitMemory(t *testing.T) {
	now := time.Date(2027, 1, 12, 12, 0, 0, 0, time.UTC)
	leak := func(m float64) float64 { return 30 + 12.5*m }
	for _, c := range []struct {
		name   string
		values map[int64]float64
		limit  float64
		steady bool
		left   float64
	}{
		{"steady leak", memSeries(now, 4.25, memoryStep, leak), testLimit, true, (256 - leak(4.25)) / 12.5},
		{"steady leak with noise", memSeries(now, 5, memoryStep, func(m float64) float64 { return leak(m) + 2*math.Sin(m*20) }), testLimit, true, 13.1},
		{"scraped once a minute", func() map[int64]float64 {
			return memSeries(now, 5, memoryStep, func(m float64) float64 { return leak(math.Floor(m)) })
		}(), testLimit, true, 13.1},
		{"too new", memSeries(now, 3.5, memoryStep, leak), testLimit, false, 0},
		{"flat", memSeries(now, 5, memoryStep, func(float64) float64 { return 30 }), testLimit, false, 0},
		{"start-up growth, then flat", memSeries(now, 4.5, memoryStep, func(m float64) float64 { return 30 + 100*math.Min(m, 1) }), testLimit, false, 0},
		{"one spike", memSeries(now, 5, memoryStep, func(m float64) float64 {
			if m > 4 {
				return 130
			}
			return 30
		}), testLimit, false, 0},
		{"sawtooth", memSeries(now, 5, memoryStep, func(m float64) float64 { return 30 + 60*math.Mod(m, 1) }), testLimit, false, 0},
		{"growth too small to matter", memSeries(now, 5, memoryStep, func(m float64) float64 { return 30 + m }), testLimit, false, 0},
		{"shrinking", memSeries(now, 5, memoryStep, func(m float64) float64 { return 200 - 20*m }), testLimit, false, 0},
		{"no limit", memSeries(now, 5, memoryStep, leak), 0, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := fitMemory(c.values, c.limit, now.Add(-6*time.Minute), now)
			if !ok || got.SteadyGrowth != c.steady {
				t.Fatalf("ok %v steady %v: %+v", ok, got.SteadyGrowth, got)
			}
			if c.steady && math.Abs(*got.MinutesLeft-c.left) > 1 {
				t.Fatalf("%.1f minutes left, want about %.1f", *got.MinutesLeft, c.left)
			}
		})
	}
	if _, ok := fitMemory(map[int64]float64{now.Unix(): math.NaN()}, testLimit, now, now); ok {
		t.Fatal("a trend from no figures")
	}
}

// memProm answers with copies of an app, as during a release.
type memProm struct {
	series  []ports.RangeSeries
	queries []string
}

func (f *memProm) QueryRangeSeries(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]ports.RangeSeries, error) {
	f.queries = append(f.queries, q)
	return f.series, nil
}
func (f *memProm) QueryVector(_ context.Context, q string, _ time.Time) ([]ports.VectorSample, error) {
	f.queries = append(f.queries, q)
	var out []ports.VectorSample
	for _, s := range f.series {
		out = append(out, ports.VectorSample{Labels: s.Labels, Value: testLimit})
	}
	return out, nil
}

func podSeries(pod string, v map[int64]float64) ports.RangeSeries {
	return ports.RangeSeries{Labels: map[string]string{"pod": pod, "container": "shop"}, Values: v}
}

func TestMemoryForecastAlert(t *testing.T) {
	r := newAlertRig()
	prom := &memProm{}
	r.svc.WithMetrics(prom)
	r.rule("r1", "", models.AlertMemoryForecast, 30)
	flat := memSeries(r.now, 5, memoryStep, func(float64) float64 { return 30 })

	prom.series = []ports.RangeSeries{podSeries("shop-v1", flat)}
	r.tick(0)
	if len(r.repo.events) != 0 {
		t.Fatalf("fired for a healthy app: %+v", r.repo.events)
	}

	// A release: the old copies are flat, the new ones leak at two speeds.
	prom.series = []ports.RangeSeries{
		podSeries("shop-v1", flat),
		podSeries("shop-v2-a", memSeries(r.now, 4.5, memoryStep, func(m float64) float64 { return 30 + 10*m })),
		podSeries("shop-v2-b", memSeries(r.now, 4.5, memoryStep, func(m float64) float64 { return 30 + 12.5*m })),
	}
	r.tick(0)
	if len(r.repo.events) != 1 {
		t.Fatal("didn't fire")
	}
	e := r.repo.events[0]
	if e.Summary != "shop will run out of memory in about 14 minutes. It uses 86 MiB of its 256 MiB limit and grows by 12.5 MiB a minute." {
		t.Fatalf("summary %q", e.Summary)
	}
	if len(r.signals.got) != 1 || r.signals.got[0].Kind != "alert_memory_forecast" || r.signals.got[0].Severity != "high" {
		t.Fatalf("signals %+v", r.signals.got)
	}
	for _, q := range prom.queries {
		if !strings.Contains(q, "vc-shop") {
			t.Fatalf("namespace isn't pinned: %s", q)
		}
	}

	// Rolled back: the leaking copies are gone, the new one is flat.
	r.now = r.now.Add(5 * time.Minute)
	prom.series = append(prom.series, podSeries("shop-v1-again", memSeries(r.now, 2, memoryStep, func(float64) float64 { return 30 })))
	r.tick(0)
	r.tick(5 * time.Minute)
	if last := r.signals.got[len(r.signals.got)-1]; last.Kind != models.SignalRecovered {
		t.Fatalf("last signal %+v", last)
	}
}

func TestMemoryForecastBeyondTheHorizon(t *testing.T) {
	r := newAlertRig()
	r.svc.WithMetrics(&memProm{series: []ports.RangeSeries{podSeries("shop-v2", memSeries(r.now, 4.5, memoryStep, func(m float64) float64 { return 30 + 12.5*m }))}})
	r.rule("r1", "", models.AlertMemoryForecast, 10)
	r.tick(0)
	if len(r.repo.events) != 0 {
		t.Fatal("fired for something further ahead than asked")
	}
}

func TestMemoryTrendComparesVersions(t *testing.T) {
	now := time.Date(2027, 1, 12, 12, 0, 0, 0, time.UTC)
	old := memSeries(now.Add(-6*time.Minute), 10, memoryStep, func(float64) float64 { return 31 })
	prom := &memProm{series: []ports.RangeSeries{
		podSeries("shop-v2", memSeries(now, 6, memoryStep, func(m float64) float64 { return 30 + 12*m })),
		podSeries("shop-v1", old),
	}}
	s := NewMemoryTrendService(prom, alertPods{})
	s.now = func() time.Time { return now }
	got, err := s.Trend(context.Background(), &models.App{ID: "a1", Name: "shop", TenantID: "t1", CloudSpaceID: "cs1", Namespace: "shop", TenantCRName: "cr1"})
	if err != nil || len(got.Copies) != 2 || got.MinutesLeft == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if a, b := got.Copies[0], got.Copies[1]; a.Pod != "shop-v1" || a.Running || a.SteadyGrowth || !b.Running || !b.SteadyGrowth {
		t.Fatalf("copies %+v", got.Copies)
	}
}
