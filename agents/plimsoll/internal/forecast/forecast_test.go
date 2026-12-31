package forecast

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// daily makes days of a business-hours pattern: base load, a daytime hump,
// and noise.
func daily(days int, noise float64, r *rand.Rand) []float64 {
	v := make([]float64, days*StepsPerDay)
	for t := range v {
		hour := float64(t%StepsPerDay) / StepsPerHour
		hump := math.Max(0, math.Sin((hour-7)/12*math.Pi)) // 07:00-19:00
		v[t] = 2000 + 3000*hump + r.NormFloat64()*noise
	}
	return v
}

func TestDailyPatternIsLearnedAndP90Holds(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	all := daily(15, 150, r)
	train, test := all[:14*StepsPerDay], all[14*StepsPerDay:]

	f := Predict(train, Options{Horizon: 1, Ahead: 6 * StepsPerHour})
	if f.AheadModel != "holt-winters-daily" || !f.Healthy {
		t.Fatalf("got %s (healthy %t), want the daily season found", f.AheadModel, f.Healthy)
	}

	// Walk through the held-out day, forecasting each step from all before it.
	covered, n := 0, 0
	for i := 0; i < len(test); i += 6 {
		f := Predict(all[:14*StepsPerDay+i], Options{Horizon: 1})
		if test[i] <= f.P90 {
			covered++
		}
		n++
	}
	if c := float64(covered) / float64(n); c < 0.8 || c > 0.98 {
		t.Errorf("p90 covered %.0f%% of a new day, want about 90%%", c*100)
	}
}

func TestWeeklyPatternBeatsDaily(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	v := daily(28, 100, r)
	for t := range v {
		if day := t / StepsPerDay % 7; day >= 5 { // weekends are quiet
			v[t] = 1500 + r.NormFloat64()*100
		}
	}
	// Day 0 is a Monday. End on Friday (day 25) at 20:00, so 12 hours on
	// is Saturday 08:00.
	v = v[:26*StepsPerDay-StepsPerHour*4]
	f := Predict(v, Options{Horizon: 1, Ahead: 12 * StepsPerHour})
	if f.AheadModel != "holt-winters-weekly" {
		t.Errorf("hours ahead: got %s, want the weekly season found", f.AheadModel)
	}
	// Saturday 08:00 must look like a weekend (1500), not a weekday (2800).
	if sat := f.Ahead[len(f.Ahead)-1]; sat > 2100 {
		t.Errorf("Saturday 08:00 forecast %.0f, want near 1500", sat)
	}
}

func TestTrendIsFollowed(t *testing.T) {
	v := make([]float64, 2*StepsPerDay)
	for t := range v {
		v[t] = 1000 + 2*float64(t)
	}
	f := Predict(v, Options{Horizon: 3})
	want := 1000 + 2*float64(len(v)+2)
	if math.Abs(f.P50-want) > 0.02*want || f.P90 < f.P50 || f.P99 < f.P90 {
		t.Errorf("p50 %.0f p90 %.0f p99 %.0f, want p50 near %.0f", f.P50, f.P90, f.P99, want)
	}
	if !strings.HasPrefix(f.Model, "holt") {
		t.Errorf("model %s", f.Model)
	}
}

func TestFlatSeries(t *testing.T) {
	v := make([]float64, 2*StepsPerDay)
	for t := range v {
		v[t] = 500
	}
	f := Predict(v, Options{Horizon: 2, Ahead: 24})
	if math.Abs(f.P50-500) > 1 || math.Abs(f.P99-500) > 1 || len(f.Ahead) != 24 {
		t.Errorf("%+v", f)
	}
}

func TestGapsAreTolerated(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	v := daily(3, 100, r)
	for t := StepsPerDay; t < StepsPerDay+3*StepsPerHour; t++ {
		v[t] = math.NaN() // nodes-manager down for 3 hours
	}
	f := Predict(v, Options{Horizon: 1})
	if math.IsNaN(f.P90) || math.IsInf(f.P90, 0) || !f.Healthy {
		t.Errorf("%+v", f)
	}
}

func TestLittleHistoryIsNotHealthy(t *testing.T) {
	f := Predict([]float64{100, 300, 200}, Options{Horizon: 1})
	if f.Healthy || f.Model != "recent-max" || f.P90 != 300 {
		t.Errorf("%+v", f)
	}
	f = Predict(make([]float64, 3*StepsPerHour), Options{Horizon: 1})
	if f.Healthy {
		t.Errorf("three hours of history called healthy: %+v", f)
	}
	if f := Predict(nil, Options{Horizon: 1}); f.Healthy || f.P90 != 0 {
		t.Errorf("%+v", f)
	}
}

func TestNeverNegative(t *testing.T) {
	v := make([]float64, 2*StepsPerDay)
	for t := range v {
		v[t] = math.Max(0, 1000-float64(t)) // falls to zero and stays
	}
	f := Predict(v, Options{Horizon: 6, Ahead: 24})
	if f.P50 < 0 || f.P90 < 0 {
		t.Errorf("%+v", f)
	}
	for _, a := range f.Ahead {
		if a < 0 {
			t.Fatalf("ahead %v", f.Ahead)
		}
	}
}

func BenchmarkPredictTwoWeeks(b *testing.B) {
	v := daily(14, 100, rand.New(rand.NewPCG(7, 8)))
	for b.Loop() {
		Predict(v, Options{Horizon: 1, Ahead: 24})
	}
}
