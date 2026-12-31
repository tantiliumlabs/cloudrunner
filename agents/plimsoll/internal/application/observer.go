package application

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/forecast"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// Loop timing.
const (
	// SnapshotInterval is how often every cluster is read.
	SnapshotInterval = time.Minute
	// staleAfter: an older snapshot can't be trusted to remove capacity.
	staleAfter = 3 * time.Minute
	// historyWindow is what a forecast is fitted on: four weeks, enough for
	// a weekly season to be learned and backtested.
	historyWindow = 28 * 24 * time.Hour
	// Retention of history, forecasts and decisions.
	Retention = 90 * 24 * time.Hour
	// aheadSteps covers the 2-hour ramp check.
	aheadSteps = int(rampWindow / domain.SampleStep)
	// decisionEvery: an unchanged plan is recorded at most this often.
	decisionEvery     = time.Hour
	parallelSnapshots = 4
	snapshotTimeout   = 30 * time.Second
)

// Metrics is what the observer reports. Implemented by the Prometheus
// adapter; a no-op is fine in tests.
type Metrics interface {
	Snapshot(cluster string, ok, complete bool, at time.Time)
	Plan(p domain.Plan, mode domain.Mode)
	Coverage(k domain.PoolKey, c domain.Coverage)
	Leading(bool)
	// Change counts a write to nodes-manager: result is applied, failed
	// or paused (stopped by the kill switch just before it).
	Change(k domain.PoolKey, method, result string)
	// Rollback counts a shrink undone because pods couldn't be placed.
	Rollback(k domain.PoolKey)
	// Review counts a review: asked, approved or rejected (by the agent),
	// or no_answer.
	Review(k domain.PoolKey, outcome string)
}

// Observer reads every cluster each minute, keeps 5-minute history, and
// every 5 minutes forecasts each pool, plans, and has the Guard judge the
// plan. Where a cluster's mode allows it, the change goes to nodes-manager;
// everywhere else the decision records what would have been done. In Auto it
// also removes capacity, keeps nodes before a forecast rise, and every
// minute checks that the last shrink left no pod without room (shrink.go).
type Observer struct {
	nm       ports.NodesManager
	history  ports.History
	settings ports.SettingsSource
	leader   ports.Leader
	reviews  ports.Reviews
	reviewer ports.Reviewer // nil: only people review
	metrics  Metrics
	log      *zap.Logger
	now      func() time.Time

	mu       sync.Mutex
	cur      domain.Settings
	snaps    map[string]*domain.Snapshot // latest good snapshot per cluster
	clusters map[string]domain.Cluster
	buckets  map[domain.PoolKey]*domain.Sample
	bucketAt time.Time
	last     map[domain.PoolKey]domain.Decision // last recorded decision per pool
	pruned   time.Time

	// held is until when each pool's nodes are held, as far as this
	// replica knows. Holds end by themselves, so losing it is harmless.
	held map[domain.PoolKey]time.Time
	// unsaved are changes made but not stored, so the limits that count
	// on them still hold while the database is away.
	unsaved map[domain.PoolKey][]domain.Decision
	// prices are the last full price seen per pool, for when it is empty.
	prices       map[domain.PoolKey]domain.SeenPrice
	pricesLoaded bool
}

// NewObserver wires the observer.
func NewObserver(nm ports.NodesManager, h ports.History, s ports.SettingsSource, l ports.Leader,
	r ports.Reviews, reviewer ports.Reviewer, m Metrics, log *zap.Logger) *Observer {
	return &Observer{reviews: r, reviewer: reviewer, nm: nm, history: h, settings: s, leader: l, metrics: m, log: log, now: time.Now,
		cur: domain.DefaultSettings(), snaps: map[string]*domain.Snapshot{}, clusters: map[string]domain.Cluster{},
		buckets: map[domain.PoolKey]*domain.Sample{}, last: map[domain.PoolKey]domain.Decision{},
		held: map[domain.PoolKey]time.Time{}, unsaved: map[domain.PoolKey][]domain.Decision{},
		prices: map[domain.PoolKey]domain.SeenPrice{}}
}

// Run loops until ctx ends.
func (o *Observer) Run(ctx context.Context) {
	t := time.NewTicker(SnapshotInterval)
	defer t.Stop()
	for {
		o.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick is one pass: read settings and clusters, take snapshots, and when a
// 5-minute step has closed, store it and plan.
func (o *Observer) Tick(ctx context.Context) {
	leading := o.leader.Leading()
	o.metrics.Leading(leading)
	if !leading {
		// A replica that lost the lead drops its partial step: the new
		// leader starts its own.
		o.mu.Lock()
		o.buckets, o.bucketAt = map[domain.PoolKey]*domain.Sample{}, time.Time{}
		o.mu.Unlock()
		// Another leader may store newer prices meanwhile.
		o.pricesLoaded = false
		return
	}
	now := o.now()

	// Unreadable settings keep the last ones (ReadAt unset); partly bad ones
	// are used without the bad objects.
	s, err := o.settings.Settings(ctx)
	if err != nil {
		o.log.Warn("reading settings", zap.Bool("keeping_last", s.ReadAt.IsZero()), zap.Error(err))
	}
	if !s.ReadAt.IsZero() {
		o.mu.Lock()
		o.cur = s
		o.mu.Unlock()
	}
	settings := o.Settings()

	list, err := o.nm.Clusters(ctx)
	if err != nil {
		o.log.Warn("listing clusters from nodes-manager", zap.Error(err))
	}
	var clusters []domain.Cluster
	for _, c := range list {
		if !settings.Excluded(c.ID) {
			clusters = append(clusters, c)
		}
	}

	snaps := o.snapshotAll(ctx, clusters)
	o.notePrices(ctx, snaps)

	step := now.Truncate(domain.SampleStep)
	o.mu.Lock()
	closing := o.bucketAt
	var closed map[domain.PoolKey]*domain.Sample
	if !o.bucketAt.IsZero() && step.After(o.bucketAt) {
		closed = o.buckets
		o.buckets = map[domain.PoolKey]*domain.Sample{}
	}
	o.bucketAt = step
	for _, c := range clusters {
		o.clusters[c.ID] = c
		s := snaps[c.ID]
		if s == nil {
			continue
		}
		o.snaps[c.ID] = s
		var pendCPU, pendMem int64
		for _, p := range s.Pending {
			pendCPU += p.Request.CPUMillis
			pendMem += p.Request.MemoryBytes
		}
		for _, p := range s.Pools {
			k := domain.PoolKey{Cluster: c.ID, Pool: p.Name}
			b := o.buckets[k]
			if b == nil {
				e := domain.EmptySample(step)
				b = &e
				o.buckets[k] = b
			}
			b.Observe(p, pendCPU, pendMem)
		}
	}
	o.mu.Unlock()

	o.verifyShrinks(ctx, clusters, snaps, settings)
	o.followReviews(ctx)
	if closed != nil {
		o.closeStep(ctx, closing, closed, settings)
	}
	if now.Sub(o.pruned) > 24*time.Hour {
		if err := o.history.Prune(ctx, now.Add(-Retention)); err != nil {
			o.log.Warn("pruning history", zap.Error(err))
		} else {
			o.pruned = now
		}
	}
}

func (o *Observer) snapshotAll(ctx context.Context, clusters []domain.Cluster) map[string]*domain.Snapshot {
	out := map[string]*domain.Snapshot{}
	var mu sync.Mutex
	sem := make(chan struct{}, parallelSnapshots)
	var wg sync.WaitGroup
	for _, c := range clusters {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			cctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
			defer cancel()
			s, err := o.nm.Snapshot(cctx, c.ID)
			if err != nil {
				o.log.Warn("snapshot failed", zap.String("cluster", c.ID), zap.Error(err))
				o.metrics.Snapshot(c.ID, false, false, time.Time{})
				return
			}
			o.metrics.Snapshot(c.ID, true, s.Complete, s.TakenAt)
			mu.Lock()
			out[c.ID] = s
			mu.Unlock()
		})
	}
	wg.Wait()
	return out
}

// closeStep stores a finished 5-minute step, then plans each pool in it.
func (o *Observer) closeStep(ctx context.Context, at time.Time, samples map[domain.PoolKey]*domain.Sample, settings domain.Settings) {
	for k, s := range samples {
		if err := o.history.SaveSample(ctx, k, *s); err != nil {
			o.log.Warn("saving a sample", zap.String("cluster", k.Cluster), zap.String("pool", k.Pool), zap.Error(err))
			continue
		}
		if err := o.planPool(ctx, k, at, settings); err != nil {
			o.log.Warn("planning", zap.String("cluster", k.Cluster), zap.String("pool", k.Pool), zap.Error(err))
		}
	}
}

func (o *Observer) planPool(ctx context.Context, k domain.PoolKey, step time.Time, settings domain.Settings) error {
	now := o.now()
	o.mu.Lock()
	snap, cluster := o.snaps[k.Cluster], o.clusters[k.Cluster]
	o.mu.Unlock()
	if snap == nil {
		return nil
	}
	pool, ok := snap.Pool(k.Pool)
	if !ok {
		return nil
	}

	// Up to and including the step that just closed.
	history, err := o.history.Samples(ctx, k, step.Add(-historyWindow), step.Add(domain.SampleStep))
	if err != nil {
		return fmt.Errorf("reading history: %w", err)
	}
	lead, _ := LeadSteps(pool, settings.ProfileFor(k))
	fc := map[domain.Resource]forecast.Forecast{}
	for _, r := range domain.Forecasted {
		values := make([]float64, len(history))
		for i, s := range history {
			values[i] = s.Demand(r)
		}
		f := forecast.Predict(values, forecast.Options{Horizon: lead, Ahead: max(lead, aheadSteps)})
		fc[r] = f
		rec := domain.ForecastRecord{PoolKey: k, Resource: r, MadeAt: now, Model: f.Model,
			Target: step.Add(time.Duration(lead) * domain.SampleStep), P50: f.P50, P90: f.P90, P99: f.P99}
		if err := o.history.SaveForecast(ctx, rec); err != nil {
			return fmt.Errorf("saving a forecast: %w", err)
		}
	}
	if cov, err := o.history.Coverage(ctx, k, now.Add(-7*24*time.Hour)); err == nil {
		for _, c := range cov {
			o.metrics.Coverage(k, c)
		}
	}

	plan := MakePlan(PlanInput{Key: k, Now: now, Pool: pool,
		Fresh: now.Sub(snap.TakenAt) <= staleAfter, Complete: snap.Complete,
		CPU: fc[domain.CPU], Memory: fc[domain.Memory],
		Headroom: settings.HeadroomFor(k), Events: settings.EventsFor(k), MaxNodes: settings.PolicyFor(k.Cluster).MaxNodes,
		MinNodes: settings.ProfileFor(k).MinNodes})

	d, v := o.decide(ctx, plan, cluster, snap, pool, settings)
	o.metrics.Plan(plan, d.Mode)
	o.hold(ctx, plan, pool.Kind, v)
	if d.Change == nil && !o.worthRecording(k, d, now) {
		return nil
	}
	return o.record(ctx, d)
}

// record stores a decision. A change that can't be stored is remembered.
func (o *Observer) record(ctx context.Context, d domain.Decision) error {
	k := d.Plan.PoolKey
	id, err := o.history.SaveDecision(ctx, d)
	d.ID = id
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil {
		if d.Change != nil {
			o.unsaved[k] = append([]domain.Decision{d}, o.unsaved[k]...)
		}
		return fmt.Errorf("saving a decision: %w", err)
	}
	o.last[k] = d
	return nil
}

// decide has the Guard judge a plan and, when it allows a change, makes it.
func (o *Observer) decide(ctx context.Context, plan domain.Plan, cluster domain.Cluster, snap *domain.Snapshot,
	pool domain.Pool, settings domain.Settings) (domain.Decision, Verdict) {
	k := plan.PoolKey
	in := GuardInput{Plan: plan, Cluster: cluster, Caps: snap.Capabilities, Pool: pool, ClusterPools: snap.Pools,
		Settings: settings, Now: o.now()}
	// Read what is there only where a change could follow.
	if mayAct(settings, cluster) {
		if sets, err := o.nm.Headroom(ctx, k.Cluster); err != nil {
			o.log.Warn("reading placeholders failed", zap.String("cluster", k.Cluster), zap.Error(err))
		} else {
			in.CurrentKnown = true
			for i := range sets {
				if sets[i].Pool == pool.Name && sets[i].Kind == pool.Kind {
					in.Current = &sets[i]
				}
			}
		}
		if n, err := o.history.NodesAddedSince(ctx, k, in.Now.Add(-time.Hour)); err != nil {
			o.log.Warn("reading the nodes added in the last hour failed", zap.String("pool", k.String()), zap.Error(err))
		} else {
			in.AddedLastHour, in.AddedKnown = n, true
		}
		if st, err := o.shrinkState(ctx, k, in.Now); err != nil {
			o.log.Warn("reading the pool's recent changes failed", zap.String("pool", k.String()), zap.Error(err))
		} else {
			in.Shrink, in.ShrinkKnown = st, true
		}
		if r, err := o.reviews.LatestReview(ctx, k); err != nil {
			o.log.Warn("reading the pool's review failed", zap.String("pool", k.String()), zap.Error(err))
		} else {
			in.Review, in.ReviewKnown = r, true
		}
		in.Waiting = len(waiting(snap, pool.Name, in.Now.Add(-waitingFor)))
	}
	v := Guard(in)
	if v.AskReview {
		o.askReview(ctx, plan, cluster, pool, settings)
	}
	price := settings.PriceOf(k.Cluster, pool)
	d := domain.Decision{Plan: plan, Mode: v.Mode, Verdict: v.Reason, Price: &price}
	if v.Change == nil {
		return d, v
	}
	d.Change = v.Change

	paused, err := o.paused(ctx, k.Cluster)
	switch {
	case err != nil:
		d.Change.Error = "the kill switch couldn't be read: " + err.Error()
		d.Verdict += "; not done: the kill switch couldn't be read"
		o.metrics.Change(k, v.Change.Method, "paused")
		return d, v
	case paused:
		d.Change.Error = "paused"
		d.Mode = domain.ModeObserve
		d.Verdict = "paused: Plimsoll was switched off just before this change; " + d.Verdict
		o.metrics.Change(k, v.Change.Method, "paused")
		return d, v
	}

	reason := reasonFor(d.Mode, plan)
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch v.Change.Method {
	case domain.MethodPlaceholders:
		h := v.Headroom
		h.Reason = reason
		_, err = o.nm.SetHeadroom(actx, k.Cluster, pool.Kind, pool.Name, h)
	case domain.MethodGroupSize:
		err = o.nm.RaiseNodeGroup(actx, k.Cluster, pool.Name, v.Change.Desired, reason)
	case domain.MethodRemoveNode:
		var drain *domain.Drain
		if drain, err = o.nm.RemoveNode(actx, k.Cluster, pool.Name, reason); err == nil {
			d.Change.DrainID = drain.ID
			d.Verdict += ": " + drain.Node
		}
	default:
		err = fmt.Errorf("unknown method %q", v.Change.Method)
	}
	if err != nil {
		d.Change.Error = err.Error()
		d.Verdict += "; failed: " + err.Error()
		o.metrics.Change(k, v.Change.Method, "failed")
		o.log.Warn("capacity change failed", zap.String("pool", k.String()), zap.String("method", v.Change.Method), zap.Error(err))
		return d, v
	}
	d.Applied = true
	o.metrics.Change(k, v.Change.Method, "applied")
	o.log.Info("capacity change", zap.String("pool", k.String()), zap.String("method", v.Change.Method),
		zap.String("mode", string(d.Mode)), zap.String("verdict", d.Verdict))
	return d, v
}

// priceRefresh is how often an unchanged price is stored again, so its
// date says it is still current.
const priceRefresh = 6 * time.Hour

// notePrices remembers each fully priced pool's price, and gives an empty
// pool the last price seen for it. Only the leader calls it.
func (o *Observer) notePrices(ctx context.Context, snaps map[string]*domain.Snapshot) {
	if !o.pricesLoaded {
		got, err := o.history.PoolPrices(ctx)
		if err != nil {
			o.log.Warn("reading the last prices seen", zap.Error(err))
		} else {
			for k, p := range got {
				if _, ok := o.prices[k]; !ok {
					o.prices[k] = p
				}
			}
			o.pricesLoaded = true
		}
	}
	for id, s := range snaps {
		for i := range s.Pools {
			p := &s.Pools[i]
			k := domain.PoolKey{Cluster: id, Pool: p.Name}
			last, known := o.prices[k]
			if !p.FullyPriced() {
				if known {
					p.LastPrice = &last
				}
				continue
			}
			seen := domain.SeenPrice{NodeHourlyCost: p.NodeHourlyCost, Source: p.PriceSource, At: s.TakenAt}
			if seen.At.IsZero() {
				seen.At = o.now()
			}
			if known && last.NodeHourlyCost == seen.NodeHourlyCost && last.Source == seen.Source &&
				seen.At.Sub(last.At) < priceRefresh {
				continue
			}
			if err := o.history.SavePoolPrice(ctx, k, seen); err != nil {
				o.log.Warn("saving a pool's price", zap.String("pool", k.String()), zap.Error(err))
				continue // tried again next minute
			}
			o.prices[k] = seen
		}
	}
}

// paused reads the kill switch again, fresh, right before a change: once it
// is on, nothing more is done.
func (o *Observer) paused(ctx context.Context, cluster string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return o.settings.Paused(ctx, cluster)
}

func reasonFor(m domain.Mode, p domain.Plan) string {
	r := fmt.Sprintf("Plimsoll %s: %s", m, strings.Join(p.Reasons, "; "))
	if len(r) > 1000 {
		r = r[:1000]
	}
	return r
}

// mayAct: the cluster's settings could allow a change, so what is there
// needs reading. The Guard makes the real decision.
func mayAct(s domain.Settings, c domain.Cluster) bool {
	mode, why := s.ModeFor(c)
	_, paused := s.PausedFor(c.ID)
	return !paused && len(s.Invalid) == 0 && why == "" && mode.Rank() > domain.ModeObserve.Rank()
}

func describe(p domain.Plan) string {
	switch p.Action {
	case domain.ActionExpand:
		return fmt.Sprintf("expand by about %d node(s)", p.NodesDelta)
	case domain.ActionShrink:
		return fmt.Sprintf("shrink by about %d node(s)", -p.NodesDelta)
	case domain.ActionHold:
		return "hold spare nodes for a rise within 2 hours"
	}
	return string(p.Action)
}

// worthRecording keeps the log readable: a decision is kept when the plan
// changes, and otherwise once an hour.
func (o *Observer) worthRecording(k domain.PoolKey, d domain.Decision, now time.Time) bool {
	o.mu.Lock()
	prev, ok := o.last[k]
	o.mu.Unlock()
	if !ok {
		return true
	}
	if prev.Plan.Action != d.Plan.Action || prev.Plan.NodesDelta != d.Plan.NodesDelta ||
		prev.Verdict != d.Verdict || prev.Plan.ExpandOnly != d.Plan.ExpandOnly {
		return true
	}
	return now.Sub(prev.Plan.At) >= decisionEvery
}

// Settings returns the settings in use.
func (o *Observer) Settings() domain.Settings {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.cur
}
