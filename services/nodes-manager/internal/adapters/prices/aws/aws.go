// Package aws prices EC2 machines: on-demand from the AWS Price List API,
// spot from EC2's spot price history. Both need only read permissions
// (pricing:GetProducts, ec2:DescribeSpotPriceHistory).
package aws

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
	pricingtypes "github.com/aws/aws-sdk-go-v2/service/pricing/types"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// The Price List API is served from a few regions only; us-east-1 has
// every region's prices.
const priceListRegion = "us-east-1"

type productsAPI interface {
	GetProducts(ctx context.Context, in *pricing.GetProductsInput, opts ...func(*pricing.Options)) (*pricing.GetProductsOutput, error)
}

type spotAPI interface {
	DescribeSpotPriceHistory(ctx context.Context, in *ec2.DescribeSpotPriceHistoryInput, opts ...func(*ec2.Options)) (*ec2.DescribeSpotPriceHistoryOutput, error)
}

// List is the AWS price list.
type List struct {
	once     sync.Once
	cfg      aws.Config
	cfgErr   error
	products productsAPI
	spot     func(region string) spotAPI
	now      func() time.Time
}

// New signs in with the default AWS credentials on first use.
func New() *List { return &List{now: time.Now} }

// Cloud implements port.PriceList.
func (l *List) Cloud() string { return "aws" }

func (l *List) signIn(ctx context.Context) error {
	l.once.Do(func() {
		if l.products != nil {
			return // tests
		}
		l.cfg, l.cfgErr = config.LoadDefaultConfig(ctx, config.WithRegion(priceListRegion))
		if l.cfgErr != nil {
			return
		}
		l.products = pricing.NewFromConfig(l.cfg)
		l.spot = func(region string) spotAPI {
			return ec2.NewFromConfig(l.cfg, func(o *ec2.Options) { o.Region = region })
		}
	})
	if l.cfgErr != nil {
		return fmt.Errorf("%w: %v", port.ErrNotConfigured, l.cfgErr)
	}
	return nil
}

// HourlyPrice implements port.PriceList.
func (l *List) HourlyPrice(ctx context.Context, m entity.Machine) (port.Price, error) {
	if err := l.signIn(ctx); err != nil {
		return port.Price{}, err
	}
	if m.Spot {
		return l.spotPrice(ctx, m)
	}
	return l.onDemand(ctx, m)
}

func (l *List) onDemand(ctx context.Context, m entity.Machine) (port.Price, error) {
	term := func(field, value string) pricingtypes.Filter {
		return pricingtypes.Filter{Type: pricingtypes.FilterTypeTermMatch, Field: aws.String(field), Value: aws.String(value)}
	}
	out, err := l.products.GetProducts(ctx, &pricing.GetProductsInput{
		ServiceCode: aws.String("AmazonEC2"),
		Filters: []pricingtypes.Filter{
			term("instanceType", m.InstanceType), term("regionCode", m.Region),
			term("operatingSystem", "Linux"), term("tenancy", "Shared"), term("preInstalledSw", "NA"),
			term("capacitystatus", "Used"), term("licenseModel", "No License required"),
		},
		MaxResults: aws.Int32(10),
	})
	if err != nil {
		return port.Price{}, err
	}
	best := 0.0
	for _, doc := range out.PriceList {
		if v, err := onDemandUSD(doc); err == nil {
			best = max(best, v) // more than one product: the dearest
		}
	}
	if best <= 0 {
		return port.Price{}, port.ErrNoPrice
	}
	return port.Price{USDPerHour: best, Source: "aws price list"}, nil
}

// onDemandUSD reads the hourly USD price from one Price List product.
func onDemandUSD(doc string) (float64, error) {
	var p struct {
		Terms struct {
			OnDemand map[string]struct {
				PriceDimensions map[string]struct {
					Unit         string            `json:"unit"`
					PricePerUnit map[string]string `json:"pricePerUnit"`
				} `json:"priceDimensions"`
			} `json:"OnDemand"`
		} `json:"terms"`
	}
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		return 0, err
	}
	best := 0.0
	for _, t := range p.Terms.OnDemand {
		for _, d := range t.PriceDimensions {
			if d.Unit != "Hrs" {
				continue
			}
			if v, err := strconv.ParseFloat(d.PricePerUnit["USD"], 64); err == nil {
				best = max(best, v)
			}
		}
	}
	if best <= 0 {
		return 0, port.ErrNoPrice
	}
	return best, nil
}

func (l *List) spotPrice(ctx context.Context, m entity.Machine) (port.Price, error) {
	now := l.now()
	out, err := l.spot(m.Region).DescribeSpotPriceHistory(ctx, &ec2.DescribeSpotPriceHistoryInput{
		InstanceTypes:       []ec2types.InstanceType{ec2types.InstanceType(m.InstanceType)},
		ProductDescriptions: []string{"Linux/UNIX"},
		StartTime:           aws.Time(now), // only the price in force now, per zone
		EndTime:             aws.Time(now),
	})
	if err != nil {
		return port.Price{}, err
	}
	zone, dearest := 0.0, 0.0
	for _, h := range out.SpotPriceHistory {
		v, err := strconv.ParseFloat(aws.ToString(h.SpotPrice), 64)
		if err != nil {
			continue
		}
		dearest = max(dearest, v)
		if aws.ToString(h.AvailabilityZone) == m.Zone {
			zone = max(zone, v)
		}
	}
	switch {
	case zone > 0:
		return port.Price{USDPerHour: zone, Source: "aws spot prices"}, nil
	case dearest > 0:
		return port.Price{USDPerHour: dearest, Source: "aws spot prices"}, nil
	}
	return port.Price{}, port.ErrNoPrice
}
