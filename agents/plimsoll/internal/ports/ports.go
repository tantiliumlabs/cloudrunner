// Package ports are the interfaces Plimsoll's application depends on.
package ports

import (
	"context"
	"errors"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
)

// ErrRefused: nodes-manager refused a change as it stood, for example a
// raise-only change that would have lowered capacity after a race.
var ErrRefused = errors.New("nodes-manager refused the change")

// ErrUnsupported: nodes-manager can't do this on that cluster.
var ErrUnsupported = errors.New("nodes-manager doesn't support this on the cluster")

// NodesManager is Plimsoll's only way to see and change clusters.
type NodesManager interface {
	Clusters(ctx context.Context) ([]domain.Cluster, error)
	Snapshot(ctx context.Context, cluster string) (*domain.Snapshot, error)

	// Headroom lists a cluster's placeholder sets.
	Headroom(ctx context.Context, cluster string) ([]domain.HeadroomSet, error)
	// SetHeadroom sizes one pool's placeholders. Repeating it is safe.
	SetHeadroom(ctx context.Context, cluster, kind, pool string, c domain.HeadroomChange) (*domain.HeadroomSet, error)
	// RaiseNodeGroup raises a node group's desired size; it never lowers.
	RaiseNodeGroup(ctx context.Context, cluster, group string, desired int, reason string) error

	// HoldPool stops the pool's autoscaler removing nodes for d and says
	// when that ends (zero: nothing removes nodes there). Nodes-manager
	// ends the hold by itself, so it can't outlive Plimsoll.
	HoldPool(ctx context.Context, cluster, kind, pool string, d time.Duration, reason string) (time.Time, error)
	// ReleasePool ends a hold early.
	ReleasePool(ctx context.Context, cluster, kind, pool string) error
	// RemoveNode starts draining and removing a group's least used node.
	RemoveNode(ctx context.Context, cluster, group, reason string) (*domain.Drain, error)
	// Drain is how a removal is going.
	Drain(ctx context.Context, id string) (*domain.Drain, error)
}

// History keeps 5-minute samples, forecasts and decisions.
type History interface {
	// SaveSample stores one step and sets the actual demand on the
	// forecasts made for it.
	SaveSample(ctx context.Context, k domain.PoolKey, s domain.Sample) error
	// Samples returns the steps from since on, missing steps included as
	// empty samples, oldest first.
	Samples(ctx context.Context, k domain.PoolKey, since, until time.Time) ([]domain.Sample, error)
	Pools(ctx context.Context) ([]domain.PoolKey, error)

	SaveForecast(ctx context.Context, f domain.ForecastRecord) error
	Forecasts(ctx context.Context, k domain.PoolKey, since time.Time) ([]domain.ForecastRecord, error)
	Coverage(ctx context.Context, k domain.PoolKey, since time.Time) ([]domain.Coverage, error)

	SaveDecision(ctx context.Context, d domain.Decision) (int64, error)
	Decisions(ctx context.Context, cluster string, limit int) ([]domain.Decision, error)
	// NodesAddedSince sums the nodes applied decisions added to a pool.
	NodesAddedSince(ctx context.Context, k domain.PoolKey, since time.Time) (int, error)

	// Changes are the pool's decisions since then that asked for something,
	// newest first.
	Changes(ctx context.Context, k domain.PoolKey, since time.Time) ([]domain.Decision, error)

	// PoolPrices are the last full prices seen, per pool; SavePoolPrice
	// replaces one.
	PoolPrices(ctx context.Context) (map[domain.PoolKey]domain.SeenPrice, error)
	SavePoolPrice(ctx context.Context, k domain.PoolKey, p domain.SeenPrice) error

	// Prune deletes what is older than before.
	Prune(ctx context.Context, before time.Time) error
}

// SettingsSource reads the capacity.kubeopera.io resources.
type SettingsSource interface {
	Settings(ctx context.Context) (domain.Settings, error)
	// Paused reads only the kill switch and the cluster's pause, fresh,
	// just before a change.
	Paused(ctx context.Context, cluster string) (bool, error)
}

// ErrNotFound: there is no such record.
var ErrNotFound = errors.New("not found")

// ErrReviewClosed: the review has expired and can't be decided any more.
var ErrReviewClosed = errors.New("the review has expired")

// Reviews keeps the reviews of big shrinks.
type Reviews interface {
	SaveReview(ctx context.Context, r domain.Review) (int64, error)
	Review(ctx context.Context, id int64) (*domain.Review, error)
	// LatestReview is the pool's newest review; nil when it has none.
	LatestReview(ctx context.Context, k domain.PoolKey) (*domain.Review, error)
	// UnansweredReviews are open and still wait for the agent.
	UnansweredReviews(ctx context.Context, now time.Time) ([]domain.Review, error)
	// SetReviewRun, SetReviewAgent and SetReviewPerson record the agent's
	// run, its opinion (or why there is none), and a person's decision.
	SetReviewRun(ctx context.Context, id int64, run string) error
	SetReviewAgent(ctx context.Context, id int64, o *domain.Opinion, failure string) error
	// SetReviewPerson fails with ErrReviewClosed once the review expired.
	// The decision stands for ReviewFor from when it was made.
	SetReviewPerson(ctx context.Context, id int64, o domain.Opinion) (*domain.Review, error)
	// Reviews are the newest, for one cluster or ("") all.
	Reviews(ctx context.Context, cluster string, limit int) ([]domain.Review, error)
}

// Pauses keeps who paused which cluster.
type Pauses interface {
	Pauses(ctx context.Context) ([]domain.Pause, error)
	SetPause(ctx context.Context, p domain.Pause) error
	EndPause(ctx context.Context, cluster string) error
}

// Limits keeps the limits set on the Capacity page, and their history.
type Limits interface {
	Limits(ctx context.Context) ([]domain.Limits, error)
	// SetLimits replaces what the page sets for the cluster, or one of its
	// pools, and records the change; empty limits remove them. It returns
	// what was set before.
	SetLimits(ctx context.Context, l domain.Limits) (domain.Limits, error)
	// LimitChanges are the cluster's changes, newest first.
	LimitChanges(ctx context.Context, cluster string, limit int) ([]domain.LimitChange, error)
}

// Explanations links decisions to the runs that explain them.
type Explanations interface {
	Decision(ctx context.Context, id int64) (*domain.Decision, error)
	SetExplainRun(ctx context.Context, id int64, run string) error
}

// AgentAnswer is a run's answer. Text is only complete once Done.
type AgentAnswer struct {
	Done   bool
	Failed bool
	Text   string
	Model  string
}

// Reviewer asks the capacity-reviewer agent. It can only answer: it has no
// way to change anything.
type Reviewer interface {
	// Ask starts a run and returns its ID.
	Ask(ctx context.Context, cluster string, only bool, prompt string) (string, error)
	Answer(ctx context.Context, run string) (AgentAnswer, error)
}

// Leader says whether this replica runs the loops.
type Leader interface {
	Leading() bool
}
