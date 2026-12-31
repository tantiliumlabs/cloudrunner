package application

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

const (
	// holdFor is how long one hold lasts; it is renewed halfway while the
	// plan still says hold, and ends by itself when Plimsoll stops.
	holdFor = time.Hour
	// waitingFor: pods waiting longer than this wait for something other
	// than capacity, and don't stop a shrink.
	waitingFor = time.Hour
)

// waiting are the pods that could run on the pool and have been without
// room since then or later.
func waiting(s *domain.Snapshot, pool string, since time.Time) []domain.PendingPod {
	var out []domain.PendingPod
	for _, p := range s.Pending {
		if !p.Since.Before(since) && p.MayUse(pool) {
			out = append(out, p)
		}
	}
	return out
}

// shrinkState reads the pool's changes of the last day.
func (o *Observer) shrinkState(ctx context.Context, k domain.PoolKey, now time.Time) (domain.ShrinkState, error) {
	since := now.Add(-domain.ShrinkBlock)
	stored, err := o.history.Changes(ctx, k, since)
	if err != nil {
		return domain.ShrinkState{}, err
	}
	o.mu.Lock()
	var all []domain.Decision
	for _, d := range o.unsaved[k] {
		if !d.Plan.At.Before(since) {
			all = append(all, d)
		}
	}
	o.unsaved[k] = all
	all = append([]domain.Decision{}, all...)
	o.mu.Unlock()
	all = append(all, stored...)
	// Newest first; unsaved ones can be older than what was stored since.
	slices.SortStableFunc(all, func(a, b domain.Decision) int { return b.Plan.At.Compare(a.Plan.At) })
	return domain.ShrinkStateOf(all), nil
}

// verifyShrinks looks, every minute, for pods left without room after a
// pool's last shrink. If there are any, it puts the capacity back at once
// and the pool isn't shrunk again for a day.
func (o *Observer) verifyShrinks(ctx context.Context, clusters []domain.Cluster, snaps map[string]*domain.Snapshot, settings domain.Settings) {
	now := o.now()
	for _, c := range clusters {
		snap := snaps[c.ID]
		if snap == nil || !mayAct(settings, c) {
			continue
		}
		for _, pool := range snap.Pools {
			if len(waiting(snap, pool.Name, now.Add(-domain.VerifyFor))) == 0 {
				continue
			}
			k := domain.PoolKey{Cluster: c.ID, Pool: pool.Name}
			st, err := o.shrinkState(ctx, k, now)
			if err != nil {
				o.log.Warn("checking the last shrink failed", zap.String("pool", k.String()), zap.Error(err))
				continue
			}
			s := st.Unverified
			if s == nil || now.Sub(s.Plan.At) > domain.VerifyFor {
				continue
			}
			// Kubernetes keeps whole seconds.
			if pods := waiting(snap, pool.Name, s.Plan.At.Truncate(time.Second)); len(pods) > 0 {
				o.rollback(ctx, c, snap, pool, settings, *s, pods)
			}
		}
	}
}

// rollback undoes a shrink. It is an expansion like any other: the Guard
// judges it, so limits, freezes and the kill switch still hold.
func (o *Observer) rollback(ctx context.Context, c domain.Cluster, snap *domain.Snapshot, pool domain.Pool,
	settings domain.Settings, shrink domain.Decision, pods []domain.PendingPod) {
	k := shrink.Plan.PoolKey
	p := domain.Plan{PoolKey: k, At: o.now(), Action: domain.ActionExpand, NodesDelta: 1, ExpandOnly: true,
		CurrentPlaceholders: pool.Headroom, LeadSteps: shrink.Plan.LeadSteps,
		ForecastCPU: shrink.Plan.ForecastCPU, ForecastMemory: shrink.Plan.ForecastMemory,
		Reasons: []string{fmt.Sprintf("%d pod(s) found no room after the shrink at %s (first: %s/%s): putting it back, and no shrink for 24 hours",
			len(pods), shrink.Plan.At.UTC().Format(time.RFC3339), pods[0].Namespace, pods[0].Name)}}

	if shrink.Change.Method == domain.MethodRemoveNode {
		d, err := o.nm.Drain(ctx, shrink.Change.DrainID)
		// A drain that gave up put its node back to work: nothing is
		// missing. One still running, or cut off, has the node cordoned.
		// If it can't be read, assume the node went.
		if err == nil && (d.Status == domain.DrainFailed || d.Status == domain.DrainPartial) {
			return
		}
	} else if shrink.Change.Before != nil {
		p.Placeholders = shrink.Change.Before.Total()
		p.Keep = p.Placeholders
		p.NodesDelta = nodesFor(pool, perNode(pool), p.Placeholders)
	}
	p = capNodes(p, PlanInput{Pool: pool, MaxNodes: settings.PolicyFor(c.ID).MaxNodes})

	d, _ := o.decide(ctx, p, c, snap, pool, settings)
	if d.Change == nil {
		// Nothing more to add, but the pool still isn't shrunk for a day.
		d.Change = &domain.Change{Method: shrink.Change.Method}
	}
	d.Change.Rollback = true
	d.Verdict = "rollback: " + d.Verdict
	o.metrics.Rollback(k)
	o.log.Warn("shrink undone: pods found no room", zap.String("pool", k.String()), zap.Int("pods", len(pods)),
		zap.Bool("applied", d.Applied), zap.String("verdict", d.Verdict))
	if err := o.record(ctx, d); err != nil {
		o.log.Warn("recording a rollback", zap.String("pool", k.String()), zap.Error(err))
	}
}

// hold keeps a pool's nodes before a forecast rise, and lets them go when
// the rise is no longer expected. Only starts, ends and failures are
// recorded, not renewals.
func (o *Observer) hold(ctx context.Context, plan domain.Plan, kind string, v Verdict) {
	k, now := plan.PoolKey, o.now()
	o.mu.Lock()
	until := o.held[k]
	o.mu.Unlock()
	active := now.Before(until)
	c := domain.Change{}
	switch {
	case v.Hold && until.Sub(now) <= holdFor/2:
		c.Method = domain.MethodHold
	case v.Release && active:
		c.Method = domain.MethodRelease
	default:
		return
	}
	if paused, err := o.paused(ctx, k.Cluster); paused || err != nil {
		o.metrics.Change(k, c.Method, "paused")
		return // a hold already there ends by itself
	}

	ctx2, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d := domain.Decision{Plan: plan, Mode: v.Mode, Change: &c}
	var err error
	if c.Method == domain.MethodHold {
		var end time.Time
		end, err = o.nm.HoldPool(ctx2, k.Cluster, kind, k.Pool, holdFor, reasonFor(v.Mode, plan))
		if end.IsZero() {
			// Failed, not possible or not needed: ask again in half an hour.
			end = now.Add(holdFor)
		}
		until = end
		if err == nil {
			c.Until = &end
			d.Verdict = fmt.Sprintf("%s: keep the pool's nodes until %s", v.Mode, end.UTC().Format(time.RFC3339))
		}
	} else {
		err = o.nm.ReleasePool(ctx2, k.Cluster, kind, k.Pool)
		until = time.Time{}
		d.Verdict = fmt.Sprintf("%s: the rise is no longer expected, so nodes may go again", v.Mode)
	}
	o.mu.Lock()
	o.held[k] = until
	o.mu.Unlock()

	if err != nil {
		c.Error = err.Error()
		d.Verdict = fmt.Sprintf("%s: %s failed: %v", v.Mode, c.Method, err)
		o.metrics.Change(k, c.Method, "failed")
		if errors.Is(err, ports.ErrUnsupported) {
			return // the placeholders are kept, which is all that can be done
		}
		o.log.Warn("holding a pool's nodes failed", zap.String("pool", k.String()), zap.String("method", c.Method), zap.Error(err))
	} else {
		d.Applied = true
		o.metrics.Change(k, c.Method, "applied")
		if c.Method == domain.MethodHold && active {
			return // a renewal
		}
	}
	if _, err := o.history.SaveDecision(ctx, d); err != nil {
		o.log.Warn("recording a hold", zap.String("pool", k.String()), zap.Error(err))
	}
}
