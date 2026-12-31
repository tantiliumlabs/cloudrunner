package domain

import (
	"fmt"
	"time"
)

// Settings come from the capacity.kubeopera.io resources on the management
// cluster: one CapacityAgentConfig, and per cluster or pool the rest.

// Mode is how far Plimsoll may act on a cluster.
type Mode string

const (
	// ModeObserve forecasts and records what it would do. It writes nothing.
	ModeObserve Mode = "Observe"
	// ModeExpandOnly adds capacity but never removes it.
	ModeExpandOnly Mode = "ExpandOnly"
	// ModeAuto adds and removes capacity.
	ModeAuto Mode = "Auto"
)

// Rank orders modes from Observe (0) to Auto (2); unknown modes are Observe.
func (m Mode) Rank() int {
	switch m {
	case ModeExpandOnly:
		return 1
	case ModeAuto:
		return 2
	}
	return 0
}

// Window is a span of time, such as a change freeze.
type Window struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason,omitempty"`
}

// Covers says whether t falls in the window.
func (w Window) Covers(t time.Time) bool { return !t.Before(w.Start) && t.Before(w.End) }

// DefaultMaxNodesPerHour bounds the nodes Plimsoll adds to one pool in an
// hour when the policy sets no limit.
const DefaultMaxNodesPerHour = 10

// AgentConfig is the CapacityAgentConfig: settings for every cluster.
type AgentConfig struct {
	// Paused stops every action at once (the kill switch).
	Paused      bool `json:"paused"`
	DefaultMode Mode `json:"default_mode"`
	// ExcludeClusters are never read.
	ExcludeClusters []string `json:"exclude_clusters,omitempty"`
	// Freeze windows stop every change while they last.
	Freeze []Window `json:"freeze,omitempty"`
}

// Policy is a CapacityPolicy: one cluster's mode and limits.
type Policy struct {
	Cluster string `json:"cluster"`
	Mode    Mode   `json:"mode"`
	// TenantOptIn records that the cluster's tenant agreed to more than
	// Observe. Without it a tenant's cluster stays in Observe.
	TenantOptIn bool `json:"tenant_opt_in"`
	// MaxNodes caps the nodes Plimsoll would add up to, per pool; 0 = none.
	MaxNodes int `json:"max_nodes,omitempty"`
	// MaxNodesPerHour bounds the nodes added to one pool in an hour;
	// 0 = DefaultMaxNodesPerHour.
	MaxNodesPerHour int `json:"max_nodes_per_hour,omitempty"`
	// MaxHourlyCost caps what the cluster's nodes may cost an hour once
	// Plimsoll has added to them, in USD; 0 = none. Prices come from
	// nodes-manager or a pool's NodeHourlyCost (see PriceOf). It limits only what Plimsoll asks for: an
	// autoscaler still buys nodes for real pods.
	MaxHourlyCost float64 `json:"max_hourly_cost,omitempty"`
	// Freeze windows stop changes on this cluster while they last.
	Freeze []Window `json:"freeze,omitempty"`
}

// HeadroomPool sets one pool's spare capacity: headroom is
// max(floor, p99 - p50 + burst).
type HeadroomPool struct {
	Cluster     string    `json:"cluster"`
	Pool        string    `json:"pool"`
	Floor       Resources `json:"floor"`
	Burst       Resources `json:"burst"`
	MaxHeadroom Resources `json:"max_headroom"`
}

// NodePoolProfile describes a pool where the snapshot can't.
type NodePoolProfile struct {
	Cluster string `json:"cluster"`
	Pool    string `json:"pool"`
	// BootSeconds overrides the measured time to a Ready node.
	BootSeconds float64 `json:"boot_seconds,omitempty"`
	// MinNodes: Plimsoll never shrinks the pool below this many nodes.
	MinNodes int `json:"min_nodes,omitempty"`
	// NodeHourlyCost is what one of the pool's nodes costs an hour, in
	// USD. It overrides nodes-manager's list price; 0 = use that price.
	NodeHourlyCost float64 `json:"node_hourly_cost,omitempty"`
}

// DemandEvent is demand known in advance, such as a launch or a batch.
type DemandEvent struct {
	Name    string    `json:"name"`
	Cluster string    `json:"cluster"`
	Pool    string    `json:"pool"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Extra   Resources `json:"extra"`
}

// Settings are all of them at one moment.
type Settings struct {
	Agent     AgentConfig       `json:"agent"`
	Policies  []Policy          `json:"policies"`
	Headroom  []HeadroomPool    `json:"headroom"`
	Profiles  []NodePoolProfile `json:"profiles"`
	Events    []DemandEvent     `json:"events"`
	ReadAt    time.Time         `json:"read_at"`
	Available bool              `json:"available"` // false: the resources couldn't be read
	// Invalid names the resources that didn't parse. While any do,
	// nothing is changed anywhere: a broken policy could be the one
	// that says Observe.
	Invalid []string `json:"invalid,omitempty"`
	// Pauses are the clusters people paused (see Pause).
	Pauses []Pause `json:"pauses,omitempty"`
	// Limits are those set on the Capacity page. PolicyFor and ProfileFor
	// put them over the resources' values; Policies and Profiles stay as
	// git has them.
	Limits []Limits `json:"limits,omitempty"`
}

// PausedFor says whether changes on the cluster are paused, and why.
func (s Settings) PausedFor(cluster string) (string, bool) {
	if s.Agent.Paused {
		return "Plimsoll is switched off", true
	}
	for _, p := range s.Pauses {
		if p.Cluster != cluster && p.Cluster != AllClusters {
			continue
		}
		// Not by whom: a tenant reads this, and it may have been staff.
		if p.Reason != "" {
			return p.Reason, true
		}
		return "someone paused it", true
	}
	return "", false
}

// PolicyFor is the cluster's policy (zero when none).
func (s Settings) PolicyFor(cluster string) Policy {
	return s.PageLimits(cluster, "").applyPolicy(s.GitPolicy(cluster))
}

// GitPolicy is the cluster's CapacityPolicy as git has it.
func (s Settings) GitPolicy(cluster string) Policy {
	for _, p := range s.Policies {
		if p.Cluster == cluster {
			return p
		}
	}
	return Policy{Cluster: cluster}
}

// FrozenAt names the freeze window covering cluster at t, if any.
func (s Settings) FrozenAt(cluster string, t time.Time) (Window, bool) {
	for _, w := range append(append([]Window{}, s.Agent.Freeze...), s.PolicyFor(cluster).Freeze...) {
		if w.Covers(t) {
			return w, true
		}
	}
	return Window{}, false
}

// DefaultSettings are used before any resource is read: Observe everywhere.
func DefaultSettings() Settings {
	return Settings{Agent: AgentConfig{DefaultMode: ModeObserve}}
}

// Excluded says whether a cluster is never read.
func (s Settings) Excluded(cluster string) bool {
	for _, c := range s.Agent.ExcludeClusters {
		if c == cluster {
			return true
		}
	}
	return false
}

// ModeFor is the mode a cluster asks for, before what is built is applied.
func (s Settings) ModeFor(c Cluster) (Mode, string) {
	mode := s.Agent.DefaultMode
	if mode == "" {
		mode = ModeObserve
	}
	for _, p := range s.Policies {
		if p.Cluster != c.ID {
			continue
		}
		if p.Mode != "" {
			mode = p.Mode
		}
		if c.TenantID != "" && mode != ModeObserve && !p.TenantOptIn {
			return ModeObserve, "a tenant's cluster stays in Observe until the tenant opts in"
		}
		return mode, ""
	}
	if c.TenantID != "" && mode != ModeObserve {
		return ModeObserve, "a tenant's cluster stays in Observe until the tenant opts in"
	}
	return mode, ""
}

// HeadroomFor is the pool's headroom settings (zero when none).
func (s Settings) HeadroomFor(k PoolKey) HeadroomPool {
	for _, h := range s.Headroom {
		if h.Cluster == k.Cluster && h.Pool == k.Pool {
			return h
		}
	}
	return HeadroomPool{Cluster: k.Cluster, Pool: k.Pool}
}

// ProfileFor is the pool's profile (zero when none).
func (s Settings) ProfileFor(k PoolKey) NodePoolProfile {
	return s.PageLimits(k.Cluster, k.Pool).applyProfile(s.GitProfile(k))
}

// GitProfile is the pool's NodePoolProfile as git has it.
func (s Settings) GitProfile(k PoolKey) NodePoolProfile {
	for _, p := range s.Profiles {
		if p.Cluster == k.Cluster && p.Pool == k.Pool {
			return p
		}
	}
	return NodePoolProfile{Cluster: k.Cluster, Pool: k.Pool}
}

// EventsFor are the pool's events.
func (s Settings) EventsFor(k PoolKey) []DemandEvent {
	var out []DemandEvent
	for _, e := range s.Events {
		if e.Cluster == k.Cluster && e.Pool == k.Pool {
			out = append(out, e)
		}
	}
	return out
}

// PoolPrice is what Plimsoll takes a pool's nodes to cost an hour.
type PoolPrice struct {
	Pool string `json:"pool"`
	// Node is one more node; 0 = unknown.
	Node float64 `json:"node_hourly_cost"`
	// Total is the pool now, nodes still launching included.
	Total float64 `json:"hourly_cost"`
	// Source is "capacity page" or "git" for a typed price, else
	// the price lists nodes-manager used, "last seen: ..." for an empty pool.
	Source string `json:"source,omitempty"`
	// Missing says why a pool with nodes has no price.
	Missing string `json:"missing,omitempty"`
}

// PriceOf prices a pool: a typed price first, then nodes-manager's when it
// priced every node, then, for an empty pool, the last price seen.
// Anything else is unknown, and a cost cap fails closed on it.
func (s Settings) PriceOf(cluster string, p Pool) PoolPrice {
	out := PoolPrice{Pool: p.Name}
	n := float64(p.Nodes + p.LaunchingNodes)
	typed := s.ProfileFor(PoolKey{Cluster: cluster, Pool: p.Name}).NodeHourlyCost
	switch {
	case typed > 0:
		out.Node, out.Total, out.Source = typed, typed*n, "git"
		if pl := s.PageLimits(cluster, p.Name).NodeHourlyCost; pl != nil && *pl > 0 {
			out.Source = "capacity page"
		}
	case p.FullyPriced():
		// Launching nodes aren't nodes yet: count them at the dearest price.
		out.Node, out.Source = p.NodeHourlyCost, p.PriceSource
		out.Total = p.HourlyCost + float64(p.LaunchingNodes)*p.NodeHourlyCost
	case p.Nodes == 0 && p.LastPrice != nil && p.LastPrice.NodeHourlyCost > 0:
		out.Node, out.Total = p.LastPrice.NodeHourlyCost, p.LastPrice.NodeHourlyCost*n
		out.Source = "last seen: " + p.LastPrice.Source
	case p.Nodes > 0:
		out.Missing = fmt.Sprintf("%d of its %d nodes priced", min(p.PricedNodes, p.Nodes), p.Nodes)
		if p.PriceMissing != "" {
			out.Missing += ": " + p.PriceMissing
		}
	case n > 0:
		out.Missing = "no price for the nodes it is launching"
	}
	return out
}

// HourlyCost is what the cluster's pools cost an hour now, counting nodes
// still launching. missing names a pool with nodes but no price, and why:
// the cost is unknown then.
func (s Settings) HourlyCost(cluster string, pools []Pool) (cost float64, missing string) {
	for _, p := range pools {
		pp := s.PriceOf(cluster, p)
		if pp.Missing != "" {
			return 0, p.Name + " (" + pp.Missing + ")"
		}
		cost += pp.Total
	}
	return cost, ""
}
