package application

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// shrinkInput: c1 in Auto; pool4 holds 8 CPU / 8 GiB of placeholders and
// the plan needs 2 CPU / 4 GiB.
func shrinkInput() GuardInput {
	in := guardInput()
	in.Settings.Agent.DefaultMode = domain.ModeAuto
	in.Pool.Demand = domain.Resources{CPUMillis: 4000, MemoryBytes: 10 * gib}
	in.Current = &domain.HeadroomSet{Pool: "general", Kind: "karpenter", Replicas: 8, PodCPUMillis: 1000, PodMemoryBytes: gib}
	in.Plan.Action, in.Plan.NodesDelta = domain.ActionShrink, -2
	in.Plan.Placeholders = domain.Resources{CPUMillis: 2000, MemoryBytes: 4 * gib}
	in.Plan.Keep = in.Plan.Placeholders
	in.ShrinkKnown, in.ReviewKnown = true, true
	in.Review = &domain.Review{Nodes: 4, ExpiresAt: guardNow.Add(time.Hour), Person: &domain.Opinion{Approve: true}}
	return in
}

func TestGuardShrinksAStepAtATime(t *testing.T) {
	in := shrinkInput()
	v := Guard(in)
	if v.Change == nil || !v.Change.Shrink || v.Headroom.OnlyRaise || v.Change.Before != in.Current || !v.Release {
		t.Fatalf("%+v", v)
	}
	// 20% of 4 nodes is less than one, so one node: 8 - 3.75 = 4.25 CPU.
	if got := v.Headroom.Total().CPUMillis; got < 4250 || got > 4250+int64(v.Headroom.Replicas) || !strings.Contains(v.Reason, "one step") {
		t.Errorf("%dm: %s", got, v.Reason)
	}
	// Capacity needed within two hours stays.
	in.Plan.Keep.CPUMillis = 7000
	if v := Guard(in); v.Change == nil || v.Headroom.Total().CPUMillis < 7000 {
		t.Errorf("keep: %+v", v)
	}
	in = shrinkInput()
	in.Settings.Agent.DefaultMode = domain.ModeExpandOnly
	if v := Guard(in); v.Change != nil || v.Release || !strings.Contains(v.Reason, "never lowers") {
		t.Errorf("ExpandOnly: %+v", v)
	}
}

func TestGuardRefusesAShrink(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*GuardInput)
		want   string
	}{
		"changes unknown": {func(in *GuardInput) { in.ShrinkKnown = false }, "recent changes couldn't be read"},
		"blocked":         {func(in *GuardInput) { in.Shrink.BlockedUntil = guardNow.Add(time.Hour) }, "left pods without room"},
		"just shrunk":     {func(in *GuardInput) { in.Shrink.LastTry = guardNow.Add(-29 * time.Minute) }, "just changed"},
		"just grown":      {func(in *GuardInput) { in.Shrink.LastAdded = guardNow.Add(-29 * time.Minute) }, "just changed"},
		"pods waiting":    {func(in *GuardInput) { in.Waiting = 1 }, "waiting for room"},
		"frozen": {func(in *GuardInput) {
			in.Settings.Agent.Freeze = []domain.Window{{Start: guardNow.Add(-time.Hour), End: guardNow.Add(time.Hour)}}
		}, "frozen"},
		"untrusted":       {func(in *GuardInput) { in.Plan.ExpandOnly = true }, "placeholders hold"},
		"hold":            {func(in *GuardInput) { in.Plan.Action = domain.ActionHold }, "placeholders hold"},
		"no spare node":   {func(in *GuardInput) { in.Plan.Action = domain.ActionNone }, "placeholders hold"},
		"hardly anything": {func(in *GuardInput) { in.Plan.Keep = domain.Resources{CPUMillis: 7700, MemoryBytes: 8 * gib} }, "placeholders hold"},
	} {
		for _, kind := range []string{"karpenter", "nodegroup"} {
			in := shrinkInput()
			if kind == "nodegroup" {
				in.Pool.Kind, in.Caps = kind, domain.Capabilities{NodeGroups: true}
			}
			c.change(&in)
			v := Guard(in)
			if v.Change != nil && (kind == "karpenter" || name != "hardly anything") {
				t.Errorf("%s on a %s: %+v", name, kind, v)
			}
			if kind == "karpenter" && !strings.Contains(v.Reason, c.want) {
				t.Errorf("%s: %q, want %q", name, v.Reason, c.want)
			}
		}
	}
}

func TestGuardHoldsOnlyInAuto(t *testing.T) {
	in := shrinkInput()
	in.Plan.Action = domain.ActionHold
	if v := Guard(in); !v.Hold || v.Change != nil {
		t.Errorf("%+v", v)
	}
	in.Settings.Agent.DefaultMode = domain.ModeExpandOnly
	if v := Guard(in); v.Hold {
		t.Error("held in ExpandOnly")
	}
}

func TestGuardClearsAnEmptyPoolsPlaceholders(t *testing.T) {
	in := shrinkInput()
	in.Pool = domain.Pool{Name: "general", Kind: "karpenter"}
	in.Plan.Action, in.Plan.Placeholders, in.Plan.Keep = domain.ActionNone, domain.Resources{}, domain.Resources{}
	if v := Guard(in); v.Change == nil || !v.Change.Shrink || v.Headroom.Replicas != 0 {
		t.Errorf("%+v", v)
	}
}

// Whatever the inputs, Auto never goes below the plan, never frees more
// than a step, and never lowers on a plan that isn't a shrink.
func TestGuardPropertiesAuto(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	shrinks := 0
	for i := range 5000 {
		in := shrinkInput()
		in.Pool.Nodes = 4 + rng.IntN(30)
		in.Current.Replicas, in.Current.PodCPUMillis = int32(1+rng.IntN(20)), 1+rng.Int64N(4000)
		in.Plan.Placeholders = domain.Resources{CPUMillis: rng.Int64N(12000), MemoryBytes: rng.Int64N(40 * gib)}
		in.Plan.Keep = domain.Resources{CPUMillis: in.Plan.Placeholders.CPUMillis + rng.Int64N(3000), MemoryBytes: in.Plan.Placeholders.MemoryBytes}
		in.Plan.Action = []domain.Action{domain.ActionShrink, domain.ActionHold, domain.ActionExpand, domain.ActionNone}[rng.IntN(4)]
		in.Plan.ExpandOnly = rng.IntN(5) == 0
		v := Guard(in)
		if v.Change == nil {
			continue
		}
		cur, got, per := in.Current.Total(), v.Headroom.Total(), perNode(in.Pool)
		if !v.Change.Shrink {
			if got.CPUMillis < cur.CPUMillis || got.MemoryBytes < cur.MemoryBytes || !v.Headroom.OnlyRaise {
				t.Fatalf("case %d: lowered without a shrink: %+v", i, v)
			}
			continue
		}
		shrinks++
		n := max(1, int64(in.Pool.Nodes)/5)
		if in.Plan.Action != domain.ActionShrink || in.Plan.ExpandOnly ||
			got.CPUMillis < in.Plan.Keep.CPUMillis || got.MemoryBytes < in.Plan.Keep.MemoryBytes ||
			got.CPUMillis < cur.CPUMillis-n*per.CPUMillis || got.MemoryBytes < cur.MemoryBytes-n*per.MemoryBytes {
			t.Fatalf("case %d: %+v from %+v, plan %+v", i, got, cur, in.Plan)
		}
	}
	if shrinks < 200 {
		t.Errorf("only %d shrinks: the test covers too little", shrinks)
	}
}

var general = domain.PoolKey{Cluster: "c1", Pool: "general"}

// autoRig runs c1 in Auto with two days of steady history, so forecasts are
// trusted: 4 CPU and 30 GiB of demand on four nodes.
func autoRig(t *testing.T, held int32) *rig {
	t.Helper()
	s := domain.DefaultSettings()
	s.Agent.DefaultMode = domain.ModeAuto
	s.Headroom = []domain.HeadroomPool{{Cluster: "c1", Pool: "general", Floor: domain.Resources{CPUMillis: 1000, MemoryBytes: 2 * gib}}}
	r := newRig(s, c1)
	r.nm.caps = domain.Capabilities{Karpenter: true}
	r.nm.demand["c1"] = 4000
	if held > 0 {
		r.nm.headroom = map[string]domain.HeadroomSet{"general": {Pool: "general", Kind: "karpenter", Replicas: held, PodCPUMillis: 1000, PodMemoryBytes: 2 * gib}}
	}
	first := r.clock.Truncate(domain.SampleStep).Add(-48 * time.Hour)
	for i := range 576 {
		x := domain.EmptySample(first.Add(time.Duration(i) * domain.SampleStep))
		x.DemandCPU, x.DemandMemory = 4000, float64(30*gib)
		r.h.samples[general] = append(r.h.samples[general], x)
	}
	return r
}

func TestAutoLowersPlaceholdersEveryHalfHourDownToTheFloor(t *testing.T) {
	r := autoRig(t, 9)
	r.minutes(6)
	if len(r.nm.sets) != 1 || r.nm.sets[0].OnlyRaise || r.nm.sets[0].Total().CPUMillis >= 9000 {
		t.Fatalf("sets %+v, decisions %+v", r.nm.sets, r.h.decisions)
	}
	r.minutes(25) // within half an hour: nothing more
	if len(r.nm.sets) != 1 {
		t.Fatalf("%d changes within half an hour", len(r.nm.sets))
	}
	r.minutes(180)
	last := r.nm.sets[len(r.nm.sets)-1].Total()
	if last.CPUMillis < 1000 || last.CPUMillis > 1100 || last.MemoryBytes < 2*gib {
		t.Errorf("ended at %+v, want the floor", last)
	}
	for i := 1; i < len(r.nm.sets); i++ {
		if r.nm.sets[i].Total().CPUMillis > r.nm.sets[i-1].Total().CPUMillis {
			t.Errorf("went back up: %+v", r.nm.sets)
		}
	}
}

func TestPodsWithoutRoomUndoAShrinkWithinAMinute(t *testing.T) {
	r := autoRig(t, 9)
	r.minutes(6)
	before := int64(9000)
	// A pod for another pool changes nothing.
	r.nm.pending = []domain.PendingPod{{Namespace: "ci", Name: "build", Since: r.clock, Pools: []string{"builds"}}}
	r.minutes(1)
	if len(r.nm.sets) != 1 {
		t.Fatalf("another pool's pod undid the shrink: %+v", r.nm.sets)
	}
	r.nm.pending = []domain.PendingPod{{Namespace: "shop", Name: "web", Since: r.clock, Pools: []string{"general"}}}
	r.minutes(1)
	if len(r.nm.sets) != 2 || r.nm.sets[1].Total().CPUMillis < before || !r.nm.sets[1].OnlyRaise {
		t.Fatalf("sets %+v", r.nm.sets)
	}
	d := r.h.decisions[len(r.h.decisions)-1]
	if !d.Applied || !d.Change.Rollback || !strings.HasPrefix(d.Verdict, "rollback") || !strings.Contains(d.Plan.Reasons[0], "shop/web") {
		t.Errorf("%+v", d)
	}
	// Once only, and no shrink for a day even when the pod has its room.
	r.minutes(5)
	r.nm.pending = nil
	r.minutes(23*60 + 30)
	if len(r.nm.sets) != 2 {
		t.Fatalf("changed again within a day: %+v", r.nm.sets[2:])
	}
	r.minutes(60)
	if len(r.nm.sets) < 3 || r.nm.sets[2].Total().CPUMillis >= before {
		t.Errorf("never shrunk again: %d changes", len(r.nm.sets))
	}
}

func TestARollbackStopsAtTheKillSwitchAndIsTriedAgain(t *testing.T) {
	r := autoRig(t, 9)
	r.minutes(6)
	r.nm.pending = []domain.PendingPod{{Name: "web", Since: r.clock}} // an older nodes-manager names no pools
	*r.paused = true
	r.minutes(1)
	if len(r.nm.sets) != 1 {
		t.Fatal("changed while paused")
	}
	*r.paused = false
	r.minutes(1)
	if len(r.nm.sets) != 2 {
		t.Errorf("not tried again: %d changes", len(r.nm.sets))
	}
}

func TestAShrinkThatCouldntBeStoredStillCounts(t *testing.T) {
	r := autoRig(t, 9)
	r.h.saveFails = true
	r.minutes(26)
	if len(r.nm.sets) != 1 {
		t.Fatalf("%d shrinks in 26 minutes with the database refusing writes", len(r.nm.sets))
	}
	r.nm.pending = []domain.PendingPod{{Name: "web", Since: r.clock}}
	r.minutes(1)
	if len(r.nm.sets) != 2 {
		t.Error("the shrink wasn't undone")
	}
}

func TestNoShrinkWhenHistoryCantBeRead(t *testing.T) {
	r := autoRig(t, 9)
	r.h.readFails = true
	r.minutes(40)
	if len(r.nm.sets) != 0 {
		t.Errorf("%+v", r.nm.sets)
	}
}

func TestARestartDoesntShrinkAgain(t *testing.T) {
	r := autoRig(t, 9)
	r.minutes(6)
	o := NewObserver(r.nm, r.h, r.o.settings, r.lead, r.h, r.agent, noMetrics{}, r.o.log)
	o.now = r.o.now
	r.o = o
	r.minutes(20)
	if len(r.nm.sets) != 1 {
		t.Errorf("%d changes", len(r.nm.sets))
	}
}

// groupRig: the same pool as a node group no autoscaler manages.
func groupRig(t *testing.T) *rig {
	r := autoRig(t, 0)
	r.nm.caps = domain.Capabilities{NodeGroups: true}
	r.nm.pool = func(p *domain.Pool) { p.Kind = "nodegroup" }
	return r
}

func TestAutoRemovesOneNodeWhereNoAutoscalerRuns(t *testing.T) {
	r := groupRig(t)
	r.minutes(6)
	d := r.h.decisions[len(r.h.decisions)-1]
	if r.nm.removals != 1 || d.Change == nil || d.Change.DrainID != "d1" || d.Change.Desired != 3 || len(r.nm.sets)+len(r.nm.holds) != 0 {
		t.Fatalf("removals %d, %+v %+v", r.nm.removals, d, d.Change)
	}
	r.minutes(25)
	if r.nm.removals != 1 {
		t.Errorf("%d removals in half an hour", r.nm.removals)
	}
}

func TestPodsWithoutRoomBringARemovedNodeBack(t *testing.T) {
	for status, want := range map[string]int{"succeeded": 4, "failed": 0, "partial": 0} {
		r := groupRig(t)
		r.minutes(6)
		r.nm.drain.Status = status
		r.nm.pool = func(p *domain.Pool) {
			p.Kind, p.Nodes, p.SchedulableNodes = "nodegroup", 3, 3
			p.Allocatable = domain.Resources{CPUMillis: 12000, MemoryBytes: 48 * gib}
			p.System = domain.Resources{CPUMillis: 750, MemoryBytes: 3 * gib}
		}
		r.nm.pending = []domain.PendingPod{{Name: "web", Since: r.clock}}
		r.minutes(1)
		if want == 0 && len(r.nm.raises) != 0 || want > 0 && (len(r.nm.raises) != 1 || r.nm.raises[0] != want) {
			t.Errorf("%s: raised to %v, want %d", status, r.nm.raises, want)
		}
	}
}

// ramp makes the plan a hold: an event an hour out needs the spare nodes.
func rampRig(t *testing.T) *rig {
	r := autoRig(t, 0)
	fs := r.o.settings.(fixedSettings)
	fs.s.Events = []domain.DemandEvent{{Cluster: "c1", Pool: "general", Start: r.clock.Add(100 * time.Minute), End: r.clock.Add(4 * time.Hour),
		Extra: domain.Resources{CPUMillis: 9000, MemoryBytes: 10 * gib}}}
	r.o.settings = fs
	return r
}

func TestNodesAreHeldBeforeARiseAndLetGoWhenItIsCalledOff(t *testing.T) {
	r := rampRig(t)
	r.minutes(6)
	if len(r.nm.holds) != 1 || r.nm.holds[0] != time.Hour {
		t.Fatalf("holds %v, decisions %+v", r.nm.holds, r.h.decisions)
	}
	r.minutes(40) // renewed halfway, recorded once
	n := 0
	for _, d := range r.h.decisions {
		if d.Change != nil && d.Change.Method == domain.MethodHold {
			n++
		}
	}
	if len(r.nm.holds) != 2 || n != 1 {
		t.Errorf("%d holds, %d recorded", len(r.nm.holds), n)
	}
	fs := r.o.settings.(fixedSettings)
	fs.s.Events = nil
	r.o.settings = fs
	r.minutes(6)
	if r.nm.releases != 1 {
		t.Errorf("%d releases", r.nm.releases)
	}
	r.minutes(10)
	if r.nm.releases != 1 {
		t.Errorf("released %d times", r.nm.releases)
	}
}

func TestAFailedHoldIsntAskedForEveryStep(t *testing.T) {
	for name, err := range map[string]error{"refused": ports.ErrRefused, "unsupported": ports.ErrUnsupported, "down": errors.New("down")} {
		r := rampRig(t)
		r.nm.holdErr = err
		r.minutes(26)
		if len(r.nm.holds) != 1 {
			t.Errorf("%s: asked %d times in 26 minutes", name, len(r.nm.holds))
		}
	}
	r := rampRig(t)
	*r.paused = true
	r.minutes(10)
	if len(r.nm.holds) != 0 {
		t.Error("held while paused")
	}
}
