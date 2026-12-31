package forecast

import (
	"fmt"
	"math"
	"slices"
)

// Percentile predicts the median of the last Window steps, flat.
type Percentile struct{ Window int }

func (p Percentile) Name() string   { return fmt.Sprintf("median-%dh", p.Window/StepsPerHour) }
func (p Percentile) MinPoints() int { return StepsPerHour }

func (p Percentile) Run(values []float64, h, ahead, evalN int) ([]float64, []float64) {
	preds := nanSlice(len(values))
	// Only the backtest window needs predictions; older ones are never read.
	from := max(h, len(values)-evalN)
	for t := from; t < len(values); t++ {
		preds[t] = medianOf(values[max(0, t-h-p.Window+1) : t-h+1])
	}
	m := medianOf(values[max(0, len(values)-p.Window):])
	future := make([]float64, ahead)
	for i := range future {
		future[i] = m
	}
	return preds, future
}

func medianOf(xs []float64) float64 {
	var s []float64
	for _, x := range xs {
		if !math.IsNaN(x) {
			s = append(s, x)
		}
	}
	if len(s) == 0 {
		return math.NaN()
	}
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// damping keeps a trend from running away over the horizon.
const damping = 0.98

func dampedSum(h int) float64 {
	s, p := 0.0, 1.0
	for range h {
		p *= damping
		s += p
	}
	return s
}

// Holt is damped double exponential smoothing: level and trend, no season.
type Holt struct{}

func (Holt) Name() string   { return "holt" }
func (Holt) MinPoints() int { return 3 * StepsPerHour }

var holtGrid = [][2]float64{{0.1, 0.01}, {0.3, 0.01}, {0.3, 0.1}, {0.6, 0.05}, {0.9, 0.1}}

func (m Holt) Run(values []float64, h, ahead, evalN int) ([]float64, []float64) {
	return bestOf(values, evalN, len(holtGrid), func(i int) ([]float64, []float64) {
		return holtRun(values, h, ahead, holtGrid[i][0], holtGrid[i][1])
	})
}

func holtRun(values []float64, h, ahead int, alpha, beta float64) ([]float64, []float64) {
	preds := nanSlice(len(values))
	start := firstPresent(values)
	if start < 0 {
		return preds, nanSlice(ahead)
	}
	level, trend := values[start], 0.0
	for t := start + 1; t < len(values); t++ {
		y := values[t]
		oneStep := level + damping*trend
		if math.IsNaN(y) {
			y = oneStep // a gap is filled with what was expected
		}
		prev := level
		level = alpha*y + (1-alpha)*oneStep
		trend = beta*(level-prev) + (1-beta)*damping*trend
		if t+h < len(values) {
			preds[t+h] = level + dampedSum(h)*trend
		}
	}
	future := make([]float64, ahead)
	for k := range future {
		future[k] = level + dampedSum(k+1)*trend
	}
	return preds, future
}

// HoltWinters is additive Holt-Winters with a damped trend and one season.
type HoltWinters struct{ Period int }

func (m HoltWinters) Name() string {
	if m.Period == StepsPerWeek {
		return "holt-winters-weekly"
	}
	if m.Period == StepsPerDay {
		return "holt-winters-daily"
	}
	return fmt.Sprintf("holt-winters-%d", m.Period)
}

// MinPoints: two full seasons, one to start from and one to learn on.
func (m HoltWinters) MinPoints() int { return 2 * m.Period }

var hwGrid = [][3]float64{{0.05, 0.0, 0.1}, {0.2, 0.01, 0.1}, {0.2, 0.0, 0.3}, {0.5, 0.01, 0.2}, {0.1, 0.0, 0.5}}

func (m HoltWinters) Run(values []float64, h, ahead, evalN int) ([]float64, []float64) {
	return bestOf(values, evalN, len(hwGrid), func(i int) ([]float64, []float64) {
		return hwRun(values, m.Period, h, ahead, hwGrid[i][0], hwGrid[i][1], hwGrid[i][2])
	})
}

func hwRun(values []float64, period, h, ahead int, alpha, beta, gamma float64) ([]float64, []float64) {
	preds := nanSlice(len(values))
	if len(values) < period {
		return preds, nanSlice(ahead)
	}
	// Start from the first season: its mean is the level, and each step's
	// difference from the mean its seasonal part.
	first := values[:period]
	mean := meanPresent(first)
	if math.IsNaN(mean) {
		return preds, nanSlice(ahead)
	}
	season := make([]float64, period)
	for i, v := range first {
		if !math.IsNaN(v) {
			season[i] = v - mean
		}
	}
	level, trend := mean, 0.0
	for t := period; t < len(values); t++ {
		s := season[t%period]
		oneStep := level + damping*trend + s
		y := values[t]
		if math.IsNaN(y) {
			y = oneStep
		}
		prev := level
		level = alpha*(y-s) + (1-alpha)*(prev+damping*trend)
		trend = beta*(level-prev) + (1-beta)*damping*trend
		season[t%period] = gamma*(y-level) + (1-gamma)*s
		if t+h < len(values) {
			preds[t+h] = level + dampedSum(h)*trend + season[(t+h)%period]
		}
	}
	n := len(values)
	future := make([]float64, ahead)
	for k := range future {
		future[k] = level + dampedSum(k+1)*trend + season[(n+k)%period]
	}
	return preds, future
}

// bestOf runs each parameter set and keeps the one with the smallest
// backtest error.
func bestOf(values []float64, evalN, n int, run func(int) ([]float64, []float64)) ([]float64, []float64) {
	var bestP, bestF []float64
	bestErr := math.Inf(1)
	for i := range n {
		p, f := run(i)
		errs := backtestErrors(values, p, evalN)
		if len(errs) == 0 {
			if bestP == nil {
				bestP, bestF = p, f
			}
			continue
		}
		if e := meanAbs(errs); e < bestErr {
			bestErr, bestP, bestF = e, p, f
		}
	}
	return bestP, bestF
}

func firstPresent(values []float64) int {
	for i, v := range values {
		if !math.IsNaN(v) {
			return i
		}
	}
	return -1
}

func meanPresent(xs []float64) float64 {
	s, n := 0.0, 0
	for _, x := range xs {
		if !math.IsNaN(x) {
			s += x
			n++
		}
	}
	if n == 0 {
		return math.NaN()
	}
	return s / float64(n)
}
