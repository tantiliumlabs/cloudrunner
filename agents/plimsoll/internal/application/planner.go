// Package application runs Plimsoll's loops over its ports.
package application

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/forecast"
)

// Planning constants.
const (
	// defaultBootSeconds is assumed before a pool has launched any node.
	defaultBootSeconds = 180.0
	// rampWindow is how far ahead a forecast rise stops a shrink.
	rampWindow = 2 * time.Hour
	// onDemandIdleShare: a pool with no demand in at least this share of
	// its steps is used now and then, and scales to zero in between.
	onDemandIdleShare = 0.5
)

// PlanInput is what a plan for one pool is made from.
type PlanInput struct {
	Key  domain.PoolKey
	Now  time.Time
	Pool domain.Pool
	// Fresh and Complete describe the snapshot the pool came from.
	Fresh, Complete bool
	CPU, Memory     forecast.Forecast
	Headroom        domain.HeadroomPool
	Events          []domain.DemandEvent
	MaxNodes        int
	// MinNodes is the fewest nodes a shrink may leave (the pool's profile).
	MinNodes int
}

// LeadSteps is the lead time in 5-minute steps: the time a new node takes
// to be ready (p90 of the pool's own, or its profile's), plus a loop.
func LeadSteps(pool domain.Pool, profile domain.NodePoolProfile) (int, float64) {
	boot := profile.BootSeconds
	if boot <= 0 {
		boot = defaultBootSeconds
		if len(pool.BootSeconds) > 0 {
			s := slices.Clone(pool.BootSeconds)
			slices.Sort(s)
			boot = s[int(math.Ceil(0.9*float64(len(s))))-1]
		}
	}
	lead := boot + 60
	return max(1, int(math.Ceil(lead/domain.SampleStep.Seconds()))), boot
}

// MakePlan decides what Plimsoll would do to one pool. It is pure: the same
// input always gives the same plan.
//
// The pool should hold placeholder capacity equal to the forecast p90 at
// the lead time above today's demand, plus headroom of
// max(floor, p99 - p50 + burst). Compared with what the schedulable nodes
// offer, that says whether nodes are missing (expand), spare (shrink) or
// spare but needed again within two hours (hold).
//
// A pool that is mostly idle, and expected to be idle at the lead time, is
// the exception: its p99 is the size of its rare bursts, and holding that
// would keep a node running for nothing. It keeps only the floor and burst
// someone set. When a daily pattern says its demand is coming, the median
// forecast is above zero and it is planned like any other pool.
func MakePlan(in PlanInput) domain.Plan {
	p := domain.Plan{PoolKey: in.Key, At: in.Now, Action: domain.ActionNone,
		LeadSteps: in.CPU.Horizon, CurrentPlaceholders: in.Pool.Headroom}
	note := func(format string, a ...any) { p.Reasons = append(p.Reasons, fmt.Sprintf(format, a...)) }

	leadAt := in.Now.Add(time.Duration(p.LeadSteps) * domain.SampleStep)
	extraLead := eventExtra(in.Events, leadAt)
	extraPeak := domain.Resources{}
	for t := in.Now; !t.After(in.Now.Add(rampWindow)); t = t.Add(domain.SampleStep) {
		e := eventExtra(in.Events, t)
		extraPeak.CPUMillis = max(extraPeak.CPUMillis, e.CPUMillis)
		extraPeak.MemoryBytes = max(extraPeak.MemoryBytes, e.MemoryBytes)
	}
	if extraLead != (domain.Resources{}) {
		note("demand events add %s at the lead time", fmtRes(extraLead))
	}

	type side struct {
		f                                forecast.Forecast
		demand, supply, extra, extraPeak float64
		floor, burst, maxHeadroom        float64
		summary                          *domain.ForecastSummary
		headroom, need, peakNeed         float64
	}
	sides := []*side{
		{f: in.CPU, demand: float64(in.Pool.Demand.CPUMillis),
			supply: float64(in.Pool.Allocatable.CPUMillis - in.Pool.System.CPUMillis),
			extra:  float64(extraLead.CPUMillis), extraPeak: float64(extraPeak.CPUMillis),
			floor: float64(in.Headroom.Floor.CPUMillis), burst: float64(in.Headroom.Burst.CPUMillis),
			maxHeadroom: float64(in.Headroom.MaxHeadroom.CPUMillis), summary: &p.ForecastCPU},
		{f: in.Memory, demand: float64(in.Pool.Demand.MemoryBytes),
			supply: float64(in.Pool.Allocatable.MemoryBytes - in.Pool.System.MemoryBytes),
			extra:  float64(extraLead.MemoryBytes), extraPeak: float64(extraPeak.MemoryBytes),
			floor: float64(in.Headroom.Floor.MemoryBytes), burst: float64(in.Headroom.Burst.MemoryBytes),
			maxHeadroom: float64(in.Headroom.MaxHeadroom.MemoryBytes), summary: &p.ForecastMemory},
	}
	onDemand := usedOnDemand(in.CPU) && usedOnDemand(in.Memory)
	if onDemand {
		note("used now and then and expected to be idle: only the headroom set for it is held")
	}
	for _, s := range sides {
		if onDemand {
			s.f.P90, s.f.P99 = s.f.P50, s.f.P50
		}
		p50, p90, p99 := s.f.P50+s.extra, s.f.P90+s.extra, s.f.P99+s.extra
		peak := p90
		for i, v := range s.f.Ahead {
			if time.Duration(i+1)*domain.SampleStep > rampWindow {
				break
			}
			peak = math.Max(peak, v+(p90-p50)+s.extraPeak) // point path plus the p90 band
		}
		*s.summary = domain.ForecastSummary{Model: s.f.Model, AheadModel: s.f.AheadModel,
			P50: p50, P90: p90, P99: p99, Peak2h: peak, Healthy: s.f.Healthy}

		s.headroom = math.Max(s.floor, p99-p50+s.burst)
		if s.maxHeadroom > 0 {
			s.headroom = math.Max(s.floor, math.Min(s.headroom, s.maxHeadroom))
		}
		s.need = math.Max(p90, s.demand) + s.headroom
		s.peakNeed = math.Max(peak, s.demand) + s.headroom
	}
	cpu, mem := sides[0], sides[1]
	p.HeadroomTarget = domain.Resources{CPUMillis: ceil64(cpu.headroom), MemoryBytes: ceil64(mem.headroom)}
	p.Placeholders = domain.Resources{
		CPUMillis:   ceil64(math.Max(0, cpu.need-cpu.demand)),
		MemoryBytes: ceil64(math.Max(0, mem.need-mem.demand)),
	}

	p.Keep = domain.Resources{
		CPUMillis:   ceil64(math.Max(0, cpu.peakNeed-cpu.demand)),
		MemoryBytes: ceil64(math.Max(0, mem.peakNeed-mem.demand)),
	}

	// Data Plimsoll can't trust may add capacity but never remove it.
	if !in.Fresh {
		p.ExpandOnly = true
		note("the snapshot is stale: expand only")
	}
	if !in.Complete {
		p.ExpandOnly = true
		note("part of the cluster couldn't be read: expand only")
	}
	for _, s := range sides {
		if !s.f.Healthy {
			p.ExpandOnly = true
			note("the %s forecast isn't trusted yet (%s): expand only", s.summary.Model, s.f.Reason)
			break
		}
	}
	if in.Pool.Kind == "other" {
		note("nothing known owns these nodes, so the plan can only be advice")
	}

	if in.Pool.SchedulableNodes == 0 {
		if cpu.need > 0 || mem.need > 0 {
			p.Action, p.NodesDelta = domain.ActionExpand, 1
			note("the pool has no schedulable node and demand is forecast")
		}
		return capNodes(p, in)
	}
	n := float64(in.Pool.SchedulableNodes)
	perCPU := float64(in.Pool.Allocatable.CPUMillis-in.Pool.System.CPUMillis) / n
	perMem := float64(in.Pool.Allocatable.MemoryBytes-in.Pool.System.MemoryBytes) / n
	if perCPU <= 0 || perMem <= 0 {
		note("daemons take all of the nodes' capacity")
		return p
	}

	missing := math.Max(math.Ceil((cpu.need-cpu.supply)/perCPU), math.Ceil((mem.need-mem.supply)/perMem))
	if missing > 0 {
		p.Action, p.NodesDelta = domain.ActionExpand, int(missing)
		note("needs %s, the nodes offer %s: about %d more node(s)",
			fmtPair(cpu.need, mem.need), fmtPair(cpu.supply, mem.supply), p.NodesDelta)
		return capNodes(p, in)
	}

	// A node can go only if both CPU and memory can spare it.
	spare := math.Min(math.Floor((cpu.supply-cpu.need)/perCPU), math.Floor((mem.supply-mem.need)/perMem))
	if spare < 1 {
		note("capacity fits the forecast")
		return p
	}
	keepForPeak := math.Min(math.Floor((cpu.supply-cpu.peakNeed)/perCPU), math.Floor((mem.supply-mem.peakNeed)/perMem))
	freeable := math.Min(spare, math.Max(0, keepForPeak))
	floored := false
	if in.MinNodes > 0 && freeable >= 1 {
		if room := math.Max(0, float64(in.Pool.Nodes-in.MinNodes)); freeable > room {
			freeable, floored = room, true
		}
	}
	switch {
	case floored && freeable < 1:
		note("%d node(s) are spare, but the pool keeps at least %d", int(spare), in.MinNodes)
	case freeable < 1:
		p.Action = domain.ActionHold
		note("%d node(s) are spare now but needed again within 2 hours", int(spare))
	case p.ExpandOnly:
		note("%d node(s) are spare, but nothing is removed on data Plimsoll can't trust", int(freeable))
	default:
		p.Action, p.NodesDelta = domain.ActionShrink, -int(freeable)
		if floored {
			note("%d node(s) are spare; %d can go, as the pool keeps at least %d", int(spare), int(freeable), in.MinNodes)
		} else if freeable < spare {
			note("%d node(s) are spare; %d kept for a rise within 2 hours", int(spare), int(spare-freeable))
		} else {
			note("%d node(s) are spare", int(freeable))
		}
	}
	return p
}

// capNodes keeps an expansion within the cluster's MaxNodes.
func capNodes(p domain.Plan, in PlanInput) domain.Plan {
	if in.MaxNodes <= 0 || p.NodesDelta <= 0 {
		return p
	}
	if room := in.MaxNodes - in.Pool.Nodes - in.Pool.LaunchingNodes; p.NodesDelta > room {
		p.NodesDelta = max(0, room)
		p.Reasons = append(p.Reasons, fmt.Sprintf("limited to %d node(s) by maxNodes %d", p.NodesDelta, in.MaxNodes))
		if p.NodesDelta == 0 {
			p.Action = domain.ActionNone
		}
		// Placeholders past the limit would have the autoscaler buy past it.
		if lim, ok := placeholderLimit(in.Pool, perNode(in.Pool), p.NodesDelta); ok {
			p.Placeholders.CPUMillis = min(p.Placeholders.CPUMillis, lim.CPUMillis)
			p.Placeholders.MemoryBytes = min(p.Placeholders.MemoryBytes, lim.MemoryBytes)
		}
	}
	return p
}

// eventExtra is the extra demand events add at t. Plans look one lead time
// ahead, so an event's nodes are asked for that long before it starts.
func eventExtra(events []domain.DemandEvent, t time.Time) domain.Resources {
	var r domain.Resources
	for _, e := range events {
		if !t.Before(e.Start) && t.Before(e.End) {
			r.CPUMillis += e.Extra.CPUMillis
			r.MemoryBytes += e.Extra.MemoryBytes
		}
	}
	return r
}

func ceil64(v float64) int64 { return int64(math.Ceil(v)) }

func fmtPair(cpuMillis, memBytes float64) string {
	return fmt.Sprintf("%.1f CPU and %.1f GiB", cpuMillis/1000, memBytes/(1<<30))
}

func fmtRes(r domain.Resources) string {
	return fmtPair(float64(r.CPUMillis), float64(r.MemoryBytes))
}

// usedOnDemand: mostly idle, and expected to be idle at the lead time.
func usedOnDemand(f forecast.Forecast) bool {
	return f.IdleShare >= onDemandIdleShare && f.P50 <= 0
}
