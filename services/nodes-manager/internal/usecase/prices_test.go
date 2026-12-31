package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

type fakeList struct {
	prices map[string]float64 // by instance type
	calls  int
	err    error
}

func (f *fakeList) Cloud() string { return "aws" }

func (f *fakeList) HourlyPrice(_ context.Context, m entity.Machine) (port.Price, error) {
	f.calls++
	if f.err != nil {
		return port.Price{}, f.err
	}
	src := "aws price list"
	if m.Spot {
		src = "aws spot prices"
	}
	return port.Price{USDPerHour: f.prices[m.InstanceType], Source: src}, nil
}

func machine(t string, spot bool) entity.Machine {
	return entity.Machine{Region: "eu-north-1", Zone: "eu-north-1a", InstanceType: t, Spot: spot}
}

func TestPriceSnapshotSumsEachPool(t *testing.T) {
	f := &fakeList{prices: map[string]float64{"m5.large": 0.1, "m5.xlarge": 0.2}}
	p := NewPrices(f)
	s := &entity.CapacitySnapshot{Pools: []entity.CapacityPool{
		{Name: "a", Machines: []entity.Machine{machine("m5.large", false), machine("m5.xlarge", true), machine("m5.large", false)}},
	}}
	p.PriceSnapshot(context.Background(), "aws", s)
	got := s.Pools[0]
	if got.PricedNodes != 3 || got.PriceMissing != "" {
		t.Fatalf("priced %d, missing %q", got.PricedNodes, got.PriceMissing)
	}
	if d := got.HourlyCost - 0.4; d > 1e-9 || d < -1e-9 {
		t.Errorf("hourly cost %v, want 0.4", got.HourlyCost)
	}
	if got.NodeHourlyCost != 0.2 {
		t.Errorf("node hourly cost %v, want the dearest, 0.2", got.NodeHourlyCost)
	}
	if got.PriceSource != "aws price list, aws spot prices" {
		t.Errorf("source %q", got.PriceSource)
	}
	if f.calls != 2 {
		t.Errorf("%d lookups, want 2 (the second m5.large is cached)", f.calls)
	}
}

func TestPriceSnapshotSaysWhatIsMissing(t *testing.T) {
	f := &fakeList{prices: map[string]float64{"m5.large": 0.1}}
	p := NewPrices(f)
	s := &entity.CapacitySnapshot{Pools: []entity.CapacityPool{
		{Name: "a", Machines: []entity.Machine{machine("m5.large", false), machine("x9.huge", false)}},
		{Name: "b", Machines: []entity.Machine{{Region: "eu-north-1"}}},
		{Name: "c", Machines: []entity.Machine{{InstanceType: "m5.large"}}},
	}}
	p.PriceSnapshot(context.Background(), "aws", s)
	if s.Pools[0].PricedNodes != 1 || !strings.Contains(s.Pools[0].PriceMissing, "x9.huge") {
		t.Errorf("pool a: %+v", s.Pools[0])
	}
	if !strings.Contains(s.Pools[1].PriceMissing, "instance type") {
		t.Errorf("pool b: %q", s.Pools[1].PriceMissing)
	}
	if !strings.Contains(s.Pools[2].PriceMissing, "region") {
		t.Errorf("pool c: %q", s.Pools[2].PriceMissing)
	}
}

func TestPriceSnapshotUnknownCloud(t *testing.T) {
	p := NewPrices(&fakeList{})
	for cloud, want := range map[string]string{"": "cloud isn't known", "oci": `"oci"`} {
		s := &entity.CapacitySnapshot{Pools: []entity.CapacityPool{{Name: "a", Machines: []entity.Machine{machine("m5.large", false)}}}}
		p.PriceSnapshot(context.Background(), cloud, s)
		if s.Pools[0].PricedNodes != 0 || !strings.Contains(s.Pools[0].PriceMissing, want) {
			t.Errorf("cloud %q: %+v", cloud, s.Pools[0])
		}
	}
}

func TestPriceCacheExpires(t *testing.T) {
	f := &fakeList{prices: map[string]float64{"m5.large": 0.1}}
	p := NewPrices(f)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	get := func(spot bool) {
		if _, err := p.price(context.Background(), f, "aws", machine("m5.large", spot)); err != nil {
			t.Fatal(err)
		}
	}
	get(false)
	get(true)
	now = now.Add(2 * time.Hour) // spot expired, on-demand not
	get(false)
	get(true)
	if f.calls != 3 {
		t.Errorf("%d lookups, want 3", f.calls)
	}
	now = now.Add(23 * time.Hour)
	get(false)
	if f.calls != 4 {
		t.Errorf("%d lookups, want 4 after a day", f.calls)
	}
}

func TestPriceMissesAreCachedBriefly(t *testing.T) {
	f := &fakeList{err: errors.New("throttled")}
	p := NewPrices(f)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	for range 3 {
		if _, err := p.price(context.Background(), f, "aws", machine("m5.large", false)); err == nil {
			t.Fatal("want an error")
		}
	}
	if f.calls != 1 {
		t.Errorf("%d lookups, want 1", f.calls)
	}
	f.err = nil
	f.prices = map[string]float64{"m5.large": 0.1}
	now = now.Add(11 * time.Minute)
	if pr, err := p.price(context.Background(), f, "aws", machine("m5.large", false)); err != nil || pr.USDPerHour != 0.1 {
		t.Errorf("after the miss expired: %v, %v", pr, err)
	}
}

func TestZeroPriceIsNoPrice(t *testing.T) {
	f := &fakeList{prices: map[string]float64{}}
	p := NewPrices(f)
	_, err := p.price(context.Background(), f, "aws", machine("m5.large", false))
	if !errors.Is(err, port.ErrNoPrice) {
		t.Errorf("err %v, want ErrNoPrice", err)
	}
}

func TestNoTimeLeft(t *testing.T) {
	f := &fakeList{prices: map[string]float64{"m5.large": 0.1}}
	p := NewPrices(f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.price(ctx, f, "aws", machine("m5.large", false)); err == nil || f.calls != 0 {
		t.Errorf("err %v after %d calls", err, f.calls)
	}
}
