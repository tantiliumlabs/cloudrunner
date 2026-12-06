package services

import (
	"math"
	"time"
)

// SLO status values.
const (
	SLOStatusHealthy   = "healthy"
	SLOStatusAtRisk    = "at_risk"
	SLOStatusBreaching = "breaching"
	SLOStatusNoData    = "no_data"
)

// Multi-window burn-rate alerts (Google SRE workbook, chapter 5). A rate of 1
// spends the whole budget in exactly the SLO window. Fast burn at 14.4 spends
// 2% of a 30-day budget in an hour; slow burn at 6 spends 5% in six hours.
// The short window must agree, so an alert stops soon after the problem does.
const (
	fastBurnRate = 14.4
	slowBurnRate = 6.0
	// atRiskBurnRate over 6h marks an SLO "at risk" on the page.
	atRiskBurnRate = 2.0
)

// BurnWindow is an error-rate window used for burn rates.
type BurnWindow struct {
	Key  string
	Span time.Duration
}

var (
	burn5m  = BurnWindow{"5m", 5 * time.Minute}
	burn30m = BurnWindow{"30m", 30 * time.Minute}
	burn1h  = BurnWindow{"1h", time.Hour}
	burn6h  = BurnWindow{"6h", 6 * time.Hour}
)

// latencyBuckets are ingress-nginx's default request-duration buckets in ms.
// A latency threshold must be one of them to be counted exactly.
var latencyBuckets = []int{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000}

// SnapLatencyThreshold rounds ms up to the next bucket; 0 when ms is beyond
// the largest bucket or not positive.
func SnapLatencyThreshold(ms int) int {
	if ms <= 0 {
		return 0
	}
	for _, b := range latencyBuckets {
		if ms <= b {
			return b
		}
	}
	return 0
}

// GoodTotal is a count of good and total events.
type GoodTotal struct {
	Good, Total float64
}

func (g GoodTotal) add(o GoodTotal) GoodTotal {
	return GoodTotal{Good: g.Good + o.Good, Total: g.Total + o.Total}
}

// SLI is good/total, and false when nothing was counted.
func (g GoodTotal) SLI() (float64, bool) {
	if g.Total <= 0 {
		return 0, false
	}
	sli := g.Good / g.Total
	return math.Max(0, math.Min(1, sli)), true
}

// BurnRate is the error ratio divided by the error budget (1 - target).
func BurnRate(g GoodTotal, target float64) (float64, bool) {
	sli, ok := g.SLI()
	budget := 1 - target
	if !ok || budget <= 0 {
		return 0, false
	}
	return (1 - sli) / budget, true
}

// BudgetRemaining is the share of the error budget left, 1 for untouched and
// below 0 once it's overspent.
func BudgetRemaining(g GoodTotal, target float64) (float64, bool) {
	burn, ok := BurnRate(g, target)
	if !ok {
		return 0, false
	}
	return 1 - burn, true
}

// AllowedBadMinutes is how many minutes of total failure the budget allows
// over the window.
func AllowedBadMinutes(target float64, windowDays int) float64 {
	return (1 - target) * float64(windowDays) * 24 * 60
}

// BurnAlert is "critical" for a fast burn, "high" for a slow one, or "".
func BurnAlert(burns map[string]*float64) string {
	both := func(a, b BurnWindow, rate float64) bool {
		x, y := burns[a.Key], burns[b.Key]
		return x != nil && y != nil && *x >= rate && *y >= rate
	}
	switch {
	case both(burn1h, burn5m, fastBurnRate):
		return "critical"
	case both(burn6h, burn30m, slowBurnRate):
		return "high"
	}
	return ""
}

// SLOStatus places an SLO from its whole-window figures and its 6h burn.
func SLOStatus(window GoodTotal, target float64, burn6h *float64) string {
	sli, ok := window.SLI()
	switch {
	case !ok:
		return SLOStatusNoData
	case sli < target:
		return SLOStatusBreaching
	case burn6h != nil && *burn6h >= atRiskBurnRate:
		return SLOStatusAtRisk
	}
	if rem, ok := BudgetRemaining(window, target); ok && rem < 0.25 {
		return SLOStatusAtRisk
	}
	return SLOStatusHealthy
}

// minRequestsFor is how many requests a window needs before "auto"
// availability trusts them over address checks: 100 an hour, at least 20.
func minRequestsFor(span time.Duration) float64 {
	return math.Max(20, 100*span.Hours())
}
