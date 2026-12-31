package application

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

var guardNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// input: c1 in ExpandOnly, pool4 on Karpenter, a plan for 6 CPU / 8 GiB of placeholders.
func guardInput() GuardInput {
	s := domain.DefaultSettings()
	s.Agent.DefaultMode = domain.ModeExpandOnly
	p := pool4()
	return GuardInput{
		Plan: domain.Plan{PoolKey: domain.PoolKey{Cluster: "c1", Pool: p.Name}, At: guardNow, Action: domain.ActionNone,
			Placeholders: domain.Resources{CPUMillis: 6000, MemoryBytes: 8 * gib}},
		Cluster: c1, Caps: domain.Capabilities{Karpenter: true}, Pool: p, Settings: s, Now: guardNow,
		CurrentKnown: true, AddedKnown: true,
	}
}

func TestGuardDenies(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*GuardInput)
		want   string
		mode   domain.Mode
	}{
		"paused":  {func(in *GuardInput) { in.Settings.Agent.Paused = true }, "paused", domain.ModeObserve},
		"invalid": {func(in *GuardInput) { in.Settings.Invalid = []string{"capacitypolicies/x: bad"} }, "don't parse", domain.ModeObserve},
		"observe": {func(in *GuardInput) { in.Settings.Agent.DefaultMode = domain.ModeObserve }, "observe", domain.ModeObserve},
		"tenant":  {func(in *GuardInput) { in.Cluster.TenantID = "acme" }, "until the tenant opts in", domain.ModeObserve},
		"frozen": {func(in *GuardInput) {
			in.Settings.Policies = []domain.Policy{{Cluster: "c1", Freeze: []domain.Window{{Start: guardNow.Add(-time.Hour), End: guardNow.Add(time.Hour), Reason: "release"}}}}
		}, "frozen until", domain.ModeExpandOnly},
		"no engine":       {func(in *GuardInput) { in.Caps.Karpenter = false }, "Karpenter isn't running", domain.ModeExpandOnly},
		"unowned nodes":   {func(in *GuardInput) { in.Pool.Kind = "other" }, "nothing known owns", domain.ModeExpandOnly},
		"current unknown": {func(in *GuardInput) { in.CurrentKnown = false }, "couldn't be read", domain.ModeExpandOnly},
		"added unknown":   {func(in *GuardInput) { in.AddedKnown = false }, "hourly limit can't be checked", domain.ModeExpandOnly},
		"tenant group without autoscaler": {func(in *GuardInput) {
			in.Cluster.TenantID = "acme"
			in.Settings.Policies = []domain.Policy{{Cluster: "c1", TenantOptIn: true}}
			in.Pool.Kind = "nodegroup"
			in.Caps = domain.Capabilities{NodeGroups: true}
		}, "tenant's node groups", domain.ModeExpandOnly},
	} {
		in := guardInput()
		c.change(&in)
		v := Guard(in)
		if v.Change != nil || !strings.Contains(v.Reason, c.want) || v.Mode != c.mode {
			t.Errorf("%s: %+v, want a denial containing %q in %s", name, v, c.want, c.mode)
		}
	}
	// A freeze that has ended stops nothing.
	in := guardInput()
	in.Settings.Agent.Freeze = []domain.Window{{Start: guardNow.Add(-2 * time.Hour), End: guardNow}}
	if v := Guard(in); v.Change == nil {
		t.Errorf("ended freeze: %+v", v)
	}
}

func TestGuardRaisesPlaceholders(t *testing.T) {
	in := guardInput()
	v := Guard(in)
	if v.Change == nil || v.Change.Method != domain.MethodPlaceholders {
		t.Fatalf("%+v", v)
	}
	h := v.Headroom
	// pool4: 3.75 CPU and 15 GiB per node, so quarter-node placeholders.
	if got := h.Total(); got.CPUMillis < 6000 || got.MemoryBytes < 8*gib || h.Replicas != 7 || !h.OnlyRaise {
		t.Errorf("headroom %+v total %+v", h, h.Total())
	}
	// 8 CPU demand + 6.x placeholders on 15 CPU: no new node.
	if v.Change.NodesAdded != 0 {
		t.Errorf("nodes added %d", v.Change.NodesAdded)
	}
}

func TestGuardNeverLowersInExpandOnly(t *testing.T) {
	in := guardInput()
	in.Current = &domain.HeadroomSet{Pool: "general", Kind: "karpenter", Replicas: 4, PodCPUMillis: 2000, PodMemoryBytes: 4 * gib}
	v := Guard(in) // the plan asks for less than the 8 CPU / 16 GiB held
	if v.Change != nil || !strings.Contains(v.Reason, "never lowers") {
		t.Errorf("%+v", v)
	}
	// More memory but less CPU: raise memory, keep CPU.
	in.Plan.Placeholders = domain.Resources{CPUMillis: 1000, MemoryBytes: 24 * gib}
	v = Guard(in)
	if v.Change == nil {
		t.Fatalf("%+v", v)
	}
	if got := v.Headroom.Total(); got.CPUMillis < 8000 || got.MemoryBytes < 24*gib {
		t.Errorf("total %+v: lowered CPU", got)
	}
}

func TestGuardDeadband(t *testing.T) {
	in := guardInput()
	in.Current = &domain.HeadroomSet{Replicas: 6, PodCPUMillis: 1000, PodMemoryBytes: 8 * gib / 6}
	in.Plan.Placeholders = domain.Resources{CPUMillis: 6200, MemoryBytes: 8 * gib} // +3%
	if v := Guard(in); v.Change != nil {
		t.Errorf("rewrote for 3%%: %+v", v)
	}
}

func TestGuardHourlyLimitHoldsPlaceholdersBack(t *testing.T) {
	in := guardInput()
	in.Settings.Policies = []domain.Policy{{Cluster: "c1", MaxNodesPerHour: 3}}
	in.AddedLastHour = 2
	// Ask for 40 CPU: 8 demand + 40 needs ~9 more 3.75-CPU nodes.
	in.Plan.Placeholders = domain.Resources{CPUMillis: 40000, MemoryBytes: 8 * gib}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 9
	v := Guard(in)
	if v.Change == nil || v.Change.NodesAdded != 1 || !strings.Contains(v.Reason, "hourly limit") {
		t.Fatalf("%+v", v)
	}
	// 15 CPU supply + 1 node of 3.75 - 8 demand = 10.75 CPU at most.
	if got := v.Headroom.Total().CPUMillis; got > 10750+int64(v.Headroom.Replicas) {
		t.Errorf("placeholders hold %dm, past the limit", got)
	}
	in.AddedLastHour = 3
	in.Current = &domain.HeadroomSet{Replicas: 7, PodCPUMillis: 1000, PodMemoryBytes: 2 * gib}
	if v := Guard(in); v.Change != nil {
		t.Errorf("limit used up, still changed: %+v", v)
	}
}

func TestGuardGroupSizeWhereNoAutoscalerRuns(t *testing.T) {
	in := guardInput()
	in.Pool.Kind = "nodegroup"
	in.Caps = domain.Capabilities{NodeGroups: true}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 2
	v := Guard(in)
	if v.Change == nil || v.Change.Method != domain.MethodGroupSize || v.Change.Desired != 6 || v.Change.NodesAdded != 2 {
		t.Fatalf("%+v", v)
	}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionShrink, -1
	if v := Guard(in); v.Change != nil || !strings.Contains(v.Reason, "never removes") {
		t.Errorf("shrink: %+v", v)
	}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionExpand, 20
	in.AddedLastHour = 8
	if v := Guard(in); v.Change == nil || v.Change.NodesAdded != 2 || v.Change.Desired != 6 {
		t.Errorf("limited: %+v", v)
	}
	// With a cluster autoscaler, placeholders instead.
	in.Caps.ClusterAutoscaler = true
	if v := Guard(in); v.Change == nil || v.Change.Method != domain.MethodPlaceholders {
		t.Errorf("autoscaled: %+v", v)
	}
	// On AKS and GKE one pool can be autoscaled and the next not. In the
	// second, placeholders would wait forever.
	in.Pool.Autoscaled = new(false)
	if v := Guard(in); v.Change == nil || v.Change.Method != domain.MethodGroupSize {
		t.Errorf("a pool without autoscaling: %+v", v)
	}
	in.Pool.Autoscaled = new(true)
	if v := Guard(in); v.Change == nil || v.Change.Method != domain.MethodPlaceholders {
		t.Errorf("a pool with autoscaling: %+v", v)
	}
	// A tenant's: its cloud account isn't ours to change.
	in.Pool.Autoscaled = new(false)
	in.Cluster.TenantID = "acme"
	in.Settings.Policies = []domain.Policy{{Cluster: "c1", TenantOptIn: true}}
	if v := Guard(in); v.Change != nil || !strings.Contains(v.Reason, "tenant's node groups") {
		t.Errorf("a tenant's pool without autoscaling: %+v", v)
	}
}

// Whatever the inputs, ExpandOnly never asks for less than is held and
// never passes the hourly limit.
func TestGuardPropertiesExpandOnly(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 5000 {
		in := guardInput()
		in.Pool.Demand = domain.Resources{CPUMillis: rng.Int64N(20000), MemoryBytes: rng.Int64N(80 * gib)}
		in.Plan.Placeholders = domain.Resources{CPUMillis: rng.Int64N(60000), MemoryBytes: rng.Int64N(120 * gib)}
		in.Plan.NodesDelta = rng.IntN(20) - 5
		in.AddedLastHour = rng.IntN(12)
		if rng.IntN(3) > 0 {
			in.Current = &domain.HeadroomSet{Replicas: int32(rng.IntN(20)), PodCPUMillis: 1 + rng.Int64N(4000), PodMemoryBytes: 1 + rng.Int64N(8*gib)}
		}
		v := Guard(in)
		if v.Change == nil {
			continue
		}
		if in.Current != nil {
			cur, got := in.Current.Total(), v.Headroom.Total()
			if got.CPUMillis < cur.CPUMillis || got.MemoryBytes < cur.MemoryBytes {
				t.Fatalf("case %d: lowered %+v to %+v", i, cur, got)
			}
		}
		if !v.Headroom.OnlyRaise || v.Headroom.Replicas > domain.MaxPlaceholders {
			t.Fatalf("case %d: %+v", i, v.Headroom)
		}
		if room := domain.DefaultMaxNodesPerHour - in.AddedLastHour; v.Change.NodesAdded > max(room, 0)+1 {
			t.Fatalf("case %d: adds %d with %d left in the hour", i, v.Change.NodesAdded, room)
		}
	}
}

func TestSizePlaceholders(t *testing.T) {
	per := domain.Resources{CPUMillis: 4000, MemoryBytes: 16 * gib}
	h := domain.SizePlaceholders(domain.Resources{CPUMillis: 3000, MemoryBytes: 2 * gib}, per)
	if h.Replicas != 3 || h.PodCPUMillis != 1000 || h.Total().MemoryBytes < 2*gib {
		t.Errorf("%+v", h)
	}
	if h := domain.SizePlaceholders(domain.Resources{}, per); h.Replicas != 0 {
		t.Errorf("zero: %+v", h)
	}
	// No node to measure: the default size.
	if h := domain.SizePlaceholders(domain.Resources{CPUMillis: 2500}, domain.Resources{}); h.Replicas != 3 {
		t.Errorf("default: %+v", h)
	}
	// Past the limit, pods grow instead.
	big := domain.SizePlaceholders(domain.Resources{CPUMillis: 1_000_000, MemoryBytes: gib}, per)
	if big.Replicas != domain.MaxPlaceholders || big.Total().CPUMillis < 1_000_000 {
		t.Errorf("big: %+v", big)
	}
}
