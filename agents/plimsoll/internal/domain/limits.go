package domain

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

// Limits are a cluster's or one pool's limits set on the Capacity page.
// They win over the settings resources from git; a nil field isn't set on
// the page, so git's value, or the default, stands.
type Limits struct {
	Cluster string `json:"cluster"`
	// Pool is empty for the cluster's own limits.
	Pool string `json:"pool,omitempty"`

	// A cluster's, as in Policy.
	MaxNodes        *int     `json:"max_nodes,omitempty"`
	MaxNodesPerHour *int     `json:"max_nodes_per_hour,omitempty"`
	MaxHourlyCost   *float64 `json:"max_hourly_cost,omitempty"`
	// A pool's, as in NodePoolProfile. A NodeHourlyCost of 0 sets no price
	// here, and so drops git's: nodes-manager's list price is used.
	MinNodes       *int     `json:"min_nodes,omitempty"`
	NodeHourlyCost *float64 `json:"node_hourly_cost,omitempty"`

	// Who set them last, and when.
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at"`
	Staff bool      `json:"staff"`
}

// Bounds for limits set on the page. Git can set more; the page is for
// everyday changes, by tenants too.
const (
	MaxPageNodes        = 1000
	MaxPageNodesPerHour = 100
	MaxPageHourlyCost   = 100000.0
	MaxPageNodeCost     = 1000.0
)

var poolName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)

// Empty: nothing is set.
func (l Limits) Empty() bool {
	return l.MaxNodes == nil && l.MaxNodesPerHour == nil && l.MaxHourlyCost == nil &&
		l.MinNodes == nil && l.NodeHourlyCost == nil
}

// Validate checks the limits as the CRDs are checked, within the page's
// bounds: a cluster's limits carry only cluster fields, a pool's only pool
// fields.
func (l Limits) Validate() error {
	if l.Cluster == "" {
		return errors.New("no cluster")
	}
	intIn := func(name string, v *int, lo, hi int) error {
		if v != nil && (*v < lo || *v > hi) {
			return fmt.Errorf("%s must be from %d to %d", name, lo, hi)
		}
		return nil
	}
	costIn := func(name string, v *float64, hi float64) error {
		if v != nil && (math.IsNaN(*v) || *v < 0 || *v > hi) {
			return fmt.Errorf("%s must be from 0 to %g", name, hi)
		}
		return nil
	}
	if l.Pool == "" {
		if l.MinNodes != nil || l.NodeHourlyCost != nil {
			return errors.New("min_nodes and node_hourly_cost are set per pool")
		}
		return errors.Join(intIn("max_nodes", l.MaxNodes, 0, MaxPageNodes),
			intIn("max_nodes_per_hour", l.MaxNodesPerHour, 1, MaxPageNodesPerHour),
			costIn("max_hourly_cost", l.MaxHourlyCost, MaxPageHourlyCost))
	}
	if !poolName.MatchString(l.Pool) {
		return errors.New("invalid pool name")
	}
	if l.MaxNodes != nil || l.MaxNodesPerHour != nil || l.MaxHourlyCost != nil {
		return errors.New("max_nodes, max_nodes_per_hour and max_hourly_cost are set per cluster")
	}
	return errors.Join(intIn("min_nodes", l.MinNodes, 0, MaxPageNodes),
		costIn("node_hourly_cost", l.NodeHourlyCost, MaxPageNodeCost))
}

// LimitChange is one change of the page's limits, kept for the history.
// Old is what was set before (all nil: nothing), New what is set after.
type LimitChange struct {
	ID      int64     `json:"id"`
	Cluster string    `json:"cluster"`
	Pool    string    `json:"pool,omitempty"`
	By      string    `json:"by,omitempty"`
	Staff   bool      `json:"staff"`
	At      time.Time `json:"at"`
	Old     Limits    `json:"old"`
	New     Limits    `json:"new"`
}

// PageLimits are the page's limits for the cluster, or for one of its
// pools; the zero value when none are set.
func (s Settings) PageLimits(cluster, pool string) Limits {
	for _, l := range s.Limits {
		if l.Cluster == cluster && l.Pool == pool {
			return l
		}
	}
	return Limits{Cluster: cluster, Pool: pool}
}

func (l Limits) applyPolicy(p Policy) Policy {
	if l.MaxNodes != nil {
		p.MaxNodes = *l.MaxNodes
	}
	if l.MaxNodesPerHour != nil {
		p.MaxNodesPerHour = *l.MaxNodesPerHour
	}
	if l.MaxHourlyCost != nil {
		p.MaxHourlyCost = *l.MaxHourlyCost
	}
	return p
}

func (l Limits) applyProfile(p NodePoolProfile) NodePoolProfile {
	if l.MinNodes != nil {
		p.MinNodes = *l.MinNodes
	}
	if l.NodeHourlyCost != nil {
		p.NodeHourlyCost = *l.NodeHourlyCost
	}
	return p
}
