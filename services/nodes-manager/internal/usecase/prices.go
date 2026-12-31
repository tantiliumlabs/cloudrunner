package usecase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// Prices puts cloud list prices on capacity snapshots. Prices are cached:
// a snapshot is taken every minute, and list prices change rarely.
type Prices struct {
	lists map[string]port.PriceList
	now   func() time.Time

	mu    sync.Mutex
	cache map[priceKey]priceEntry
}

const (
	// onDemandTTL: on-demand list prices change a few times a year.
	onDemandTTL = 24 * time.Hour
	// spotTTL: spot prices move through the day.
	spotTTL = time.Hour
	// missTTL: a failed lookup isn't tried again every minute.
	missTTL = 10 * time.Minute
	// lookupTimeout bounds one lookup, and snapshotBudget all of a
	// snapshot's, so a slow price list never holds a snapshot up for long.
	lookupTimeout  = 10 * time.Second
	snapshotBudget = 15 * time.Second
)

type priceKey struct {
	cloud, region, zone, instanceType string
	spot                              bool
	cpu, mem                          int64
}

type priceEntry struct {
	price port.Price
	err   error
	until time.Time
}

// NewPrices uses one price list per cloud.
func NewPrices(lists ...port.PriceList) *Prices {
	p := &Prices{lists: map[string]port.PriceList{}, now: time.Now, cache: map[priceKey]priceEntry{}}
	for _, l := range lists {
		p.lists[l.Cloud()] = l
	}
	return p
}

// PriceSnapshot prices every pool's nodes. A node it can't price leaves
// PricedNodes short of Nodes and says why in PriceMissing.
func (p *Prices) PriceSnapshot(ctx context.Context, cloud string, s *entity.CapacitySnapshot) {
	ctx, cancel := context.WithTimeout(ctx, snapshotBudget)
	defer cancel()
	list := p.lists[cloud]
	for i := range s.Pools {
		pool := &s.Pools[i]
		var sources []string
		for _, m := range pool.Machines {
			price, err := p.price(ctx, list, cloud, m)
			if err != nil {
				if pool.PriceMissing == "" {
					pool.PriceMissing = err.Error()
				}
				continue
			}
			pool.PricedNodes++
			pool.HourlyCost += price.USDPerHour
			pool.NodeHourlyCost = max(pool.NodeHourlyCost, price.USDPerHour)
			if !slices.Contains(sources, price.Source) {
				sources = append(sources, price.Source)
			}
		}
		slices.Sort(sources)
		pool.PriceSource = strings.Join(sources, ", ")
	}
}

func (p *Prices) price(ctx context.Context, list port.PriceList, cloud string, m entity.Machine) (port.Price, error) {
	switch {
	case list == nil && cloud == "":
		return port.Price{}, errors.New("the cluster's cloud isn't known")
	case list == nil:
		return port.Price{}, fmt.Errorf("no price list for cloud %q", cloud)
	case m.InstanceType == "":
		return port.Price{}, errors.New("a node has no instance type label")
	case m.Region == "":
		return port.Price{}, errors.New("a node has no region label")
	}
	k := priceKey{cloud, m.Region, m.Zone, m.InstanceType, m.Spot, m.CPUMillis, m.MemoryBytes}
	now := p.now()
	p.mu.Lock()
	e, ok := p.cache[k]
	p.mu.Unlock()
	if ok && now.Before(e.until) {
		return e.price, e.err
	}
	if ctx.Err() != nil {
		return port.Price{}, fmt.Errorf("%s: no time left to look its price up", m.InstanceType)
	}
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	price, err := list.HourlyPrice(lctx, m)
	cancel()
	switch {
	case err == nil && price.USDPerHour <= 0:
		err = fmt.Errorf("%s: %w", m.InstanceType, port.ErrNoPrice)
	case err != nil:
		err = fmt.Errorf("%s in %s: %w", m.InstanceType, m.Region, err)
	}
	ttl := onDemandTTL
	switch {
	case err != nil:
		ttl = missTTL
	case m.Spot:
		ttl = spotTTL
	}
	p.mu.Lock()
	p.cache[k] = priceEntry{price: price, err: err, until: now.Add(ttl)}
	p.mu.Unlock()
	return price, err
}
