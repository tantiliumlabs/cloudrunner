package application

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

// The Guard decides whether a plan may be carried out, and exactly what to
// ask of nodes-manager. It is deterministic and reads nothing itself:
// everything comes in GuardInput. Anything it can't be sure of denies the
// change (fails closed), and a denial is never an error: the decision
// records why.

const (
	// deadband: placeholders aren't resized for less than 5%, so a forecast
	// that wobbles doesn't rewrite them every step.
	deadband = 1.05
	// maxShrinkShare: one shrink takes at most this share of a pool's
	// nodes, and at least one node. The rest goes in later shrinks, with a
	// look at Pending pods in between.
	maxShrinkShare = 0.2
)

// GuardInput is everything the Guard looks at.
type GuardInput struct {
	Plan    domain.Plan
	Cluster domain.Cluster
	Caps    domain.Capabilities
	Pool    domain.Pool
	// ClusterPools are all of the cluster's pools in the same snapshot,
	// for the cost cap.
	ClusterPools []domain.Pool
	Settings     domain.Settings
	Now          time.Time
	// Current is the pool's placeholders now (nil: none). CurrentKnown is
	// false when they couldn't be read.
	Current      *domain.HeadroomSet
	CurrentKnown bool
	// AddedLastHour is the nodes applied decisions added to this pool in
	// the last hour. AddedKnown is false when that couldn't be read.
	AddedLastHour int
	AddedKnown    bool
	// Shrink is what recent changes say about shrinking the pool.
	// ShrinkKnown is false when they couldn't be read.
	Shrink      domain.ShrinkState
	ShrinkKnown bool
	// Waiting counts pods that could run on the pool and, for less than an
	// hour, haven't found room. Older ones wait for something else.
	Waiting int
	// Review is the pool's newest review (nil: none). ReviewKnown is false
	// when it couldn't be read.
	Review      *domain.Review
	ReviewKnown bool
}

// Verdict is the Guard's answer.
type Verdict struct {
	// Mode is the mode the plan was judged in.
	Mode domain.Mode
	// Change is what to ask of nodes-manager; nil: nothing.
	Change *domain.Change
	// Headroom is the placeholder size for MethodPlaceholders.
	Headroom domain.HeadroomChange
	// Hold: keep the pool's nodes, because demand is forecast to rise
	// within 2 hours. Release: a hold isn't needed any more.
	Hold, Release bool
	// AskReview: the shrink is allowed once a review approves it, and none
	// has been asked for.
	AskReview bool
	Reason    string
}

// Guard judges a plan.
func Guard(in GuardInput) Verdict {
	s, p := in.Settings, in.Plan
	mode, why := s.ModeFor(in.Cluster)
	auto := mode == domain.ModeAuto
	deny := func(m domain.Mode, format string, a ...any) Verdict {
		r := fmt.Sprintf(format, a...)
		if p.Action != domain.ActionNone {
			r += "; would " + describe(p)
		}
		return Verdict{Mode: m, Reason: r}
	}

	paused, isPaused := s.PausedFor(in.Cluster.ID)
	switch {
	case isPaused:
		return deny(domain.ModeObserve, "paused: %s", paused)
	case len(s.Invalid) > 0 && in.Cluster.TenantID != "":
		// Their names could be another tenant's.
		return deny(domain.ModeObserve, "observe: settings that don't parse stop every change")
	case len(s.Invalid) > 0:
		return deny(domain.ModeObserve, "observe: settings that don't parse stop every change (%s)", strings.Join(s.Invalid, "; "))
	case why != "":
		return deny(domain.ModeObserve, "observe: %s", why)
	case mode == domain.ModeObserve:
		return deny(domain.ModeObserve, "observe")
	}
	if w, ok := s.FrozenAt(in.Cluster.ID, in.Now); ok {
		r := "frozen until " + w.End.UTC().Format(time.RFC3339)
		if w.Reason != "" {
			r += " (" + w.Reason + ")"
		}
		return deny(mode, "%s", r)
	}

	method, missing := methodFor(in)
	if method == "" {
		return deny(mode, "can't change this pool: %s", missing)
	}
	if !in.AddedKnown {
		return deny(mode, "the nodes added in the last hour couldn't be read, so the hourly limit can't be checked")
	}
	limit := s.PolicyFor(in.Cluster.ID).MaxNodesPerHour
	if limit <= 0 {
		limit = domain.DefaultMaxNodesPerHour
	}
	room := max(0, limit-in.AddedLastHour)
	costN, costCapped, costWhy := costRoom(in)
	minNodes := s.ProfileFor(domain.PoolKey{Cluster: in.Cluster.ID, Pool: in.Pool.Name}).MinNodes

	v := Verdict{Mode: mode}
	switch method {
	case domain.MethodGroupSize:
		if auto && p.Action == domain.ActionShrink && !p.ExpandOnly {
			if in.Pool.Nodes+in.Pool.LaunchingNodes-1 < minNodes {
				v.Reason = fmt.Sprintf("%s: the pool keeps at least %d node(s); would %s", mode, minNodes, describe(p))
				return v
			}
			why, ask := noShrink(in)
			if v.AskReview = ask; why != "" {
				v.Reason = fmt.Sprintf("%s: %s; would %s", mode, why, describe(p))
				return v
			}
			v.Change = &domain.Change{Method: domain.MethodRemoveNode, Shrink: true, NodesRemoved: 1,
				Desired: max(0, in.Pool.Nodes+in.Pool.LaunchingNodes-1)}
			v.Reason = fmt.Sprintf("%s: drain and remove one node of %s", mode, in.Pool.Name)
			return v
		}
		if p.Action != domain.ActionExpand || p.NodesDelta <= 0 {
			v.Reason = string(mode) + ": nothing to add"
			if !auto && (p.Action == domain.ActionShrink || p.Action == domain.ActionHold) {
				v.Reason += "; " + string(mode) + " never removes capacity (would " + describe(p) + ")"
			}
			return v
		}
		if costWhy != "" {
			return deny(mode, "%s", costWhy)
		}
		add := min(p.NodesDelta, room)
		byCost := costCapped && costN < add
		if byCost {
			add = costN
		}
		switch {
		case add == 0 && byCost:
			return deny(mode, "the cost cap of %s an hour is reached", fmtCost(s.PolicyFor(in.Cluster.ID).MaxHourlyCost))
		case add == 0:
			return deny(mode, "the hourly limit of %d node(s) is used up", limit)
		}
		desired := in.Pool.Nodes + in.Pool.LaunchingNodes + add
		v.Change = &domain.Change{Method: method, Desired: desired, NodesAdded: add}
		v.Reason = fmt.Sprintf("%s: raise node group %s to %d node(s)", mode, in.Pool.Name, desired)
		switch {
		case add < p.NodesDelta && byCost:
			v.Reason += fmt.Sprintf(" (%d of %d: the cost cap is %s an hour)", add, p.NodesDelta, fmtCost(s.PolicyFor(in.Cluster.ID).MaxHourlyCost))
		case add < p.NodesDelta:
			v.Reason += fmt.Sprintf(" (%d of %d: the hourly limit is %d)", add, p.NodesDelta, limit)
		}
		return v
	}

	// Placeholders.
	v.Hold = auto && p.Action == domain.ActionHold
	v.Release = auto && p.Action == domain.ActionShrink
	if !in.CurrentKnown {
		return deny(mode, "the pool's placeholders couldn't be read")
	}
	var cur domain.Resources
	if in.Current != nil {
		cur = in.Current.Total()
	}
	per := perNode(in.Pool)
	want := p.Placeholders
	// An empty pool has no nodes to spare, but may hold placeholders that
	// still ask for one.
	mayLower := auto && !p.ExpandOnly &&
		(p.Action == domain.ActionShrink || p.Action == domain.ActionNone && in.Pool.SchedulableNodes == 0)
	var notLowered string
	if mayLower {
		want = p.Keep
		removable := -1 // no floor
		if minNodes > 0 {
			// Nodes already spare can go whatever Plimsoll does.
			removable = max(0, in.Pool.Nodes-minNodes-spareNodes(in.Pool, per, cur))
		}
		if removable == 0 {
			if target := shrinkStep(in.Pool, per, cur, want, -1); lowers(cur, target) {
				notLowered = fmt.Sprintf("the pool keeps at least %d node(s)", minNodes)
			}
		} else if target := shrinkStep(in.Pool, per, cur, want, removable); lowers(cur, target) {
			if notLowered, v.AskReview = noShrink(in); notLowered == "" {
				h := domain.SizePlaceholders(target, per)
				v.Headroom = h
				v.Change = &domain.Change{Method: method, Before: in.Current, After: &h, Shrink: true,
					NodesRemoved: max(0, spareNodes(in.Pool, per, h.Total())-spareNodes(in.Pool, per, cur))}
				v.Reason = fmt.Sprintf("%s: placeholders %s -> %s, about %d node(s) fewer", mode, fmtRes(cur), fmtRes(h.Total()), v.Change.NodesRemoved)
				if target != want {
					v.Reason += fmt.Sprintf("; one step towards %s", fmtRes(want))
				}
				return v
			}
		}
	}
	planned := want
	// Within the hourly limit and the cost cap: the free space now, plus
	// room for extra nodes.
	extra, limitedBy := room, fmt.Sprintf("the hourly limit of %d node(s)", limit)
	switch {
	case costWhy != "":
		extra, limitedBy = 0, "the nodes there are, as "+costWhy
	case costCapped && costN < extra:
		extra, limitedBy = costN, fmt.Sprintf("the cost cap of %s an hour", fmtCost(s.PolicyFor(in.Cluster.ID).MaxHourlyCost))
	}
	if limitTotal, ok := placeholderLimit(in.Pool, per, extra); ok {
		want = minRes(want, limitTotal)
	} else if extra == 0 {
		want = domain.Resources{}
	} else if w := minRes(want, domain.DefaultPlaceholder); w != want {
		// An empty pool has no node to measure, so nothing says how many
		// nodes placeholders would buy. One placeholder buys one node;
		// later steps size against it.
		want, limitedBy = w, "one node at a time while the pool is empty"
	}
	capped := want != planned
	// From here on only more is asked for, never less.
	want = domain.Resources{CPUMillis: max(want.CPUMillis, cur.CPUMillis), MemoryBytes: max(want.MemoryBytes, cur.MemoryBytes)}
	if !raises(cur, want) {
		v.Reason = fmt.Sprintf("%s: placeholders hold %s, enough for %s", mode, fmtRes(cur), fmtRes(planned))
		switch {
		case notLowered != "":
			v.Reason += "; not lowered: " + notLowered
		case !auto && (planned.CPUMillis < cur.CPUMillis || planned.MemoryBytes < cur.MemoryBytes):
			v.Reason += "; " + string(mode) + " never lowers them"
		}
		if capped && extra == 0 {
			v.Reason += "; held back by " + limitedBy
		}
		return v
	}
	h := domain.SizePlaceholders(want, per)
	if capped && h.Replicas > 0 {
		// At the limit, round each pod down: rounding up could buy one
		// node past it.
		// Never below what is held, though.
		r := int64(h.Replicas)
		h.PodCPUMillis = max(want.CPUMillis/r, (cur.CPUMillis+r-1)/r, 1)
		h.PodMemoryBytes = max(want.MemoryBytes/r, (cur.MemoryBytes+r-1)/r, 1<<20)
	}
	h.OnlyRaise = true
	added := nodesFor(in.Pool, per, h.Total()) - nodesFor(in.Pool, per, cur)
	if per == (domain.Resources{}) {
		added = max(p.NodesDelta, 0)
	}
	v.Headroom = h
	v.Change = &domain.Change{Method: method, Before: in.Current, After: &h, NodesAdded: max(0, added)}
	v.Reason = fmt.Sprintf("%s: placeholders %s -> %s (%d x %s)", mode, fmtRes(cur), fmtRes(h.Total()),
		h.Replicas, fmtRes(domain.Resources{CPUMillis: h.PodCPUMillis, MemoryBytes: h.PodMemoryBytes}))
	if added > 0 {
		v.Reason += fmt.Sprintf(", about %d more node(s)", added)
	}
	if capped {
		v.Reason += "; held to " + limitedBy
	}
	return v
}

// noShrink is why the pool can't be shrunk now; "" when it can. ask is true
// when all that's missing is a review nobody has asked for.
func noShrink(in GuardInput) (why string, ask bool) {
	if why := tooSoon(in); why != "" {
		return why, false
	}
	if !domain.NeedsReview(in.Plan, in.Pool.Nodes) {
		return "", false
	}
	n := -in.Plan.NodesDelta
	big := fmt.Sprintf("removing %d of %d node(s) needs a review", n, in.Pool.Nodes)
	if !in.ReviewKnown {
		return big + ", and reviews couldn't be read", false
	}
	r := in.Review
	if r == nil || r.Status(in.Now) == domain.ReviewExpired {
		return big, true
	}
	switch r.Status(in.Now) {
	case domain.ReviewWaiting:
		return big + ", which is waiting for an answer", false
	case domain.ReviewRejected:
		a, who := r.Answer(), "the reviewing agent"
		if r.Person != nil {
			who = "a person"
		}
		return fmt.Sprintf("%s, and %s said no until %s: %s", big, who, r.ExpiresAt.UTC().Format(time.RFC3339), a.Reason), false
	}
	if n > r.Nodes {
		return fmt.Sprintf("%s: %d were approved", big, r.Nodes), !in.Now.Before(r.CreatedAt.Add(domain.ReviewAgain))
	}
	return "", false
}

// tooSoon is why nothing may be removed from the pool yet, whatever the plan.
func tooSoon(in GuardInput) string {
	s := in.Shrink
	last := s.LastTry
	if s.LastAdded.After(last) {
		last = s.LastAdded
	}
	at := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	switch {
	case !in.ShrinkKnown:
		return "the pool's recent changes couldn't be read"
	case in.Now.Before(s.BlockedUntil):
		return "no shrink until " + at(s.BlockedUntil) + ": the last one left pods without room"
	case in.Now.Before(last.Add(domain.ShrinkEvery)):
		return "no shrink until " + at(last.Add(domain.ShrinkEvery)) + ": the pool has just changed"
	case in.Waiting > 0:
		return "pods that could run here are waiting for room"
	}
	return ""
}

// shrinkStep is how far one shrink may lower placeholders towards want:
// a share of the pool's nodes, and at most removable nodes (-1: no limit).
func shrinkStep(p domain.Pool, per, cur, want domain.Resources, removable int) domain.Resources {
	if per == (domain.Resources{}) {
		return want
	}
	n := max(1, int64(maxShrinkShare*float64(p.Nodes)))
	if removable >= 0 {
		n = min(n, int64(removable))
	}
	return domain.Resources{CPUMillis: max(want.CPUMillis, cur.CPUMillis-n*per.CPUMillis),
		MemoryBytes: max(want.MemoryBytes, cur.MemoryBytes-n*per.MemoryBytes)}
}

// spareNodes is how many whole nodes the pool doesn't need while it holds
// placeholders.
func spareNodes(p domain.Pool, per, placeholders domain.Resources) int {
	if per == (domain.Resources{}) {
		return 0
	}
	cpu := (p.Allocatable.CPUMillis - p.System.CPUMillis - p.Demand.CPUMillis - placeholders.CPUMillis) / per.CPUMillis
	mem := (p.Allocatable.MemoryBytes - p.System.MemoryBytes - p.Demand.MemoryBytes - placeholders.MemoryBytes) / per.MemoryBytes
	return int(max(0, min(cpu, mem)))
}

// lowers: want is enough less than cur to be worth a change.
func lowers(cur, want domain.Resources) bool {
	return float64(want.CPUMillis)*deadband < float64(cur.CPUMillis) ||
		float64(want.MemoryBytes)*deadband < float64(cur.MemoryBytes)
}

// methodFor is how the pool's capacity can be changed, or why it can't.
func methodFor(in GuardInput) (string, string) {
	switch in.Pool.Kind {
	case "karpenter":
		if in.Caps.Karpenter {
			return domain.MethodPlaceholders, ""
		}
		return "", "Karpenter isn't running on the cluster"
	case "nodegroup":
		// In a pool its autoscaler doesn't manage, placeholders would wait
		// forever and buy nothing.
		switch {
		case in.Caps.ClusterAutoscaler && (in.Pool.Autoscaled == nil || *in.Pool.Autoscaled):
			return domain.MethodPlaceholders, ""
		case in.Caps.NodeGroups && in.Cluster.TenantID == "":
			return domain.MethodGroupSize, ""
		case in.Cluster.TenantID != "":
			return "", "no autoscaler manages it, and a tenant's node groups are in the tenant's cloud account"
		}
		return "", "no autoscaler manages it and the cloud's node groups can't be changed"
	}
	return "", "nothing known owns these nodes"
}

// perNode is one node's capacity for pods; zero when the pool has none.
func perNode(p domain.Pool) domain.Resources {
	if p.SchedulableNodes <= 0 {
		return domain.Resources{}
	}
	n := int64(p.SchedulableNodes)
	r := domain.Resources{CPUMillis: (p.Allocatable.CPUMillis - p.System.CPUMillis) / n,
		MemoryBytes: (p.Allocatable.MemoryBytes - p.System.MemoryBytes) / n}
	if r.CPUMillis <= 0 || r.MemoryBytes <= 0 {
		return domain.Resources{}
	}
	return r
}

// placeholderLimit is the most placeholders can hold while buying at most
// extra nodes.
func placeholderLimit(p domain.Pool, per domain.Resources, extra int) (domain.Resources, bool) {
	if per == (domain.Resources{}) {
		return domain.Resources{}, false
	}
	supply := domain.Resources{CPUMillis: p.Allocatable.CPUMillis - p.System.CPUMillis, MemoryBytes: p.Allocatable.MemoryBytes - p.System.MemoryBytes}
	return domain.Resources{
		CPUMillis:   max(0, supply.CPUMillis+int64(extra)*per.CPUMillis-p.Demand.CPUMillis),
		MemoryBytes: max(0, supply.MemoryBytes+int64(extra)*per.MemoryBytes-p.Demand.MemoryBytes),
	}, true
}

// nodesFor is how many nodes beyond today's the pool needs for placeholders.
func nodesFor(p domain.Pool, per, placeholders domain.Resources) int {
	if per == (domain.Resources{}) {
		return 0
	}
	supply := domain.Resources{CPUMillis: p.Allocatable.CPUMillis - p.System.CPUMillis, MemoryBytes: p.Allocatable.MemoryBytes - p.System.MemoryBytes}
	cpu := math.Ceil(float64(p.Demand.CPUMillis+placeholders.CPUMillis-supply.CPUMillis) / float64(per.CPUMillis))
	mem := math.Ceil(float64(p.Demand.MemoryBytes+placeholders.MemoryBytes-supply.MemoryBytes) / float64(per.MemoryBytes))
	return int(math.Max(0, math.Max(cpu, mem)))
}

// raises: want is enough more than cur to be worth a change.
func raises(cur, want domain.Resources) bool {
	if cur == (domain.Resources{}) {
		return want.CPUMillis > 0 || want.MemoryBytes > 0
	}
	return float64(want.CPUMillis) > float64(cur.CPUMillis)*deadband ||
		float64(want.MemoryBytes) > float64(cur.MemoryBytes)*deadband
}

// costRoom is how many more of this pool's nodes the cluster's cost cap
// leaves room for. capped is false when there is no cap. why says why the
// cap can't be checked; then nothing may be added.
func costRoom(in GuardInput) (n int, capped bool, why string) {
	s := in.Settings
	limit := s.PolicyFor(in.Cluster.ID).MaxHourlyCost
	if limit <= 0 {
		return 0, false, ""
	}
	pp := s.PriceOf(in.Cluster.ID, in.Pool)
	price := pp.Node
	if price <= 0 {
		why := fmt.Sprintf("the cluster has a cost cap, and pool %s has no price to check it with", in.Pool.Name)
		if pp.Missing != "" {
			why += " (" + pp.Missing + ")"
		}
		return 0, true, why + "; set nodeHourlyCost to fix it"
	}
	if len(in.ClusterPools) == 0 {
		return 0, true, "the cluster's pools aren't known, so the cost cap can't be checked"
	}
	cost, missing := s.HourlyCost(in.Cluster.ID, in.ClusterPools)
	if missing != "" {
		return 0, true, fmt.Sprintf("the cluster has a cost cap, and pool %s has nodes without a price; set nodeHourlyCost to fix it", missing)
	}
	return max(0, int(math.Floor((limit-cost)/price+1e-9))), true, ""
}

func minRes(a, b domain.Resources) domain.Resources {
	a.CPUMillis, a.MemoryBytes = min(a.CPUMillis, b.CPUMillis), min(a.MemoryBytes, b.MemoryBytes)
	return a
}

func fmtCost(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
