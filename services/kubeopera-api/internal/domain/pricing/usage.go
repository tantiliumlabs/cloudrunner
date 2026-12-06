package pricing

import (
	"fmt"
	"strings"
)

// UsageFactors are the region multiplier and FX rate a quote in region and
// currency uses, for pricing metered usage the same way.
func (r Rates) UsageFactors(region, currency string) (mult, fx float64, cur string, err error) {
	cur = strings.ToUpper(currency)
	if cur == "" {
		cur = "USD"
	}
	fx, ok := r.FXFromUSD[cur]
	if !ok {
		return 0, 0, "", fmt.Errorf("%w: unsupported currency %q", ErrInvalidQuote, currency)
	}
	mult = r.RegionMultipliers[region]
	if mult <= 0 {
		mult = 1.0
	}
	return mult, fx, cur, nil
}

// PriceUsage is what cpuCoreSeconds and memGBSeconds of reserved capacity
// cost, at the quote's rates times mult and fx.
func (r Rates) PriceUsage(cpuCoreSeconds, memGBSeconds, mult, fx float64) float64 {
	return (cpuCoreSeconds/3600*r.CPUPerCoreHourUSD + memGBSeconds/3600*r.MemPerGBHourUSD) * mult * fx
}

// PriceDisk is what diskGBSeconds of disk held for diskSecs costs, after the
// included allowance, at mult and fx. An app's first DiskIncludedGB are free.
func (r Rates) PriceDisk(diskGBSeconds float64, diskSecs int, mult, fx float64) float64 {
	billable := diskGBSeconds - r.DiskIncludedGB*float64(diskSecs)
	if billable <= 0 {
		return 0
	}
	return billable / 3600 * r.DiskPerGBHourUSD * mult * fx
}
