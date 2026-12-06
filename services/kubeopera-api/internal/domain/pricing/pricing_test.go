package pricing

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.005 }

func TestParseCPU(t *testing.T) {
	for in, want := range map[string]float64{"500m": 0.5, "1": 1, "1.5": 1.5, " 250m ": 0.25} {
		got, err := ParseCPU(in)
		if err != nil || got != want {
			t.Fatalf("ParseCPU(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "-1", "500x", "1Gi", "abc", "100"} {
		if _, err := ParseCPU(bad); !errors.Is(err, ErrInvalidQuote) {
			t.Fatalf("ParseCPU(%q) should fail", bad)
		}
	}
}

func TestParseMemoryGB(t *testing.T) {
	for in, want := range map[string]float64{"512Mi": 0.5, "1Gi": 1, "2G": 2, "256Mi": 0.25} {
		got, err := ParseMemoryGB(in)
		if err != nil || got != want {
			t.Fatalf("ParseMemoryGB(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0Mi", "1Pi", "1Ti", "lots"} {
		if _, err := ParseMemoryGB(bad); !errors.Is(err, ErrInvalidQuote) {
			t.Fatalf("ParseMemoryGB(%q) should fail", bad)
		}
	}
}

func TestQuoteMediumInUSD(t *testing.T) {
	// M: 0.5 core + 1 GB per instance, 2..4 instances, no region uplift.
	q, err := DefaultRates().QuoteFor(models.ResourceSpec{CPU: "500m", Memory: "1Gi"}, 2, 4, "us-east-1", "usd")
	if err != nil {
		t.Fatal(err)
	}
	hourly := 0.5*0.03 + 1*0.004 // 0.019
	if !near(q.HourlyPerInstance, hourly) || !near(q.MonthlyMin, hourly*2*730) || !near(q.MonthlyMax, hourly*4*730) {
		t.Fatalf("unexpected quote %+v", q)
	}
	if q.Currency != "USD" || q.Method.HoursPerMonth != 730 || q.Method.RegionMultiplier != 1 {
		t.Fatalf("method not reported: %+v", q.Method)
	}
}

func TestQuoteAppliesRegionAndFX(t *testing.T) {
	r := DefaultRates()
	q, err := r.QuoteFor(models.ResourceSpec{CPU: "1", Memory: "2Gi"}, 1, 1, "eu-west-1", "GBP")
	if err != nil {
		t.Fatal(err)
	}
	want := (1*0.03 + 2*0.004) * 1.1 * 0.79 * 730
	if !near(q.MonthlyMin, want) || q.Method.FXRateFromUSD != 0.79 || q.Method.RegionMultiplier != 1.1 {
		t.Fatalf("got %+v, want monthly %.2f", q, want)
	}
	// Unknown regions are priced at the base rate rather than refused.
	q2, err := r.QuoteFor(models.ResourceSpec{CPU: "1", Memory: "2Gi"}, 1, 1, "eu-west-2", "GBP")
	if err != nil || q2.Method.RegionMultiplier != 1 {
		t.Fatalf("unknown region: %+v %v", q2, err)
	}
}

func TestQuoteRejectsBadInput(t *testing.T) {
	r := DefaultRates()
	spec := models.ResourceSpec{CPU: "500m", Memory: "1Gi"}
	cases := []struct {
		min, max int
		currency string
	}{{-1, 1, "USD"}, {0, 0, "USD"}, {3, 2, "USD"}, {1, 101, "USD"}, {1, 1, "JPY"}}
	for _, c := range cases {
		if _, err := r.QuoteFor(spec, c.min, c.max, "", c.currency); !errors.Is(err, ErrInvalidQuote) {
			t.Fatalf("%+v should be rejected", c)
		}
	}
}

func TestEverySizeIsPriceable(t *testing.T) {
	r := DefaultRates()
	prev := 0.0
	for _, s := range Sizes {
		q, err := r.QuoteFor(s.Resources.Requests, s.Autoscaling.Min, s.Autoscaling.Max, "", "GBP")
		if err != nil {
			t.Fatalf("size %s: %v", s.ID, err)
		}
		if q.MonthlyMin <= prev {
			t.Fatalf("sizes should get more expensive: %s costs %.2f after %.2f", s.ID, q.MonthlyMin, prev)
		}
		prev = q.MonthlyMin
		if !s.Autoscaling.Enabled || s.Autoscaling.Min < 1 || s.Autoscaling.Max < s.Autoscaling.Min {
			t.Fatalf("size %s has an invalid autoscaling shape", s.ID)
		}
	}
}

func TestLoadRatesOverridesOnlyGivenFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pricing.json")
	if err := os.WriteFile(path, []byte(`{"cpu_per_core_hour_usd":0.05,"region_multipliers":{"eu-west-2":1.2},"fx_from_usd":{"gbp":0.8}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRates(path)
	if err != nil {
		t.Fatal(err)
	}
	if r.CPUPerCoreHourUSD != 0.05 || r.MemPerGBHourUSD != 0.004 || r.RegionMultipliers["eu-west-2"] != 1.2 ||
		r.RegionMultipliers["eu-west-1"] != 1.1 || r.FXFromUSD["GBP"] != 0.8 || r.FXFromUSD["EUR"] != 0.92 {
		t.Fatalf("unexpected rates %+v", r)
	}
	if _, err := LoadRates(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("a missing configured file must be an error")
	}
}

func TestJobQuotePerRunAndMonthly(t *testing.T) {
	rates := Rates{CPUPerCoreHourUSD: 0.03, MemPerGBHourUSD: 0.004, RegionMultipliers: map[string]float64{"r": 2}, FXFromUSD: map[string]float64{"USD": 1, "GBP": 0.5}}
	requests := models.ResourceSpec{CPU: "1", Memory: "1Gi"}

	// (0.03 + 0.004) x 2 x 0.5 = 0.034 an hour; 30 minutes is 0.017.
	runs := 100
	q, err := rates.JobQuoteFor(requests, 30, &runs, "r", "GBP")
	if err != nil {
		t.Fatal(err)
	}
	if q.PerRun != 0.017 || q.Monthly == nil || *q.Monthly != 1.7 || q.Currency != "GBP" {
		t.Fatalf("quote %+v", q)
	}

	// With no schedule there is no monthly figure to give.
	q, err = rates.JobQuoteFor(requests, 30, nil, "r", "GBP")
	if err != nil {
		t.Fatal(err)
	}
	if q.RunsPerMonth != nil || q.Monthly != nil {
		t.Fatalf("on-demand quote %+v", q)
	}

	// Monthly comes from the unrounded price, not from a rounded PerRun:
	// 1 minute is 0.000567, so 10000 runs is 5.67, not 5.70.
	runs = 10000
	q, err = rates.JobQuoteFor(requests, 1, &runs, "r", "GBP")
	if err != nil {
		t.Fatal(err)
	}
	if *q.Monthly != 5.67 {
		t.Fatalf("monthly %v", *q.Monthly)
	}

	for _, minutes := range []int{0, -1, 1441} {
		if _, err := rates.JobQuoteFor(requests, minutes, nil, "r", "GBP"); !errors.Is(err, ErrInvalidQuote) {
			t.Fatalf("%d minutes: %v", minutes, err)
		}
	}
	if _, err := rates.JobQuoteFor(models.ResourceSpec{CPU: "nope", Memory: "1Gi"}, 5, nil, "r", "GBP"); !errors.Is(err, ErrInvalidQuote) {
		t.Fatalf("bad cpu: %v", err)
	}
}
