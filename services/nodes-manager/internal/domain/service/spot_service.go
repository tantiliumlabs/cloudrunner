package service

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// SpotPrice holds spot pricing and interruption data for an instance type in a zone
type SpotPrice struct {
	InstanceType     string
	Zone             string
	CurrentPrice     float64
	OnDemandPrice    float64
	SavingsPct       float64
	InterruptionFreq string // low | medium | high
	Available        bool
}

type cacheEntry struct {
	prices    []SpotPrice
	fetchedAt time.Time
}

// SpotAdvisor fetches and caches spot prices from EC2
type SpotAdvisor struct {
	mu    sync.Mutex
	cache map[string]*cacheEntry // key: region
	ttl   time.Duration
}

// NewSpotAdvisor creates a new SpotAdvisor with a 5-minute cache TTL
func NewSpotAdvisor() *SpotAdvisor {
	return &SpotAdvisor{
		cache: make(map[string]*cacheEntry),
		ttl:   5 * time.Minute,
	}
}

// GetSpotPrices returns spot prices for instance families in a region, using the cache
func (s *SpotAdvisor) GetSpotPrices(ctx context.Context, region string, families []string) ([]SpotPrice, error) {
	s.mu.Lock()
	entry, ok := s.cache[region]
	s.mu.Unlock()

	if ok && time.Since(entry.fetchedAt) < s.ttl {
		return filterByFamily(entry.prices, families), nil
	}

	prices, err := s.fetchFromAWS(ctx, region, families)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	s.cache[region] = &cacheEntry{prices: prices, fetchedAt: time.Now()}
	s.mu.Unlock()

	return prices, nil
}

func (s *SpotAdvisor) fetchFromAWS(ctx context.Context, region string, families []string) ([]SpotPrice, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}

	client := ec2.NewFromConfig(cfg)

	// Build instance type filters from families (e.g. "m5" → "m5.*")
	filters := []ec2types.Filter{}
	if len(families) > 0 {
		vals := make([]string, 0, len(families))
		for _, f := range families {
			vals = append(vals, f+".*")
		}
		filters = append(filters, ec2types.Filter{
			Name:   aws.String("instance-type"),
			Values: vals,
		})
	}

	endTime := time.Now()
	startTime := endTime.Add(-1 * time.Hour)

	input := &ec2.DescribeSpotPriceHistoryInput{
		StartTime:           &startTime,
		EndTime:             &endTime,
		ProductDescriptions: []string{"Linux/UNIX"},
		Filters:             filters,
	}

	result, err := client.DescribeSpotPriceHistory(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("DescribeSpotPriceHistory: %w", err)
	}

	// Deduplicate to latest price per instance-type+zone
	latest := make(map[string]*ec2types.SpotPrice)
	for i := range result.SpotPriceHistory {
		sp := &result.SpotPriceHistory[i]
		key := fmt.Sprintf("%s:%s", sp.InstanceType, aws.ToString(sp.AvailabilityZone))
		if existing, ok := latest[key]; !ok || sp.Timestamp.After(*existing.Timestamp) {
			latest[key] = sp
		}
	}

	prices := make([]SpotPrice, 0, len(latest))
	for _, sp := range latest {
		price := 0.0
		if sp.SpotPrice != nil {
			if parsed, err := strconv.ParseFloat(*sp.SpotPrice, 64); err == nil {
				price = parsed
			}
		}
		prices = append(prices, SpotPrice{
			InstanceType:     string(sp.InstanceType),
			Zone:             aws.ToString(sp.AvailabilityZone),
			CurrentPrice:     price,
			InterruptionFreq: classifyInterruption(price),
			Available:        true,
		})
	}
	return prices, nil
}

// classifyInterruption provides a rough interruption frequency estimate based on price level.
// A real implementation would use the EC2 Spot Interruption Advisor API.
func classifyInterruption(priceUSD float64) string {
	switch {
	case priceUSD < 0.05:
		return "high"
	case priceUSD < 0.15:
		return "medium"
	default:
		return "low"
	}
}

func filterByFamily(prices []SpotPrice, families []string) []SpotPrice {
	if len(families) == 0 {
		return prices
	}
	out := make([]SpotPrice, 0)
	for _, p := range prices {
		for _, f := range families {
			if len(p.InstanceType) >= len(f) && p.InstanceType[:len(f)] == f {
				out = append(out, p)
				break
			}
		}
	}
	return out
}
