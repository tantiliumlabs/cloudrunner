// Package pricing estimates what an app costs to run, so tenants see a
// monthly price before they deploy. Prices use the same basis as
// k8s-monitor's cost reports (USD per CPU core-hour and per GB-hour of
// memory, times a region multiplier), so an estimate here and the spend
// reported later agree on method. Only resource *requests* are priced:
// that is what the platform reserves for the app.
package pricing

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// HoursPerMonth is the billing month used for every monthly figure.
const HoursPerMonth = 730

// Rates are the inputs to every quote. Base prices are in USD; FXFromUSD
// converts them to the currency a cloudspace budgets in.
type Rates struct {
	CPUPerCoreHourUSD float64 `json:"cpu_per_core_hour_usd"`
	MemPerGBHourUSD   float64 `json:"memory_per_gb_hour_usd"`
	// DiskPerGBHourUSD prices persistent disk beyond DiskIncludedGB per app.
	DiskPerGBHourUSD  float64            `json:"disk_per_gb_hour_usd"`
	DiskIncludedGB    float64            `json:"disk_included_gb"`
	RegionMultipliers map[string]float64 `json:"region_multipliers"`
	FXFromUSD         map[string]float64 `json:"fx_from_usd"`
}

// DefaultRates match k8s-monitor's pricing-config.json defaults. The FX
// rates are placeholders for deployments that don't set PRICING_CONFIG_PATH
// and are reported back with every quote so nobody mistakes them for live
// rates.
func DefaultRates() Rates {
	return Rates{
		CPUPerCoreHourUSD: 0.03,
		MemPerGBHourUSD:   0.004,
		// About $0.08 per GB-month, AWS's gp3 list price.
		DiskPerGBHourUSD: 0.00011,
		DiskIncludedGB:   5,
		RegionMultipliers: map[string]float64{
			"us-east-1":      1.0,
			"us-west-2":      1.05,
			"eu-west-1":      1.1,
			"ap-southeast-1": 1.15,
		},
		FXFromUSD: map[string]float64{"USD": 1.0, "GBP": 0.79, "EUR": 0.92},
	}
}

// LoadRates reads a rates file (same field names as Rates). An empty path
// returns DefaultRates; fields missing from the file keep their defaults.
func LoadRates(path string) (Rates, error) {
	rates := DefaultRates()
	if path == "" {
		return rates, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return rates, fmt.Errorf("read pricing config: %w", err)
	}
	var file Rates
	if err := json.Unmarshal(raw, &file); err != nil {
		return rates, fmt.Errorf("parse pricing config: %w", err)
	}
	if file.CPUPerCoreHourUSD > 0 {
		rates.CPUPerCoreHourUSD = file.CPUPerCoreHourUSD
	}
	if file.MemPerGBHourUSD > 0 {
		rates.MemPerGBHourUSD = file.MemPerGBHourUSD
	}
	if file.DiskPerGBHourUSD > 0 {
		rates.DiskPerGBHourUSD = file.DiskPerGBHourUSD
	}
	if file.DiskIncludedGB > 0 {
		rates.DiskIncludedGB = file.DiskIncludedGB
	}
	for k, v := range file.RegionMultipliers {
		if v > 0 {
			rates.RegionMultipliers[k] = v
		}
	}
	for k, v := range file.FXFromUSD {
		if v > 0 {
			rates.FXFromUSD[strings.ToUpper(k)] = v
		}
	}
	return rates, nil
}

// Size is a named preset the new-app wizard offers. Resources and
// Autoscaling are exactly the shapes POST /apps already accepts in
// configuration.resources and configuration.autoscaling.
type Size struct {
	ID          string             `json:"id"`
	Label       string             `json:"label"`
	Summary     string             `json:"summary"`
	Resources   models.Resources   `json:"resources"`
	Autoscaling models.Autoscaling `json:"autoscaling"`
}

// Sizes are the S/M/L presets. M runs 2 instances so a restart never takes
// the app offline, which is why the UI recommends it.
var Sizes = []Size{
	{
		ID: "S", Label: "Small", Summary: "1 instance: side projects and internal tools",
		Resources: models.Resources{
			Requests: models.ResourceSpec{CPU: "250m", Memory: "512Mi"},
			Limits:   models.ResourceSpec{CPU: "500m", Memory: "1Gi"},
		},
		Autoscaling: models.Autoscaling{Enabled: true, Min: 1, Max: 2, CPUTarget: 70, MemoryTarget: 80},
	},
	{
		ID: "M", Label: "Medium", Summary: "2 instances: most production apps",
		Resources: models.Resources{
			Requests: models.ResourceSpec{CPU: "500m", Memory: "1Gi"},
			Limits:   models.ResourceSpec{CPU: "1", Memory: "2Gi"},
		},
		Autoscaling: models.Autoscaling{Enabled: true, Min: 2, Max: 4, CPUTarget: 70, MemoryTarget: 80},
	},
	{
		ID: "L", Label: "Large", Summary: "3 instances: heavy traffic or memory-hungry work",
		Resources: models.Resources{
			Requests: models.ResourceSpec{CPU: "1", Memory: "2Gi"},
			Limits:   models.ResourceSpec{CPU: "2", Memory: "4Gi"},
		},
		Autoscaling: models.Autoscaling{Enabled: true, Min: 3, Max: 6, CPUTarget: 70, MemoryTarget: 80},
	},
}

// Quote is the monthly price of running an app with a given shape.
type Quote struct {
	Currency string `json:"currency"`
	// MonthlyMin is the price at the minimum instance count -- what the
	// app costs when traffic doesn't trigger autoscaling.
	MonthlyMin float64 `json:"monthly_min"`
	// MonthlyMax is the price if autoscaling holds the maximum instance
	// count for the whole month.
	MonthlyMax        float64 `json:"monthly_max"`
	HourlyPerInstance float64 `json:"hourly_per_instance"`
	Method            Method  `json:"method"`
}

// Method states how a quote was worked out, so every price shown to a
// tenant can be traced back to its inputs.
type Method struct {
	HoursPerMonth     int     `json:"hours_per_month"`
	CPUCoresRequested float64 `json:"cpu_cores_requested"`
	MemoryGBRequested float64 `json:"memory_gb_requested"`
	CPUPerCoreHourUSD float64 `json:"cpu_per_core_hour_usd"`
	MemPerGBHourUSD   float64 `json:"memory_per_gb_hour_usd"`
	RegionMultiplier  float64 `json:"region_multiplier"`
	FXRateFromUSD     float64 `json:"fx_rate_from_usd"`
	MinInstances      int     `json:"min_instances"`
	MaxInstances      int     `json:"max_instances"`
	Basis             string  `json:"basis"`
}

var ErrInvalidQuote = fmt.Errorf("invalid pricing request")

// QuoteFor prices requests (per instance) at min..max instances in region,
// in currency.
func (r Rates) QuoteFor(requests models.ResourceSpec, minInstances, maxInstances int, region, currency string) (Quote, error) {
	cores, err := ParseCPU(requests.CPU)
	if err != nil {
		return Quote{}, err
	}
	gb, err := ParseMemoryGB(requests.Memory)
	if err != nil {
		return Quote{}, err
	}
	// Min 0 is a queue worker with nothing to do, which costs nothing.
	if minInstances < 0 || maxInstances < 1 || maxInstances < minInstances || maxInstances > 100 {
		return Quote{}, fmt.Errorf("%w: instances must satisfy 0 <= min <= max <= 100, with max at least 1", ErrInvalidQuote)
	}
	currency = strings.ToUpper(currency)
	if currency == "" {
		currency = "USD"
	}
	fx, ok := r.FXFromUSD[currency]
	if !ok {
		return Quote{}, fmt.Errorf("%w: unsupported currency %q", ErrInvalidQuote, currency)
	}
	mult := r.RegionMultipliers[region]
	if mult <= 0 {
		mult = 1.0
	}

	hourly := (cores*r.CPUPerCoreHourUSD + gb*r.MemPerGBHourUSD) * mult * fx
	return Quote{
		Currency:          currency,
		MonthlyMin:        round2(hourly * float64(minInstances) * HoursPerMonth),
		MonthlyMax:        round2(hourly * float64(maxInstances) * HoursPerMonth),
		HourlyPerInstance: round4(hourly),
		Method: Method{
			HoursPerMonth:     HoursPerMonth,
			CPUCoresRequested: cores,
			MemoryGBRequested: gb,
			CPUPerCoreHourUSD: r.CPUPerCoreHourUSD,
			MemPerGBHourUSD:   r.MemPerGBHourUSD,
			RegionMultiplier:  mult,
			FXRateFromUSD:     fx,
			MinInstances:      minInstances,
			MaxInstances:      maxInstances,
			Basis:             "(CPU cores x CPU rate + memory GB x memory rate) x region multiplier x FX rate x instances x hours per month; resource requests only, excluding VAT",
		},
	}, nil
}

var quantityPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([a-zA-Z]*)$`)

// ParseCPU reads a Kubernetes CPU quantity ("500m", "1", "1.5") as cores.
func ParseCPU(q string) (float64, error) {
	m := quantityPattern.FindStringSubmatch(strings.TrimSpace(q))
	if m == nil {
		return 0, fmt.Errorf("%w: cpu %q", ErrInvalidQuote, q)
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	switch m[2] {
	case "":
	case "m":
		v /= 1000
	default:
		return 0, fmt.Errorf("%w: cpu unit %q", ErrInvalidQuote, m[2])
	}
	if v <= 0 || v > 64 {
		return 0, fmt.Errorf("%w: cpu must be between 0 and 64 cores", ErrInvalidQuote)
	}
	return v, nil
}

// ParseMemoryGB reads a Kubernetes memory quantity ("512Mi", "2Gi", "1G")
// as GB (binary units count as GiB, matching k8s-monitor).
func ParseMemoryGB(q string) (float64, error) {
	m := quantityPattern.FindStringSubmatch(strings.TrimSpace(q))
	if m == nil {
		return 0, fmt.Errorf("%w: memory %q", ErrInvalidQuote, q)
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	switch m[2] {
	case "Ki", "K", "k":
		v /= 1024 * 1024
	case "Mi", "M":
		v /= 1024
	case "Gi", "G":
	case "Ti", "T":
		v *= 1024
	case "":
		v /= 1024 * 1024 * 1024
	default:
		return 0, fmt.Errorf("%w: memory unit %q", ErrInvalidQuote, m[2])
	}
	if v <= 0 || v > 512 {
		return 0, fmt.Errorf("%w: memory must be between 0 and 512 GB", ErrInvalidQuote)
	}
	return v, nil
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

// JobQuote is what a job costs: it uses nothing between runs, so it is priced
// per run. RunsPerMonth and Monthly are set only for a job on a schedule.
type JobQuote struct {
	Currency        string   `json:"currency"`
	DurationMinutes int      `json:"duration_minutes"`
	PerRun          float64  `json:"per_run"`
	RunsPerMonth    *int     `json:"runs_per_month,omitempty"`
	Monthly         *float64 `json:"monthly,omitempty"`
	Basis           string   `json:"basis"`
}

const maxJobQuoteMinutes = 1440

// JobQuoteFor prices one run of durationMinutes at requests, in the same way
// as QuoteFor. A nil runsPerMonth means the job has no schedule.
func (r Rates) JobQuoteFor(requests models.ResourceSpec, durationMinutes int, runsPerMonth *int, region, currency string) (JobQuote, error) {
	if durationMinutes < 1 || durationMinutes > maxJobQuoteMinutes {
		return JobQuote{}, fmt.Errorf("%w: duration must be between 1 and %d minutes", ErrInvalidQuote, maxJobQuoteMinutes)
	}
	one, err := r.QuoteFor(requests, 1, 1, region, currency)
	if err != nil {
		return JobQuote{}, err
	}
	// From the unrounded hourly price: a run often costs a fraction of a cent.
	hourly := (one.Method.CPUCoresRequested*r.CPUPerCoreHourUSD + one.Method.MemoryGBRequested*r.MemPerGBHourUSD) *
		one.Method.RegionMultiplier * one.Method.FXRateFromUSD
	perRun := hourly * float64(durationMinutes) / 60
	out := JobQuote{
		Currency:        one.Currency,
		DurationMinutes: durationMinutes,
		PerRun:          round4(perRun),
		RunsPerMonth:    runsPerMonth,
		Basis:           "(CPU cores x CPU rate + memory GB x memory rate) x region multiplier x FX rate x run time; resource requests only, for a run that succeeds first time, excluding VAT",
	}
	if runsPerMonth != nil {
		monthly := round2(perRun * float64(*runsPerMonth))
		out.Monthly = &monthly
	}
	return out, nil
}
