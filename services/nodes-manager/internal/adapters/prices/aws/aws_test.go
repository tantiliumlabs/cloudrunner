package aws

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/pricing"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// product has the shape of a Price List product, cut to the fields read.
const product = `{"product":{"attributes":{"instanceType":"m5.large"}},
 "terms":{"OnDemand":{"ABC.JRTCKXETXF":{"priceDimensions":{
  "ABC.JRTCKXETXF.6YS6EN2CT7":{"unit":"Hrs","pricePerUnit":{"USD":"0.1020000000"}}}}}}}`

type fakeProducts struct {
	docs []string
	in   *pricing.GetProductsInput
}

func (f *fakeProducts) GetProducts(_ context.Context, in *pricing.GetProductsInput, _ ...func(*pricing.Options)) (*pricing.GetProductsOutput, error) {
	f.in = in
	return &pricing.GetProductsOutput{PriceList: f.docs}, nil
}

type fakeSpot struct {
	out []ec2types.SpotPrice
	err error
}

func (f *fakeSpot) DescribeSpotPriceHistory(context.Context, *ec2.DescribeSpotPriceHistoryInput, ...func(*ec2.Options)) (*ec2.DescribeSpotPriceHistoryOutput, error) {
	return &ec2.DescribeSpotPriceHistoryOutput{SpotPriceHistory: f.out}, f.err
}

func list(p *fakeProducts, s *fakeSpot) *List {
	l := &List{products: p, now: func() time.Time { return time.Unix(0, 0) }}
	l.spot = func(string) spotAPI { return s }
	return l
}

var large = entity.Machine{Region: "eu-north-1", Zone: "eu-north-1b", InstanceType: "m5.large"}

func TestOnDemand(t *testing.T) {
	p := &fakeProducts{docs: []string{product}}
	got, err := list(p, nil).HourlyPrice(context.Background(), large)
	if err != nil || got.USDPerHour != 0.102 || got.Source != "aws price list" {
		t.Fatalf("got %+v, %v", got, err)
	}
	want := map[string]string{"instanceType": "m5.large", "regionCode": "eu-north-1", "operatingSystem": "Linux", "capacitystatus": "Used"}
	for _, f := range p.in.Filters {
		if v, ok := want[aws.ToString(f.Field)]; ok && v != aws.ToString(f.Value) {
			t.Errorf("filter %s = %s", aws.ToString(f.Field), aws.ToString(f.Value))
		}
		delete(want, aws.ToString(f.Field))
	}
	if len(want) > 0 {
		t.Errorf("filters missing: %v", want)
	}
}

func TestOnDemandTakesTheDearestProduct(t *testing.T) {
	dear := `{"terms":{"OnDemand":{"x":{"priceDimensions":{"y":{"unit":"Hrs","pricePerUnit":{"USD":"0.2"}}}}}}}`
	got, err := list(&fakeProducts{docs: []string{product, dear, "not json"}}, nil).HourlyPrice(context.Background(), large)
	if err != nil || got.USDPerHour != 0.2 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestOnDemandNone(t *testing.T) {
	zero := `{"terms":{"OnDemand":{"x":{"priceDimensions":{"y":{"unit":"Hrs","pricePerUnit":{"USD":"0.0000000000"}}}}}}}`
	for _, docs := range [][]string{nil, {zero}} {
		if _, err := list(&fakeProducts{docs: docs}, nil).HourlyPrice(context.Background(), large); !errors.Is(err, port.ErrNoPrice) {
			t.Errorf("%v: err %v", docs, err)
		}
	}
}

func TestSpotUsesTheNodesZone(t *testing.T) {
	s := &fakeSpot{out: []ec2types.SpotPrice{
		{AvailabilityZone: aws.String("eu-north-1a"), SpotPrice: aws.String("0.050")},
		{AvailabilityZone: aws.String("eu-north-1b"), SpotPrice: aws.String("0.031")},
	}}
	m := large
	m.Spot = true
	got, err := list(nil, s).HourlyPrice(context.Background(), m)
	if err != nil || got.USDPerHour != 0.031 || got.Source != "aws spot prices" {
		t.Fatalf("got %+v, %v", got, err)
	}
	m.Zone = "eu-north-1c" // no price there: the dearest
	if got, _ := list(nil, s).HourlyPrice(context.Background(), m); got.USDPerHour != 0.05 {
		t.Errorf("other zone: %v", got.USDPerHour)
	}
}

func TestSpotNone(t *testing.T) {
	m := large
	m.Spot = true
	if _, err := list(nil, &fakeSpot{}).HourlyPrice(context.Background(), m); !errors.Is(err, port.ErrNoPrice) {
		t.Errorf("err %v", err)
	}
	if _, err := list(nil, &fakeSpot{err: errors.New("denied")}).HourlyPrice(context.Background(), m); err == nil {
		t.Error("want the API error")
	}
}
