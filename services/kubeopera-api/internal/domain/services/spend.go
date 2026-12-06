package services

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/pricing"
)

// SpendReport is a cloudspace's measured spend for one month, priced like
// the new-app wizard's quotes.
type SpendReport struct {
	Month    string     `json:"month"`
	Currency string     `json:"currency"`
	From     time.Time  `json:"from"`
	To       time.Time  `json:"to"`
	AsOf     time.Time  `json:"as_of"`
	ToDate   float64    `json:"to_date"`
	PerApp   []AppSpend `json:"per_app"`
	// Shared is the environments' own running cost (the vCluster, DNS,
	// GitOps agents), which belongs to no single app.
	Shared           AppSpend      `json:"shared"`
	Daily            []DaySpend    `json:"daily"`
	DailyAvg         float64       `json:"daily_avg"`
	ForecastMonthEnd float64       `json:"forecast_month_end"`
	Coverage         SpendCoverage `json:"coverage"`
	Method           SpendMethod   `json:"method"`
}

type AppSpend struct {
	AppID         string  `json:"app_id,omitempty"`
	AppName       string  `json:"app_name,omitempty"`
	AppDeleted    bool    `json:"app_deleted,omitempty"`
	Cost          float64 `json:"cost"`
	CPUCoreHours  float64 `json:"cpu_core_hours"`
	MemoryGBHours float64 `json:"memory_gb_hours"`
	// DiskGBHours is all disk measured, including what's free.
	DiskGBHours float64 `json:"disk_gb_hours"`
}

type DaySpend struct {
	Date string  `json:"date"`
	Cost float64 `json:"cost"`
}

// SpendCoverage says how much of the month so far was metered: spend is
// only counted for metered time, so a gap (meter off, API down) shows as
// MeteredHours < ElapsedHours rather than being guessed.
type SpendCoverage struct {
	MeteredHours float64    `json:"metered_hours"`
	ElapsedHours float64    `json:"elapsed_hours"`
	FirstSample  *time.Time `json:"first_sample,omitempty"`
	LastSample   *time.Time `json:"last_sample,omitempty"`
}

type SpendMethod struct {
	CPUPerCoreHourUSD  float64 `json:"cpu_per_core_hour_usd"`
	MemPerGBHourUSD    float64 `json:"memory_per_gb_hour_usd"`
	DiskPerGBHourUSD   float64 `json:"disk_per_gb_hour_usd"`
	DiskIncludedGB     float64 `json:"disk_included_gb"`
	RegionMultiplier   float64 `json:"region_multiplier"`
	FXRateFromUSD      float64 `json:"fx_rate_from_usd"`
	SampleIntervalSecs int     `json:"sample_interval_secs"`
	Basis              string  `json:"basis"`
	Forecast           string  `json:"forecast"`
}

var ErrInvalidMonth = fmt.Errorf("invalid month")

// SpendService reads metered usage and prices it.
type SpendService struct {
	usage ports.UsageRepository
	rates *pricing.Rates
	now   func() time.Time
}

func NewSpendService(usage ports.UsageRepository, rates *pricing.Rates) *SpendService {
	return &SpendService{usage: usage, rates: rates, now: time.Now}
}

// Spend reports month ("YYYY-MM", default this month) for tenantID's
// cloudspace, in region's prices and currency.
func (s *SpendService) Spend(ctx context.Context, tenantID, cloudSpaceID, month, region, currency string) (*SpendReport, error) {
	now := s.now().UTC()
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if month != "" {
		m, err := time.Parse("2006-01", month)
		if err != nil {
			return nil, fmt.Errorf("%w: use YYYY-MM", ErrInvalidMonth)
		}
		from = m.UTC()
	}
	if from.After(now) {
		return nil, fmt.Errorf("%w: %s hasn't started", ErrInvalidMonth, from.Format("2006-01"))
	}
	mult, fx, cur, err := s.rates.UsageFactors(region, currency)
	if err != nil {
		return nil, err
	}
	to := from.AddDate(0, 1, 0)
	totals, cov, err := s.usage.UsageByAppDay(ctx, tenantID, cloudSpaceID, from, to)
	if err != nil {
		return nil, err
	}
	return buildSpendReport(*s.rates, from, to, now, totals, cov, mult, fx, cur), nil
}

func buildSpendReport(rates pricing.Rates, from, to, now time.Time, totals []models.UsageTotal, cov models.UsageCoverage, mult, fx float64, currency string) *SpendReport {
	end := to
	if now.Before(end) {
		end = now
	}
	rep := &SpendReport{
		Month: from.Format("2006-01"), Currency: currency, From: from, To: to, AsOf: now,
		PerApp: []AppSpend{},
		Method: SpendMethod{
			CPUPerCoreHourUSD: rates.CPUPerCoreHourUSD, MemPerGBHourUSD: rates.MemPerGBHourUSD,
			DiskPerGBHourUSD: rates.DiskPerGBHourUSD, DiskIncludedGB: rates.DiskIncludedGB,
			RegionMultiplier: mult, FXRateFromUSD: fx, SampleIntervalSecs: cov.WindowSecs,
			Basis:    "Measured: every metering window, each running pod's CPU and memory requests x the window length, priced as (CPU core-hours x CPU rate + memory GB-hours x memory rate) x region multiplier x FX rate -- the same rates as the price shown before deploying. Persistent disk is measured too, and an app's disk beyond the included GB is priced at the disk rate. Excludes VAT.",
			Forecast: "Spend so far plus the average hourly spend over the metered hours, for every hour of the month not metered (the hours still to come, and any gap such as metering starting mid-month).",
		},
	}

	apps := make(map[string]*AppSpend)
	days := make(map[string]float64)
	for _, t := range totals {
		cost := rates.PriceUsage(t.CPUCoreSeconds, t.MemGBSeconds, mult, fx) + rates.PriceDisk(t.DiskGBSeconds, t.DiskSecs, mult, fx)
		target := &rep.Shared
		if t.AppID != "" {
			a, ok := apps[t.AppID]
			if !ok {
				a = &AppSpend{AppID: t.AppID, AppName: t.AppName, AppDeleted: t.AppDeleted}
				apps[t.AppID] = a
			}
			target = a
		}
		target.Cost += cost
		target.CPUCoreHours += t.CPUCoreSeconds / 3600
		target.MemoryGBHours += t.MemGBSeconds / 3600
		target.DiskGBHours += t.DiskGBSeconds / 3600
		days[t.Day.Format("2006-01-02")] += cost
		rep.ToDate += cost
	}
	for _, a := range apps {
		rep.PerApp = append(rep.PerApp, roundSpend(*a))
	}
	sort.Slice(rep.PerApp, func(i, j int) bool {
		if rep.PerApp[i].Cost != rep.PerApp[j].Cost {
			return rep.PerApp[i].Cost > rep.PerApp[j].Cost
		}
		return rep.PerApp[i].AppName < rep.PerApp[j].AppName
	})
	rep.Shared = roundSpend(rep.Shared)
	for d := from; d.Before(end); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		rep.Daily = append(rep.Daily, DaySpend{Date: key, Cost: money(days[key])})
	}

	metered := float64(cov.Windows*cov.WindowSecs) / 3600
	rep.Coverage = SpendCoverage{
		MeteredHours: math.Round(metered*100) / 100,
		ElapsedHours: math.Round(end.Sub(from).Hours()*100) / 100,
		FirstSample:  cov.First, LastSample: cov.Last,
	}
	rep.ForecastMonthEnd = rep.ToDate
	if metered > 0 {
		hourly := rep.ToDate / metered
		rep.DailyAvg = money(hourly * 24)
		if now.Before(to) {
			// Every hour of the month not metered -- still to come, or a
			// gap such as metering starting mid-month -- at the average.
			if unmetered := to.Sub(from).Hours() - metered; unmetered > 0 {
				rep.ForecastMonthEnd += hourly * unmetered
			}
		}
	}
	rep.ToDate = money(rep.ToDate)
	rep.ForecastMonthEnd = money(rep.ForecastMonthEnd)
	return rep
}

func money(v float64) float64 { return math.Round(v*100) / 100 }

func roundSpend(a AppSpend) AppSpend {
	a.Cost = money(a.Cost)
	a.CPUCoreHours = math.Round(a.CPUCoreHours*100) / 100
	a.MemoryGBHours = math.Round(a.MemoryGBHours*100) / 100
	a.DiskGBHours = math.Round(a.DiskGBHours*100) / 100
	return a
}
