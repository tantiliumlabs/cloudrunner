package domain

import "time"

const (
	// ReviewShare: a plan that removes more than this share of a pool's
	// nodes needs a review first.
	ReviewShare = 0.2
	// ReviewFor is how long a review, and the answer to it, stands.
	ReviewFor = 4 * time.Hour
	// ReviewTimeout is how long the reviewing agent has. No answer is a no.
	ReviewTimeout = 10 * time.Minute
	// ReviewAgain: a plan that outgrew an approval is reviewed again, at
	// most this often.
	ReviewAgain = 30 * time.Minute
)

// Opinion is one answer to a review.
type Opinion struct {
	Approve bool      `json:"approve"`
	Reason  string    `json:"reason,omitempty"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// Review asks whether a big shrink may go ahead. An agent gives its opinion;
// a person's decision always counts over it.
type Review struct {
	ID int64 `json:"id"`
	PoolKey
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	// Nodes is how many of PoolNodes the plan removes.
	Nodes     int  `json:"nodes"`
	PoolNodes int  `json:"pool_nodes"`
	Plan      Plan `json:"plan"`
	// RunID is the agent's run in agent-runtime. AgentError says why it
	// gave no opinion.
	RunID      string   `json:"run_id,omitempty"`
	Agent      *Opinion `json:"agent,omitempty"`
	AgentError string   `json:"agent_error,omitempty"`
	Person     *Opinion `json:"person,omitempty"`
}

// ReviewStatus is where a review stands.
type ReviewStatus string

const (
	ReviewWaiting  ReviewStatus = "waiting"
	ReviewApproved ReviewStatus = "approved"
	ReviewRejected ReviewStatus = "rejected"
	ReviewExpired  ReviewStatus = "expired"
)

// Answer is the opinion that counts; nil while there is none.
func (r *Review) Answer() *Opinion {
	if r.Person != nil {
		return r.Person
	}
	return r.Agent
}

// Status is where the review stands at t.
func (r *Review) Status(t time.Time) ReviewStatus {
	a := r.Answer()
	switch {
	case !t.Before(r.ExpiresAt):
		return ReviewExpired
	case a == nil:
		return ReviewWaiting
	case a.Approve:
		return ReviewApproved
	}
	return ReviewRejected
}

// NeedsReview says whether a plan removes enough of the pool to be reviewed.
func NeedsReview(p Plan, poolNodes int) bool {
	return p.Action == ActionShrink && float64(-p.NodesDelta) > ReviewShare*float64(poolNodes)
}

// AllClusters is the Cluster of a Pause that covers every cluster.
const AllClusters = "*"

// Pause stops every change on a cluster until someone ends it. It is kept in
// the database, not in the settings resources: those belong to GitOps, which
// would undo it.
type Pause struct {
	Cluster string    `json:"cluster"`
	Reason  string    `json:"reason"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
	// Staff: a super admin paused it, so a tenant can't end it.
	Staff bool `json:"staff"`
}
