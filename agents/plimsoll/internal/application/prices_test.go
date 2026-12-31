package application

import (
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

// priced: nodes-manager priced every node of p at node an hour.
func priced(p domain.Pool, node float64) domain.Pool {
	p.PricedNodes, p.NodeHourlyCost, p.HourlyCost, p.PriceSource = p.Nodes, node, node*float64(p.Nodes), "aws price list"
	return p
}

func TestPriceOrder(t *testing.T) {
	s := domain.Settings{Profiles: []domain.NodePoolProfile{{Cluster: "c1", Pool: "typed", NodeHourlyCost: 0.5}}}
	seen := &domain.SeenPrice{NodeHourlyCost: 0.3, Source: "aws spot prices", At: time.Unix(0, 0)}
	for name, c := range map[string]struct {
		pool                domain.Pool
		node, total         float64
		source, missingPart string
	}{
		"typed wins":      {priced(domain.Pool{Name: "typed", Nodes: 2, LaunchingNodes: 1}, 0.2), 0.5, 1.5, "git", ""},
		"snapshot":        {priced(domain.Pool{Name: "p", Nodes: 2, LaunchingNodes: 1}, 0.2), 0.2, 0.6, "aws price list", ""},
		"empty: seen":     {domain.Pool{Name: "p", LaunchingNodes: 1, LastPrice: seen}, 0.3, 0.3, "last seen: aws spot prices", ""},
		"not all":         {domain.Pool{Name: "p", Nodes: 3, PricedNodes: 2, NodeHourlyCost: 0.2, PriceMissing: "x9.huge: no list price", LastPrice: seen}, 0, 0, "", "2 of its 3 nodes priced: x9.huge"},
		"launching":       {domain.Pool{Name: "p", LaunchingNodes: 1}, 0, 0, "", "launching"},
		"empty, no price": {domain.Pool{Name: "p"}, 0, 0, "", ""},
	} {
		got := s.PriceOf("c1", c.pool)
		if got.Node != c.node || !near(got.Total, c.total) || got.Source != c.source ||
			(c.missingPart == "") != (got.Missing == "") || !strings.Contains(got.Missing, c.missingPart) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func near(a, b float64) bool { d := a - b; return d < 1e-9 && d > -1e-9 }

func TestTheCostCapUsesSnapshotPrices(t *testing.T) {
	in := guardInput()
	in.Pool.Kind = "nodegroup"
	in.Caps = domain.Capabilities{NodeGroups: true}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 3
	in.Settings.Policies = []domain.Policy{{Cluster: "c1", MaxHourlyCost: 1}}
	in.Pool = priced(in.Pool, 0.15) // 4 nodes: 0.6 of 1
	in.ClusterPools = []domain.Pool{in.Pool, priced(domain.Pool{Name: "builds", Nodes: 1}, 0.1)}
	v := Guard(in)
	// 0.7 used, 0.3 left: two more at 0.15.
	if v.Change == nil || v.Change.NodesAdded != 2 {
		t.Fatalf("%+v", v)
	}
}

func TestTheCostCapUsesTheLastPriceForAnEmptyPool(t *testing.T) {
	in := guardInput()
	in.Pool = domain.Pool{Name: "general", Kind: "nodegroup", LastPrice: &domain.SeenPrice{NodeHourlyCost: 0.4, Source: "aws price list"}}
	in.Caps = domain.Capabilities{NodeGroups: true}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 1
	in.Settings.Policies = []domain.Policy{{Cluster: "c1", MaxHourlyCost: 0.3}}
	in.ClusterPools = []domain.Pool{in.Pool}
	if v := Guard(in); v.Change != nil || !strings.Contains(v.Reason, "cost cap") {
		t.Errorf("0.4 a node is past a cap of 0.3: %+v", v)
	}
}

func TestTheObserverRemembersPricesForAnEmptyPool(t *testing.T) {
	r := newRig(domain.DefaultSettings(), c1)
	k := domain.PoolKey{Cluster: "c1", Pool: pool4().Name}
	price := 0.2
	r.nm.pool = func(p *domain.Pool) { *p = priced(*p, price) }
	r.minutes(3)
	if got := r.h.prices[k]; got.NodeHourlyCost != 0.2 || got.Source != "aws price list" || r.h.priceSaves != 1 {
		t.Fatalf("stored %+v after %d saves, want one save", got, r.h.priceSaves)
	}
	price = 0.25 // a new price is stored at once
	r.minutes(1)
	if r.h.prices[k].NodeHourlyCost != 0.25 || r.h.priceSaves != 2 {
		t.Fatalf("after a change: %+v, %d saves", r.h.prices[k], r.h.priceSaves)
	}

	// The pool empties: its snapshot has no prices, the last one stands in.
	r.nm.pool = func(p *domain.Pool) { p.Nodes, p.SchedulableNodes = 0, 0 }
	r.minutes(1)
	if lp := r.o.snaps["c1"].Pools[0].LastPrice; lp == nil || lp.NodeHourlyCost != 0.25 {
		t.Fatalf("empty pool's last price: %+v", lp)
	}

	// A restarted observer reads it back from the database.
	r2 := newRig(domain.DefaultSettings(), c1)
	r2.h = r.h
	r2.o.history = r.h
	r2.nm.pool = r.nm.pool
	r2.minutes(1)
	if lp := r2.o.snaps["c1"].Pools[0].LastPrice; lp == nil || lp.NodeHourlyCost != 0.25 {
		t.Fatalf("after a restart: %+v", lp)
	}
}

func TestDecisionsRecordTheirPrice(t *testing.T) {
	r := newRig(domain.DefaultSettings(), c1)
	r.nm.pool = func(p *domain.Pool) { *p = priced(*p, 0.2) }
	r.nm.demand["c1"] = 9000
	r.minutes(12)
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	if len(r.h.decisions) == 0 {
		t.Fatal("no decisions")
	}
	d := r.h.decisions[len(r.h.decisions)-1]
	if d.Price == nil || d.Price.Node != 0.2 || d.Price.Source != "aws price list" {
		t.Errorf("price %+v", d.Price)
	}
}
