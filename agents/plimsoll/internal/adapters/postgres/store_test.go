package postgres

import (
	"context"
	"errors"
	"math"
	"os"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// These run against a real Postgres when PLIMSOLL_TEST_DATABASE_URL is set,
// for example a throwaway container. Each test gets a clean schema.
func store(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("PLIMSOLL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PLIMSOLL_TEST_DATABASE_URL not set")
	}
	s := Open(dsn)
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, "DROP SCHEMA IF EXISTS plimsoll CASCADE"); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil { // twice is harmless
		t.Fatal(err)
	}
	return s
}

var k = domain.PoolKey{Cluster: "c1", Pool: "general"}

func sample(at time.Time, cpu float64) domain.Sample {
	s := domain.EmptySample(at)
	s.DemandCPU, s.DemandMemory, s.Nodes = cpu, cpu*1e6, 3
	return s
}

func TestStepsAreKeptPerHourAndGapsComeBackMissing(t *testing.T) {
	s, ctx := store(t), context.Background()
	h := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for _, sm := range []domain.Sample{sample(h.Add(50*time.Minute), 500), sample(h.Add(55*time.Minute), 600),
		sample(h.Add(65*time.Minute), 700)} { // 10:00 missing
		if err := s.SaveSample(ctx, k, sm); err != nil {
			t.Fatal(err)
		}
	}
	// Saving the same step again replaces it.
	if err := s.SaveSample(ctx, k, sample(h.Add(55*time.Minute), 650)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Samples(ctx, k, h.Add(45*time.Minute), h.Add(70*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := []float64{math.NaN(), 500, 650, math.NaN(), 700}
	if len(got) != len(want) {
		t.Fatalf("%d samples", len(got))
	}
	for i, w := range want {
		if g := got[i].DemandCPU; !(g == w || math.IsNaN(g) && math.IsNaN(w)) {
			t.Errorf("step %d: %v, want %v", i, g, w)
		}
		if !got[i].At.Equal(h.Add(time.Duration(45+5*i) * time.Minute)) {
			t.Errorf("step %d at %s", i, got[i].At)
		}
	}
	if !math.IsNaN(got[1].UsedCPU) || got[1].Nodes != 3 {
		t.Errorf("unknown values must stay unknown: %+v", got[1])
	}
	var rows int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM plimsoll.samples").Scan(&rows); err != nil || rows != 2 {
		t.Errorf("%d rows (%v), want one per hour", rows, err)
	}
}

func TestCoverageCountsOnlyPassedSteps(t *testing.T) {
	s, ctx := store(t), context.Background()
	h := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for i, p90 := range []float64{550, 550, 550} {
		at := h.Add(time.Duration(i) * domain.SampleStep)
		if err := s.SaveForecast(ctx, domain.ForecastRecord{PoolKey: k, Resource: domain.CPU, Target: at,
			MadeAt: at.Add(-domain.SampleStep), Model: "holt", P50: 500, P90: p90, P99: 600}); err != nil {
			t.Fatal(err)
		}
	}
	// Two steps pass: one under the p90, one over. The third hasn't come.
	for i, cpu := range []float64{500, 580} {
		if err := s.SaveSample(ctx, k, sample(h.Add(time.Duration(i)*domain.SampleStep), cpu)); err != nil {
			t.Fatal(err)
		}
	}
	cov, err := s.Coverage(ctx, k, h)
	if err != nil {
		t.Fatal(err)
	}
	if len(cov) != 1 || cov[0].Resource != domain.CPU || cov[0].Covered != 1 || cov[0].Total != 2 {
		t.Errorf("%+v", cov)
	}
	fs, err := s.Forecasts(ctx, k, h)
	if err != nil || len(fs) != 3 || fs[0].Actual == nil || *fs[0].Actual != 500 || fs[2].Actual != nil {
		t.Errorf("%+v %v", fs, err)
	}
}

func TestDecisionsRoundTripNewestFirst(t *testing.T) {
	s, ctx := store(t), context.Background()
	h := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for i, a := range []domain.Action{domain.ActionNone, domain.ActionExpand} {
		p := domain.Plan{PoolKey: k, At: h.Add(time.Duration(i) * time.Hour), Action: a, NodesDelta: i,
			Reasons: []string{"why"}, Placeholders: domain.Resources{CPUMillis: 1500}}
		if _, err := s.SaveDecision(ctx, domain.Decision{Plan: p, Mode: domain.ModeObserve, Verdict: "observe"}); err != nil {
			t.Fatal(err)
		}
	}
	other := domain.Plan{PoolKey: domain.PoolKey{Cluster: "c2", Pool: "x"}, At: h, Action: domain.ActionNone}
	if _, err := s.SaveDecision(ctx, domain.Decision{Plan: other, Mode: domain.ModeObserve}); err != nil {
		t.Fatal(err)
	}
	ds, err := s.Decisions(ctx, "c1", 10)
	if err != nil || len(ds) != 2 || ds[0].Plan.Action != domain.ActionExpand || ds[0].Plan.Placeholders.CPUMillis != 1500 {
		t.Fatalf("%+v %v", ds, err)
	}
	if all, _ := s.Decisions(ctx, "", 10); len(all) != 3 {
		t.Errorf("all clusters: %d", len(all))
	}
}

func TestPrune(t *testing.T) {
	s, ctx := store(t), context.Background()
	old := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{old, recent} {
		if err := s.SaveSample(ctx, k, sample(at, 1)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Prune(ctx, recent.Add(-90*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var rows int
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM plimsoll.samples").Scan(&rows)
	if rows != 1 {
		t.Errorf("%d rows left", rows)
	}
}

func TestNodesAddedCountOnlyAppliedChangesInTheWindow(t *testing.T) {
	s, ctx := store(t), context.Background()
	h := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	save := func(at time.Time, applied bool, added int) {
		d := domain.Decision{Plan: domain.Plan{PoolKey: k, At: at, Action: domain.ActionExpand}, Mode: domain.ModeExpandOnly,
			Applied: applied, Verdict: "x", Change: &domain.Change{Method: domain.MethodPlaceholders, NodesAdded: added}}
		if _, err := s.SaveDecision(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	save(h.Add(-2*time.Hour), true, 5) // too old
	save(h.Add(-30*time.Minute), true, 2)
	save(h.Add(-10*time.Minute), false, 4) // failed or paused
	save(h, true, 1)
	n, err := s.NodesAddedSince(ctx, k, h.Add(-time.Hour))
	if err != nil || n != 3 {
		t.Errorf("added %d %v, want 3", n, err)
	}
	ds, err := s.Decisions(ctx, k.Cluster, 1)
	if err != nil || ds[0].Change == nil || ds[0].Change.NodesAdded != 1 {
		t.Errorf("change did not round-trip: %+v %v", ds, err)
	}
	if n, _ := s.NodesAddedSince(ctx, domain.PoolKey{Cluster: "c9", Pool: "x"}, h.Add(-time.Hour)); n != 0 {
		t.Errorf("another pool: %d", n)
	}
}

func TestChangesAreOnePoolsNewestFirst(t *testing.T) {
	s, ctx := store(t), context.Background()
	h := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	save := func(k domain.PoolKey, at time.Time, c *domain.Change) {
		if _, err := s.SaveDecision(ctx, domain.Decision{Plan: domain.Plan{PoolKey: k, At: at}, Applied: true, Change: c}); err != nil {
			t.Fatal(err)
		}
	}
	before := &domain.HeadroomSet{Replicas: 4, PodCPUMillis: 1000, PodMemoryBytes: 1 << 30}
	save(k, h.Add(-25*time.Hour), &domain.Change{Shrink: true})
	save(k, h.Add(-20*time.Minute), &domain.Change{Method: domain.MethodPlaceholders, Shrink: true, NodesRemoved: 1, Before: before})
	save(k, h.Add(-10*time.Minute), nil)
	save(k, h, &domain.Change{Rollback: true, NodesAdded: 1})
	save(domain.PoolKey{Cluster: k.Cluster, Pool: "other"}, h, &domain.Change{Shrink: true})
	ds, err := s.Changes(ctx, k, h.Add(-24*time.Hour))
	if err != nil || len(ds) != 2 || !ds[0].Change.Rollback || !ds[1].Change.Shrink || ds[1].Change.Before.Total().CPUMillis != 4000 {
		t.Fatalf("%+v %v", ds, err)
	}
}

func TestReviewsAnswersAndPauses(t *testing.T) {
	s, ctx := store(t), context.Background()
	h := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	if r, err := s.LatestReview(ctx, k); r != nil || err != nil {
		t.Fatalf("none yet: %+v %v", r, err)
	}
	save := func(at time.Time, failure string) int64 {
		id, err := s.SaveReview(ctx, domain.Review{PoolKey: k, CreatedAt: at, ExpiresAt: at.Add(domain.ReviewFor), Nodes: 2, PoolNodes: 4,
			Plan: domain.Plan{PoolKey: k, NodesDelta: -2}, AgentError: failure})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	save(h.Add(-24*time.Hour), "") // expired
	save(h.Add(-time.Hour), "no agent")
	id := save(h, "")
	if err := s.SetReviewRun(ctx, id, "r1"); err != nil {
		t.Fatal(err)
	}
	open, err := s.UnansweredReviews(ctx, h.Add(time.Minute))
	if err != nil || len(open) != 1 || open[0].ID != id || open[0].RunID != "r1" || open[0].Plan.NodesDelta != -2 {
		t.Fatalf("open %+v %v", open, err)
	}
	if err := s.SetReviewAgent(ctx, id, &domain.Opinion{Reason: "busy", By: "a"}, ""); err != nil {
		t.Fatal(err)
	}
	if open, _ := s.UnansweredReviews(ctx, h); len(open) != 0 {
		t.Errorf("still open: %+v", open)
	}
	at := h.Add(3 * time.Hour)
	r, err := s.SetReviewPerson(ctx, id, domain.Opinion{Approve: true, By: "ops", At: at})
	if err != nil || r.Status(at.Add(3*time.Hour)) != domain.ReviewApproved || r.Agent.Reason != "busy" {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := s.SetReviewPerson(ctx, id, domain.Opinion{At: h.Add(48 * time.Hour)}); !errors.Is(err, ports.ErrReviewClosed) {
		t.Errorf("expired: %v", err)
	}
	if _, err := s.SetReviewPerson(ctx, 999, domain.Opinion{At: h}); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	if l, _ := s.LatestReview(ctx, k); l == nil || l.ID != id || l.Person == nil {
		t.Errorf("latest %+v", l)
	}
	if rs, _ := s.Reviews(ctx, "", 0); len(rs) != 3 || rs[0].ID != id {
		t.Errorf("%d reviews", len(rs))
	}

	// Staff take over a tenant's pause, so the tenant can't lift it.
	_ = s.SetPause(ctx, domain.Pause{Cluster: "host", Reason: "tenant", By: "t", At: h})
	_ = s.SetPause(ctx, domain.Pause{Cluster: "host", Reason: "first", By: "a", At: h, Staff: true})
	_ = s.SetPause(ctx, domain.Pause{Cluster: "host", Reason: "second", By: "b", At: h})
	if ps, err := s.Pauses(ctx); err != nil || len(ps) != 1 || ps[0].Reason != "first" || !ps[0].Staff {
		t.Errorf("%+v %v", ps, err)
	}
	if err := s.EndPause(ctx, "host"); err != nil {
		t.Fatal(err)
	}
	if ps, _ := s.Pauses(ctx); len(ps) != 0 {
		t.Errorf("%+v", ps)
	}

	did, err := s.SaveDecision(ctx, domain.Decision{Plan: domain.Plan{PoolKey: k, At: h}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetExplainRun(ctx, did, "r9"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Decision(ctx, did); err != nil || d.ExplainRun != "r9" {
		t.Errorf("%+v %v", d, err)
	}
	if _, err := s.Decision(ctx, 999); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("missing decision: %v", err)
	}
}

func TestPoolPricesAndDecisionPrices(t *testing.T) {
	s, ctx := store(t), context.Background()
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if err := s.SavePoolPrice(ctx, k, domain.SeenPrice{NodeHourlyCost: 0.2, Source: "aws price list", At: at}); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePoolPrice(ctx, k, domain.SeenPrice{NodeHourlyCost: 0.25, Source: "aws spot prices", At: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.PoolPrices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := got[k]; len(got) != 1 || p.NodeHourlyCost != 0.25 || p.Source != "aws spot prices" || !p.At.Equal(at.Add(time.Hour)) {
		t.Fatalf("prices %+v", got)
	}

	plan := domain.Plan{PoolKey: k, At: at, Action: domain.ActionNone}
	price := domain.PoolPrice{Pool: "general", Node: 0.25, Total: 1, Source: "aws spot prices"}
	if _, err := s.SaveDecision(ctx, domain.Decision{Plan: plan, Mode: domain.ModeObserve, Price: &price}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveDecision(ctx, domain.Decision{Plan: plan, Mode: domain.ModeObserve}); err != nil {
		t.Fatal(err)
	}
	ds, err := s.Decisions(ctx, "c1", 10)
	if err != nil || len(ds) != 2 {
		t.Fatalf("%v, %v", ds, err)
	}
	var with, without int
	for _, d := range ds {
		switch {
		case d.Price == nil:
			without++
		case *d.Price == price:
			with++
		}
	}
	if with != 1 || without != 1 {
		t.Errorf("decisions %+v", ds)
	}
}

func TestLimitsAndTheirHistory(t *testing.T) {
	s, ctx := store(t), context.Background()
	at := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	n, c := 4, 0.0
	set := domain.Limits{Cluster: "c1", MaxNodes: &n, MaxHourlyCost: &c, By: "a@example.test", At: at, Staff: true}
	old, err := s.SetLimits(ctx, set)
	if err != nil || !old.Empty() {
		t.Fatalf("first: %+v, %v", old, err)
	}
	m := 2
	pool := domain.Limits{Cluster: "c1", Pool: "general", MinNodes: &m, By: "b@example.test", At: at.Add(time.Minute)}
	if _, err := s.SetLimits(ctx, pool); err != nil {
		t.Fatal(err)
	}
	n2 := 6
	if old, err = s.SetLimits(ctx, domain.Limits{Cluster: "c1", MaxNodes: &n2, By: "b@example.test", At: at.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if old.MaxNodes == nil || *old.MaxNodes != 4 || old.MaxHourlyCost == nil || *old.MaxHourlyCost != 0 || old.By != "a@example.test" {
		t.Errorf("old %+v", old)
	}
	ls, err := s.Limits(ctx)
	if err != nil || len(ls) != 2 {
		t.Fatalf("%+v, %v", ls, err)
	}
	if ls[0].Pool != "" || *ls[0].MaxNodes != 6 || ls[0].MaxHourlyCost != nil || ls[0].NodeHourlyCost != nil {
		t.Errorf("cluster row %+v", ls[0])
	}
	if ls[1].Pool != "general" || *ls[1].MinNodes != 2 || ls[1].Staff {
		t.Errorf("pool row %+v", ls[1])
	}
	// Empty limits remove the row, and that is recorded too.
	if _, err := s.SetLimits(ctx, domain.Limits{Cluster: "c1", Pool: "general", By: "b@example.test", At: at.Add(3 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if ls, _ := s.Limits(ctx); len(ls) != 1 {
		t.Errorf("after clearing the pool: %+v", ls)
	}
	cs, err := s.LimitChanges(ctx, "c1", 0)
	if err != nil || len(cs) != 4 {
		t.Fatalf("%+v, %v", cs, err)
	}
	if cs[0].Pool != "general" || *cs[0].Old.MinNodes != 2 || !cs[0].New.Empty() || cs[3].By != "a@example.test" || !cs[3].Staff {
		t.Errorf("history %+v", cs)
	}
	if cs, _ := s.LimitChanges(ctx, "other", 0); len(cs) != 0 {
		t.Errorf("other cluster: %+v", cs)
	}
}
