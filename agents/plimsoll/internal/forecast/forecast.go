// Package forecast predicts a pool's demand a few steps ahead.
//
// Every model runs once over the history. As it goes it records what it
// would have predicted for each step from h steps earlier, so one pass
// both backtests it and leaves it ready to predict. The model with the
// smallest error at the lead time wins, and the spread of its own errors
// gives the p50, p90 and p99 bands. That keeps the bands honest: a model
// that misses often gets wide bands, and the coverage of past p90s (kept by
// the caller) shows whether they hold.
package forecast

import (
	"math"
	"slices"
)

// Step is the sample interval the models' seasons assume: 5 minutes.
const (
	StepsPerHour = 12
	StepsPerDay  = 24 * StepsPerHour
	StepsPerWeek = 7 * StepsPerDay
)

// Model predicts a series.
type Model interface {
	Name() string
	// MinPoints is the history the model needs before it can be trusted.
	MinPoints() int
	// Run passes over values once (NaN = missing). preds[t] is the forecast
	// of values[t] made h steps earlier, NaN where there was none; ahead[k]
	// is the forecast k+1 steps past the end. evalN is the backtest window
	// the model's own parameters are chosen on.
	Run(values []float64, h, ahead, evalN int) (preds, future []float64)
}

// Forecast is one series' prediction at the lead time.
type Forecast struct {
	Model string `json:"model"`
	// Horizon is the lead time in steps.
	Horizon int     `json:"horizon"`
	P50     float64 `json:"p50"`
	P90     float64 `json:"p90"`
	P99     float64 `json:"p99"`
	// Ahead are point forecasts for the next steps, from 1 on, made by
	// AheadModel: the model that did best that far out.
	Ahead      []float64 `json:"ahead"`
	AheadModel string    `json:"ahead_model"`
	// MAE is the winner's mean absolute error at the lead time over the
	// last EvalPoints steps.
	MAE        float64 `json:"mae"`
	EvalPoints int     `json:"eval_points"`
	// IdleShare is the share of the backtest window's steps with no demand.
	IdleShare float64 `json:"idle_share"`
	// Healthy is false when there is too little history to trust it.
	Healthy bool   `json:"healthy"`
	Reason  string `json:"reason,omitempty"`
}

// Options tunes Predict.
type Options struct {
	// Horizon is the lead time in steps (at least 1).
	Horizon int
	// Ahead is how many future steps to return (at least Horizon).
	Ahead int
	// EvalPoints is the backtest window; 0 means a week, so a weekly
	// pattern can show (a window of weekdays alone would never see one).
	EvalPoints int
	// MinHealthy is the history needed to call it healthy; 0 means 1 day.
	MinHealthy int
	// Models to try; nil means Defaults().
	Models []Model
}

// Defaults are the models tried: the last day's median, damped Holt, and
// Holt-Winters with a daily and a weekly season.
func Defaults() []Model {
	return []Model{
		Percentile{Window: StepsPerDay},
		Holt{},
		HoltWinters{Period: StepsPerDay},
		HoltWinters{Period: StepsPerWeek},
	}
}

// minEval is the fewest backtest errors a model needs to be compared.
const minEval = 12

// Predict forecasts values. The bands at the lead time come from the model
// that did best at the lead time; the path ahead from the model that did
// best that far out. They often differ: a few minutes ahead, anything that
// follows the last value does well, while hours ahead only a model that
// knows the daily or weekly pattern does.
func Predict(values []float64, o Options) Forecast {
	h := max(1, o.Horizon)
	ahead := max(h, o.Ahead)
	evalN := o.EvalPoints
	if evalN <= 0 {
		evalN = StepsPerWeek
	}
	minHealthy := o.MinHealthy
	if minHealthy <= 0 {
		minHealthy = StepsPerDay
	}
	models := o.Models
	if models == nil {
		models = Defaults()
	}
	present := countPresent(values)
	idle := idleShare(values[max(0, len(values)-evalN):])

	lead := pick(values, models, present, h, ahead, evalN)
	if lead == nil {
		f := fallback(values, h, ahead)
		f.IdleShare = idle
		return f
	}
	f := Forecast{Model: lead.name, IdleShare: idle, Horizon: h, MAE: lead.mae, EvalPoints: len(lead.errs),
		AheadModel: lead.name, Ahead: lead.future}
	if ahead > h {
		if far := pick(values, models, present, ahead, ahead, evalN); far != nil {
			f.AheadModel, f.Ahead = far.name, far.future
		}
	}

	point := lead.future[h-1]
	q := quantiles(lead.errs, 0.5, 0.9, 0.99)
	f.P50 = math.Max(0, point+q[0])
	f.P90 = math.Max(f.P50, point+q[1])
	f.P99 = math.Max(f.P90, point+q[2])
	for i, v := range f.Ahead {
		f.Ahead[i] = math.Max(0, v)
	}
	f.Healthy = present >= minHealthy
	if !f.Healthy {
		f.Reason = "less than a day of history"
	}
	return f
}

type candidate struct {
	name   string
	mae    float64
	errs   []float64
	future []float64
}

// pick returns the model with the smallest error h steps ahead, or nil.
func pick(values []float64, models []Model, present, h, ahead, evalN int) *candidate {
	var best *candidate
	for _, m := range models {
		if present < m.MinPoints() {
			continue
		}
		preds, future := m.Run(values, h, ahead, evalN)
		errs := backtestErrors(values, preds, evalN)
		if len(errs) < minEval {
			continue
		}
		if mae := meanAbs(errs); best == nil || mae < best.mae {
			best = &candidate{name: m.Name(), mae: mae, errs: errs, future: future}
		}
	}
	return best
}

// fallback is used before any model can be backtested: the recent maximum,
// flat, and never healthy.
func fallback(values []float64, h, ahead int) Forecast {
	f := Forecast{Model: "recent-max", AheadModel: "recent-max", Horizon: h, Reason: "too little history to backtest a model"}
	recent := values[max(0, len(values)-StepsPerHour):]
	m := math.NaN()
	for _, v := range recent {
		if !math.IsNaN(v) && (math.IsNaN(m) || v > m) {
			m = v
		}
	}
	if math.IsNaN(m) {
		f.Reason = "no history"
		m = 0
	}
	f.P50, f.P90, f.P99 = m, m, m
	f.Ahead = make([]float64, ahead)
	for i := range f.Ahead {
		f.Ahead[i] = m
	}
	return f
}

// backtestErrors are actual minus predicted over the last n steps.
func backtestErrors(values, preds []float64, n int) []float64 {
	var errs []float64
	for t := max(0, len(values)-n); t < len(values); t++ {
		if math.IsNaN(values[t]) || math.IsNaN(preds[t]) {
			continue
		}
		errs = append(errs, values[t]-preds[t])
	}
	return errs
}

// idleShare is the share of the steps present that are zero.
func idleShare(values []float64) float64 {
	zero, present := 0, 0
	for _, v := range values {
		if math.IsNaN(v) {
			continue
		}
		present++
		if v <= 0 {
			zero++
		}
	}
	if present == 0 {
		return 0
	}
	return float64(zero) / float64(present)
}

func countPresent(values []float64) int {
	n := 0
	for _, v := range values {
		if !math.IsNaN(v) {
			n++
		}
	}
	return n
}

func meanAbs(xs []float64) float64 {
	s := 0.0
	for _, x := range xs {
		s += math.Abs(x)
	}
	return s / float64(len(xs))
}

// quantiles of xs (linear interpolation); xs must not be empty.
func quantiles(xs []float64, qs ...float64) []float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	out := make([]float64, len(qs))
	for i, q := range qs {
		pos := q * float64(len(s)-1)
		lo := int(math.Floor(pos))
		hi := min(lo+1, len(s)-1)
		out[i] = s[lo] + (s[hi]-s[lo])*(pos-float64(lo))
	}
	return out
}

func nanSlice(n int) []float64 {
	s := make([]float64, n)
	for i := range s {
		s[i] = math.NaN()
	}
	return s
}
