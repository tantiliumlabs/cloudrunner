package domain

import "time"

// Action is what a plan would do to a pool.
type Action string

const (
	ActionExpand Action = "expand"
	ActionShrink Action = "shrink"
	// ActionHold keeps capacity, for example before a forecast ramp.
	ActionHold Action = "hold"
	ActionNone Action = "none"
)

// Plan is what Plimsoll would do to one pool, and why.
type Plan struct {
	PoolKey
	At time.Time `json:"at"`
	// Placeholders is the placeholder capacity the pool should hold: the
	// forecast p90 at the lead time above today's demand, plus headroom.
	// The node engine then buys or frees nodes to fit it.
	Placeholders Resources `json:"placeholders"`
	// Keep is what placeholders may be lowered to: Placeholders, or more
	// when demand is forecast to rise within 2 hours.
	Keep Resources `json:"keep"`
	// HeadroomTarget is the spare capacity part of Placeholders.
	HeadroomTarget Resources `json:"headroom_target"`
	// CurrentPlaceholders is what placeholder pods hold now.
	CurrentPlaceholders Resources `json:"current_placeholders"`
	// NodesDelta estimates the nodes the plan adds (+) or frees (-).
	NodesDelta int    `json:"nodes_delta"`
	Action     Action `json:"action"`
	// LeadSteps is the lead time in 5-minute steps.
	LeadSteps int `json:"lead_steps"`
	// ForecastCPU and ForecastMemory are the lead-time forecasts.
	ForecastCPU    ForecastSummary `json:"forecast_cpu"`
	ForecastMemory ForecastSummary `json:"forecast_memory"`
	// ExpandOnly is set when data is stale, incomplete or the forecast
	// unhealthy: then capacity may only be added.
	ExpandOnly bool     `json:"expand_only"`
	Reasons    []string `json:"reasons"`
}

// ForecastSummary is a forecast's figures at the lead time.
type ForecastSummary struct {
	Model      string  `json:"model"`
	AheadModel string  `json:"ahead_model"`
	P50        float64 `json:"p50"`
	P90        float64 `json:"p90"`
	P99        float64 `json:"p99"`
	// Peak2h is the highest point forecast over the next 2 hours.
	Peak2h  float64 `json:"peak_2h"`
	Healthy bool    `json:"healthy"`
}

// Decision is a recorded plan with what was done about it.
type Decision struct {
	ID   int64 `json:"id"`
	Plan Plan  `json:"plan"`
	// Mode is the mode the plan was judged in.
	Mode Mode `json:"mode"`
	// Applied is true when the plan was carried out. Never in Observe.
	Applied bool `json:"applied"`
	// Verdict says why it was or wasn't.
	Verdict string `json:"verdict"`
	// Change is what was asked of nodes-manager; nil when nothing was.
	Change *Change `json:"change,omitempty"`
	// ExplainRun is the agent run asked to explain it.
	ExplainRun string `json:"explain_run,omitempty"`
	// Price is the pool's price the Guard used; nil for decisions made
	// before prices were recorded.
	Price *PoolPrice `json:"price,omitempty"`
}

// Methods of changing a pool's capacity.
const (
	// MethodPlaceholders sizes placeholder pods; the pool's autoscaler
	// buys or frees the nodes.
	MethodPlaceholders = "placeholders"
	// MethodGroupSize sets a node group's size, where no autoscaler runs.
	MethodGroupSize = "group_size"
	// MethodRemoveNode drains one node of a group and removes it, where no
	// autoscaler runs.
	MethodRemoveNode = "remove_node"
	// MethodHold stops the pool's autoscaler removing nodes for a while;
	// MethodRelease ends that early.
	MethodHold    = "hold"
	MethodRelease = "release"
)

// Change is one write to nodes-manager and its result.
type Change struct {
	Method string `json:"method"`
	// Placeholders: the sizes before and after.
	Before *HeadroomSet    `json:"before,omitempty"`
	After  *HeadroomChange `json:"after,omitempty"`
	// GroupSize: the desired size asked for.
	Desired int `json:"desired,omitempty"`
	// NodesAdded estimates the nodes the change buys; the hourly limit
	// counts it.
	NodesAdded int `json:"nodes_added"`
	// Shrink marks a change that takes capacity away; NodesRemoved
	// estimates how much. DrainID follows MethodRemoveNode's drain.
	Shrink       bool   `json:"shrink,omitempty"`
	NodesRemoved int    `json:"nodes_removed,omitempty"`
	DrainID      string `json:"drain_id,omitempty"`
	// Rollback marks capacity put back because pods couldn't be placed
	// after a shrink. The pool isn't shrunk again for ShrinkBlock.
	Rollback bool `json:"rollback,omitempty"`
	// Until is when a hold ends by itself.
	Until *time.Time `json:"until,omitempty"`
	Error string     `json:"error,omitempty"`
}
