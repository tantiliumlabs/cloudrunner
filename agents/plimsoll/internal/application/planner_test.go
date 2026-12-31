package application

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/forecast"
)

const gib = int64(1) << 30

var now = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// A pool of 4 nodes of 4 CPU / 16 GiB, daemons taking 0.25 CPU / 1 GiB each.
func pool4() domain.Pool {
	return domain.Pool{Name: "general", Kind: "karpenter", Nodes: 4, SchedulableNodes: 4,
		Allocatable: domain.Resources{CPUMillis: 16000, MemoryBytes: 64 * gib},
		System:      domain.Resources{CPUMillis: 1000, MemoryBytes: 4 * gib},
		Demand:      domain.Resources{CPUMillis: 8000, MemoryBytes: 30 * gib}}
}

// flat is a trusted forecast: p50 = v, bands spread around it.
func flat(p50, p90, p99 float64) forecast.Forecast {
	ahead := make([]float64, 24)
	for i := range ahead {
		ahead[i] = p50
	}
	return forecast.Forecast{Model: "holt", AheadModel: "holt", Horizon: 1, P50: p50, P90: p90, P99: p99, Ahead: ahead, Healthy: true}
}

func input() PlanInput {
	return PlanInput{Key: domain.PoolKey{Cluster: "c1", Pool: "general"}, Now: now, Pool: pool4(),
		Fresh: true, Complete: true,
		CPU:    flat(8000, 8500, 9000),
		Memory: flat(float64(30*gib), float64(31*gib), float64(32*gib))}
}

func TestPlaceholdersAreForecastAboveDemandPlusHeadroom(t *testing.T) {
	in := input()
	in.Headroom = domain.HeadroomPool{Floor: domain.Resources{CPUMillis: 2000, MemoryBytes: 1 * gib}}
	p := MakePlan(in)
	// CPU: headroom max(2000, 9000-8000) = 2000; placeholders 8500-8000+2000.
	// Memory: headroom max(1, 32-30) = 2 GiB; placeholders 31-30+2 = 3 GiB.
	if p.HeadroomTarget.CPUMillis != 2000 || p.Placeholders.CPUMillis != 2500 ||
		p.HeadroomTarget.MemoryBytes != 2*gib || p.Placeholders.MemoryBytes != 3*gib {
		t.Errorf("headroom %+v placeholders %+v", p.HeadroomTarget, p.Placeholders)
	}
	// Needs 10.5 CPU / 33 GiB of 15 CPU / 60 GiB: one node of 3.75 CPU spare.
	if p.Action != domain.ActionShrink || p.NodesDelta != -1 {
		t.Errorf("%s %d: %v", p.Action, p.NodesDelta, p.Reasons)
	}
}

func TestExpandWhenTheForecastOutgrowsTheNodes(t *testing.T) {
	in := input()
	in.CPU = flat(14000, 16000, 17000) // needs 16 + 3 = 19 CPU of 15
	p := MakePlan(in)
	if p.Action != domain.ActionExpand || p.NodesDelta != 2 {
		t.Errorf("%s %d: %v", p.Action, p.NodesDelta, p.Reasons)
	}
	in.MaxNodes = 5
	if p := MakePlan(in); p.NodesDelta != 1 || !hasReason(p, "maxNodes") {
		t.Errorf("maxNodes: %d %v", p.NodesDelta, p.Reasons)
	}
	// Placeholders are held to what one more node fits, or the autoscaler
	// would buy past maxNodes: 15 + 3.75 - 8 demand.
	if p := MakePlan(in); p.Placeholders.CPUMillis > 10750 {
		t.Errorf("placeholders %dm past maxNodes", p.Placeholders.CPUMillis)
	}
	in.MaxNodes = 4
	if p := MakePlan(in); p.Action != domain.ActionNone {
		t.Errorf("at maxNodes: %s", p.Action)
	}
}

func TestHoldBeforeARamp(t *testing.T) {
	in := input()
	in.CPU = flat(4000, 4200, 4500) // quiet now...
	for i := 12; i < 24; i++ {
		in.CPU.Ahead[i] = 13000 // ...busy in an hour
	}
	p := MakePlan(in)
	if p.Action != domain.ActionHold || p.ForecastCPU.Peak2h < 13000 {
		t.Errorf("%s peak %.0f: %v", p.Action, p.ForecastCPU.Peak2h, p.Reasons)
	}
}

func TestARampBeyondTwoHoursDoesNotHold(t *testing.T) {
	in := input()
	in.CPU = flat(4000, 4200, 4500)
	in.CPU.Ahead = append(in.CPU.Ahead, make([]float64, 12)...)
	for i := 24; i < 36; i++ {
		in.CPU.Ahead[i] = 13000 // three hours out
	}
	if p := MakePlan(in); p.Action != domain.ActionShrink {
		t.Errorf("%s: %v", p.Action, p.Reasons)
	}
}

func TestUntrustedDataNeverShrinks(t *testing.T) {
	for name, change := range map[string]func(*PlanInput){
		"stale":      func(in *PlanInput) { in.Fresh = false },
		"incomplete": func(in *PlanInput) { in.Complete = false },
		"unhealthy":  func(in *PlanInput) { in.Memory.Healthy = false; in.Memory.Reason = "less than a day of history" },
	} {
		in := input()
		in.CPU = flat(2000, 2100, 2200) // lots spare
		change(&in)
		p := MakePlan(in)
		if p.Action == domain.ActionShrink || !p.ExpandOnly {
			t.Errorf("%s: %s, expand only %t", name, p.Action, p.ExpandOnly)
		}
		// ...but it may still expand.
		in.CPU = flat(14000, 16000, 17000)
		if p := MakePlan(in); p.Action != domain.ActionExpand {
			t.Errorf("%s: %s, want expand", name, p.Action)
		}
	}
}

func TestDemandEventIsPlannedAhead(t *testing.T) {
	in := input()
	in.Events = []domain.DemandEvent{{Name: "launch", Start: now.Add(5 * time.Minute), End: now.Add(time.Hour),
		Extra: domain.Resources{CPUMillis: 6000, MemoryBytes: 8 * gib}}}
	p := MakePlan(in)
	if p.Action != domain.ActionExpand || p.ForecastCPU.P90 != 14500 {
		t.Errorf("%s p90 %.0f: %v", p.Action, p.ForecastCPU.P90, p.Reasons)
	}
}

func TestMemoryCanStopAShrinkCPUWouldAllow(t *testing.T) {
	in := input()
	in.CPU = flat(2000, 2100, 2200)
	in.Memory = flat(float64(50*gib), float64(52*gib), float64(54*gib)) // 56 of 60 GiB
	if p := MakePlan(in); p.Action == domain.ActionShrink {
		t.Errorf("%s %d: %v", p.Action, p.NodesDelta, p.Reasons)
	}
}

func TestEmptyPool(t *testing.T) {
	in := input()
	in.Pool = domain.Pool{Name: "spike", Kind: "karpenter"}
	in.CPU, in.Memory = flat(0, 0, 0), flat(0, 0, 0)
	if p := MakePlan(in); p.Action != domain.ActionNone {
		t.Errorf("idle empty pool: %s", p.Action)
	}
	in.Headroom.Floor = domain.Resources{CPUMillis: 1000}
	if p := MakePlan(in); p.Action != domain.ActionExpand || p.NodesDelta != 1 {
		t.Errorf("empty pool with a floor: %s %d", p.Action, p.NodesDelta)
	}
}

func TestMaxHeadroomCapsButNeverBelowFloor(t *testing.T) {
	in := input()
	in.CPU = flat(8000, 9000, 14000) // p99-p50 = 6000
	in.Headroom = domain.HeadroomPool{Floor: domain.Resources{CPUMillis: 1000}, MaxHeadroom: domain.Resources{CPUMillis: 3000}}
	if p := MakePlan(in); p.HeadroomTarget.CPUMillis != 3000 {
		t.Errorf("headroom %d", p.HeadroomTarget.CPUMillis)
	}
}

func TestLeadSteps(t *testing.T) {
	if s, boot := LeadSteps(domain.Pool{}, domain.NodePoolProfile{}); s != 1 || boot != 180 {
		t.Errorf("default: %d %v", s, boot)
	}
	p := domain.Pool{BootSeconds: []float64{60, 70, 80, 90, 100, 110, 120, 130, 140, 600}}
	if s, boot := LeadSteps(p, domain.NodePoolProfile{}); boot != 140 || s != 1 {
		t.Errorf("p90 of measured: %d %v", s, boot)
	}
	if s, _ := LeadSteps(p, domain.NodePoolProfile{BootSeconds: 900}); s != 4 {
		t.Errorf("profile override: %d", s)
	}
}

func hasReason(p domain.Plan, sub string) bool {
	return slices.ContainsFunc(p.Reasons, func(r string) bool { return strings.Contains(r, sub) })
}

// The dev builds pool, 14-16 Dec 2026: demand in 12 of 177 steps. Holding
// its p99 would have kept a build node running all day.
func buildsForecasts() (forecast.Forecast, forecast.Forecast) {
	cpu, mem := make([]float64, 177), make([]float64, 177)
	for i, v := range map[int]float64{11: 1520, 12: 3000, 13: 1600, 14: 1500, 107: 1500, 108: 1500, 109: 100,
		132: 4500, 133: 4500, 134: 1530, 136: 4500, 137: 100} {
		cpu[i], mem[i] = v, v*float64(gib)/400
	}
	o := forecast.Options{Horizon: 1, Ahead: aheadSteps}
	return forecast.Predict(cpu, o), forecast.Predict(mem, o)
}

func TestAPoolUsedNowAndThenIsNotKeptWarm(t *testing.T) {
	in := input()
	in.CPU, in.Memory = buildsForecasts()
	if in.CPU.P99 < 1000 {
		t.Fatalf("p99 %v: the bursts should show in it", in.CPU.P99)
	}
	in.Pool = domain.Pool{Name: "builds", Kind: "karpenter"}
	if p := MakePlan(in); p.Action != domain.ActionNone || p.NodesDelta != 0 || p.Placeholders != (domain.Resources{}) {
		t.Errorf("idle: %s %d %+v %v", p.Action, p.NodesDelta, p.Placeholders, p.Reasons)
	}

	// While a build runs, no second node is added beside it.
	in.Pool.Nodes, in.Pool.SchedulableNodes = 1, 1
	in.Pool.Allocatable = domain.Resources{CPUMillis: 8000, MemoryBytes: 32 * gib}
	in.Pool.Demand = domain.Resources{CPUMillis: 4500, MemoryBytes: 12 * gib}
	if p := MakePlan(in); p.Action == domain.ActionExpand || p.Placeholders != (domain.Resources{}) {
		t.Errorf("building: %s %+v", p.Action, p.Placeholders)
	}

	// Spare capacity someone asked for, and announced demand, still count.
	in.Pool = domain.Pool{Name: "builds", Kind: "karpenter"}
	in.Headroom.Floor = domain.Resources{CPUMillis: 2000, MemoryBytes: 4 * gib}
	if p := MakePlan(in); p.Action != domain.ActionExpand || p.Placeholders != in.Headroom.Floor {
		t.Errorf("floor: %s %+v", p.Action, p.Placeholders)
	}
	in.Headroom = domain.HeadroomPool{}
	in.Events = []domain.DemandEvent{{Start: now, End: now.Add(time.Hour), Extra: domain.Resources{CPUMillis: 3000, MemoryBytes: gib}}}
	if p := MakePlan(in); p.Action != domain.ActionExpand || p.Placeholders.CPUMillis != 3000 {
		t.Errorf("event: %s %+v", p.Action, p.Placeholders)
	}
}

func TestAMostlyIdlePoolIsStillReadyForAForecastRise(t *testing.T) {
	in := input()
	in.Pool = domain.Pool{Name: "office", Kind: "karpenter"}
	in.CPU, in.Memory = flat(3000, 3500, 4000), flat(float64(gib), float64(gib), float64(gib))
	in.CPU.IdleShare, in.Memory.IdleShare = 0.6, 0.6
	if p := MakePlan(in); p.Action != domain.ActionExpand || p.Placeholders.CPUMillis != 4500 {
		t.Errorf("%s %+v: p90 3500 plus headroom 1000 was expected", p.Action, p.Placeholders)
	}
}

func TestABusyPoolKeepsItsHeadroomWhenTheForecastTouchesZero(t *testing.T) {
	in := input()
	in.CPU = flat(0, 8500, 9000) // a steep fall, not an idle pool
	if p := MakePlan(in); p.HeadroomTarget.CPUMillis != 9000 {
		t.Errorf("headroom %+v", p.HeadroomTarget)
	}
}
