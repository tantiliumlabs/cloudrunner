package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

func ptr[T any](v T) *T { return &v }

func TestPageLimitsWinOverGit(t *testing.T) {
	s := domain.Settings{
		Policies: []domain.Policy{{Cluster: "c1", Mode: domain.ModeAuto, MaxNodes: 6, MaxHourlyCost: 3}},
		Profiles: []domain.NodePoolProfile{{Cluster: "c1", Pool: "general", MinNodes: 4, NodeHourlyCost: 0.2, BootSeconds: 90}},
		Limits: []domain.Limits{
			{Cluster: "c1", MaxHourlyCost: ptr(5.0)},
			{Cluster: "c1", Pool: "general", MinNodes: ptr(2), NodeHourlyCost: ptr(0.0)},
		},
	}
	p := s.PolicyFor("c1")
	if p.MaxHourlyCost != 5 || p.MaxNodes != 6 || p.Mode != domain.ModeAuto {
		t.Errorf("policy %+v", p)
	}
	if g := s.GitPolicy("c1"); g.MaxHourlyCost != 3 {
		t.Errorf("git policy changed: %+v", g)
	}
	k := domain.PoolKey{Cluster: "c1", Pool: "general"}
	if pr := s.ProfileFor(k); pr.MinNodes != 2 || pr.NodeHourlyCost != 0 || pr.BootSeconds != 90 {
		t.Errorf("profile %+v", pr)
	}
	// A page price of 0 drops git's: nodes-manager's list price is used.
	pool := priced(domain.Pool{Name: "general", Nodes: 2}, 0.3)
	if pp := s.PriceOf("c1", pool); pp.Node != 0.3 || pp.Source != "aws price list" {
		t.Errorf("price %+v", pp)
	}
	s.Limits[1].NodeHourlyCost = ptr(0.25)
	if pp := s.PriceOf("c1", pool); pp.Node != 0.25 || pp.Source != "capacity page" {
		t.Errorf("page price %+v", pp)
	}
}

func TestThePagesMinNodesStopsAShrink(t *testing.T) {
	in := shrinkInput()
	in.Pool.Kind = "nodegroup"
	in.Caps = domain.Capabilities{NodeGroups: true}
	// Git allows the shrink; the page doesn't.
	in.Settings.Profiles = []domain.NodePoolProfile{{Cluster: "c1", Pool: "general", MinNodes: 3}}
	if v := Guard(in); v.Change == nil {
		t.Fatalf("control: git's floor of 3 allows it: %+v", v)
	}
	in.Settings.Limits = []domain.Limits{{Cluster: "c1", Pool: "general", MinNodes: ptr(4)}}
	if v := Guard(in); v.Change != nil || !strings.Contains(v.Reason, "keeps at least 4") {
		t.Errorf("the page's floor of 4: %+v", v)
	}
}

func TestLimitsValidate(t *testing.T) {
	for name, c := range map[string]struct {
		l    domain.Limits
		want string
	}{
		"ok cluster":      {domain.Limits{Cluster: "c1", MaxNodes: ptr(0), MaxNodesPerHour: ptr(1), MaxHourlyCost: ptr(0.0)}, ""},
		"ok pool":         {domain.Limits{Cluster: "c1", Pool: "dev-workers", MinNodes: ptr(4), NodeHourlyCost: ptr(0.17)}, ""},
		"no cluster":      {domain.Limits{}, "no cluster"},
		"per hour 0":      {domain.Limits{Cluster: "c1", MaxNodesPerHour: ptr(0)}, "max_nodes_per_hour"},
		"pool on cluster": {domain.Limits{Cluster: "c1", MinNodes: ptr(1)}, "per pool"},
		"cap on pool":     {domain.Limits{Cluster: "c1", Pool: "p", MaxHourlyCost: ptr(1.0)}, "per cluster"},
		"huge cost":       {domain.Limits{Cluster: "c1", MaxHourlyCost: ptr(1e9)}, "max_hourly_cost"},
		"bad pool":        {domain.Limits{Cluster: "c1", Pool: "a b", MinNodes: ptr(1)}, "pool name"},
	} {
		err := c.l.Validate()
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type fixedLimits struct {
	l   []domain.Limits
	err error
}

func (f fixedLimits) Limits(context.Context) ([]domain.Limits, error) { return f.l, f.err }
func (f fixedLimits) SetLimits(context.Context, domain.Limits) (domain.Limits, error) {
	return domain.Limits{}, nil
}
func (f fixedLimits) LimitChanges(context.Context, string, int) ([]domain.LimitChange, error) {
	return nil, nil
}

func TestWithLimitsFailsClosed(t *testing.T) {
	git := fixedSettings{s: domain.DefaultSettings()}
	s, err := WithLimits(git, fixedLimits{l: []domain.Limits{{Cluster: "c1", MaxNodes: ptr(3)}}}).Settings(context.Background())
	if err != nil || s.PolicyFor("c1").MaxNodes != 3 {
		t.Fatalf("%+v, %v", s.PolicyFor("c1"), err)
	}
	s, err = WithLimits(git, fixedLimits{err: errors.New("db down")}).Settings(context.Background())
	if err == nil || !s.ReadAt.IsZero() {
		t.Errorf("unreadable limits must give no settings: %v, read at %v", err, s.ReadAt)
	}
}

func TestTheObserverKeepsItsSettingsWhileLimitsAreUnreadable(t *testing.T) {
	lim := &switchLimits{l: []domain.Limits{{Cluster: "c1", MaxNodes: ptr(3)}}}
	r := newRigWith(fixedSettings{s: domain.DefaultSettings()}, c1)
	r.o.settings = WithLimits(r.o.settings, lim)
	r.minutes(1)
	if r.o.Settings().PolicyFor("c1").MaxNodes != 3 {
		t.Fatal("page limits not read")
	}
	lim.err = errors.New("db down")
	r.clock = r.clock.Add(time.Minute)
	r.minutes(1)
	if r.o.Settings().PolicyFor("c1").MaxNodes != 3 {
		t.Error("the page's limits were dropped while unreadable")
	}
}

type switchLimits struct {
	fixedLimits
	l   []domain.Limits
	err error
}

func (s *switchLimits) Limits(context.Context) ([]domain.Limits, error) { return s.l, s.err }
