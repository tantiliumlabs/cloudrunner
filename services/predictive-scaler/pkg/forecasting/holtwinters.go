// Package forecasting provides pure-Go time series forecasting algorithms.
// No external ML dependencies — Holt-Winters double exponential smoothing only.
package forecasting

import (
	"fmt"
	"math"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/predictive-scaler/internal/core/domain"
)

const MinDataPoints = 24

// HoltWinters runs double exponential smoothing (level + trend) on the input series
// and returns a forecast of horizonSteps future points with ±1.96*RMSE prediction intervals.
//
// alpha: level smoothing (0 < alpha < 1)
// beta:  trend smoothing (0 < beta < 1)
func HoltWinters(points []domain.MetricSeries, horizonSteps int, alpha, beta float64) ([]domain.ForecastPoint, float64, error) {
	n := len(points)
	if n < MinDataPoints {
		return nil, 0, fmt.Errorf("insufficient data: need at least %d points, got %d", MinDataPoints, n)
	}
	if horizonSteps <= 0 {
		horizonSteps = 6
	}

	vals := make([]float64, n)
	for i, p := range points {
		vals[i] = p.Value
	}

	// Initialise level and trend from the first two values.
	level := vals[0]
	trend := vals[1] - vals[0]

	fitted := make([]float64, n)
	for i := 0; i < n; i++ {
		prevLevel := level
		prevTrend := trend
		level = alpha*vals[i] + (1-alpha)*(prevLevel+prevTrend)
		trend = beta*(level-prevLevel) + (1-beta)*prevTrend
		fitted[i] = level + trend
	}

	// Compute RMSE over the fitted region.
	var sumSq float64
	for i := 0; i < n; i++ {
		diff := vals[i] - fitted[i]
		sumSq += diff * diff
	}
	rmse := math.Sqrt(sumSq / float64(n))
	margin := 1.96 * rmse

	// Determine the average interval between observations.
	lastTime := points[n-1].Timestamp
	var avgIntervalSecs float64
	if n >= 2 {
		totalSecs := points[n-1].Timestamp.Sub(points[0].Timestamp).Seconds()
		avgIntervalSecs = totalSecs / float64(n-1)
	} else {
		avgIntervalSecs = 60
	}

	// Project forward.
	forecast := make([]domain.ForecastPoint, horizonSteps)
	for h := 1; h <= horizonSteps; h++ {
		predicted := level + float64(h)*trend
		ts := lastTime.Add(time.Duration(float64(h)*avgIntervalSecs) * time.Second)
		forecast[h-1] = domain.ForecastPoint{
			Timestamp:  ts,
			Value:      math.Max(0, predicted),
			LowerBound: math.Max(0, predicted-margin),
			UpperBound: predicted + margin,
		}
	}

	// Confidence: inversely proportional to coefficient of variation.
	mean := meanOf(vals)
	cv := 0.0
	if mean != 0 {
		cv = rmse / mean
	}
	confidence := math.Max(0, math.Min(1, 1-cv))

	return forecast, confidence, nil
}

func meanOf(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}
