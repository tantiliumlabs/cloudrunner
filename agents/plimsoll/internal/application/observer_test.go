package application

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

type fakeNM struct {
	mu       sync.Mutex
	clusters []domain.Cluster
	demand   map[string]int64 // CPU demand per cluster
	calls    map[string]int
	fail     map[string]bool
	now      func() time.Time
	caps     domain.Capabilities

	headroom     map[string]domain.HeadroomSet // by pool
	headroomFail bool
	sets         []domain.HeadroomChange
	raises       []int

	pending  []domain.PendingPod
	pool     func(*domain.Pool) // changes the pool a snapshot shows
	holds    []time.Duration
	releases int
	holdErr  error
	removals int
	drain    domain.Drain
}

func (f *fakeNM) HoldPool(_ context.Context, _, _, _ string, d time.Duration, _ string) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds = append(f.holds, d)
	if f.holdErr != nil {
		return time.Time{}, f.holdErr
	}
	return f.now().Add(d), nil
}

func (f *fakeNM) ReleasePool(context.Context, string, string, string) error {
	f.releases++
	return nil
}

func (f *fakeNM) RemoveNode(context.Context, string, string, string) (*domain.Drain, error) {
	f.removals++
	return &domain.Drain{ID: "d1", Node: "w4"}, nil
}

func (f *fakeNM) Drain(context.Context, string) (*domain.Drain, error) { return &f.drain, nil }

func (f *fakeNM) Headroom(context.Context, string) ([]domain.HeadroomSet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.headroomFail {
		return nil, errors.New("unreachable")
	}
	var out []domain.HeadroomSet
	for _, h := range f.headroom {
		out = append(out, h)
	}
	return out, nil
}

func (f *fakeNM) SetHeadroom(_ context.Context, _, kind, pool string, c domain.HeadroomChange) (*domain.HeadroomSet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, c)
	h := domain.HeadroomSet{Pool: pool, Kind: kind, Replicas: c.Replicas, PodCPUMillis: c.PodCPUMillis, PodMemoryBytes: c.PodMemoryBytes}
	if f.headroom == nil {
		f.headroom = map[string]domain.HeadroomSet{}
	}
	f.headroom[pool] = h
	return &h, nil
}

func (f *fakeNM) RaiseNodeGroup(_ context.Context, _, _ string, desired int, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.raises = append(f.raises, desired)
	return nil
}

func (f *fakeNM) Clusters(context.Context) ([]domain.Cluster, error) { return f.clusters, nil }

func (f *fakeNM) Snapshot(_ context.Context, id string) (*domain.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[id]++
	if f.fail[id] {
		return nil, errors.New("unreachable")
	}
	p := pool4()
	p.Demand.CPUMillis = f.demand[id]
	if f.pool != nil {
		f.pool(&p)
	}
	return &domain.Snapshot{TakenAt: f.now(), Complete: true, Pools: []domain.Pool{p}, Capabilities: f.caps, Pending: f.pending}, nil
}

type memHistory struct {
	mu        sync.Mutex
	samples   map[domain.PoolKey][]domain.Sample
	forecasts []domain.ForecastRecord
	decisions []domain.Decision
	saveFails bool
	readFails bool

	reviews []domain.Review
	// needApproval turns reviews on; otherwise every shrink is approved,
	// because the tests' four-node pool is small enough to need one.
	needApproval bool

	prices     map[domain.PoolKey]domain.SeenPrice
	priceSaves int
}

func (m *memHistory) SaveReview(_ context.Context, r domain.Review) (int64, error) {
	r.ID = int64(len(m.reviews) + 1)
	m.reviews = append(m.reviews, r)
	return r.ID, nil
}
func (m *memHistory) Review(_ context.Context, id int64) (*domain.Review, error) {
	return &m.reviews[id-1], nil
}
func (m *memHistory) LatestReview(_ context.Context, k domain.PoolKey) (*domain.Review, error) {
	if !m.needApproval {
		return &domain.Review{PoolKey: k, Nodes: 100, ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Person: &domain.Opinion{Approve: true}}, nil
	}
	if len(m.reviews) == 0 {
		return nil, nil
	}
	r := m.reviews[len(m.reviews)-1]
	return &r, nil
}
func (m *memHistory) UnansweredReviews(_ context.Context, now time.Time) ([]domain.Review, error) {
	var out []domain.Review
	for _, r := range m.reviews {
		if r.Agent == nil && r.AgentError == "" && now.Before(r.ExpiresAt) {
			out = append(out, r)
		}
	}
	return out, nil
}
func (m *memHistory) SetReviewRun(_ context.Context, id int64, run string) error {
	m.reviews[id-1].RunID = run
	return nil
}
func (m *memHistory) SetReviewAgent(_ context.Context, id int64, o *domain.Opinion, failure string) error {
	m.reviews[id-1].Agent, m.reviews[id-1].AgentError = o, failure
	return nil
}
func (m *memHistory) SetReviewPerson(_ context.Context, id int64, o domain.Opinion) (*domain.Review, error) {
	m.reviews[id-1].Person = &o
	return &m.reviews[id-1], nil
}
func (m *memHistory) Reviews(context.Context, string, int) ([]domain.Review, error) {
	return m.reviews, nil
}

// fakeReviewer is the agent.
type fakeReviewer struct {
	asked  []string
	only   bool
	err    error
	answer ports.AgentAnswer
}

func (f *fakeReviewer) Ask(_ context.Context, _ string, only bool, prompt string) (string, error) {
	f.only = only
	f.asked = append(f.asked, prompt)
	return "run-1", f.err
}
func (f *fakeReviewer) Answer(context.Context, string) (ports.AgentAnswer, error) {
	return f.answer, nil
}

func (m *memHistory) Changes(_ context.Context, k domain.PoolKey, since time.Time) ([]domain.Decision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readFails {
		return nil, errors.New("database away")
	}
	var out []domain.Decision
	for _, d := range slices.Backward(m.decisions) {
		if d.Change != nil && d.Plan.PoolKey == k && !d.Plan.At.Before(since) {
			out = append(out, d)
		}
	}
	return out, nil
}

func (m *memHistory) SaveSample(_ context.Context, k domain.PoolKey, s domain.Sample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.samples[k] = append(m.samples[k], s)
	return nil
}
func (m *memHistory) Samples(_ context.Context, k domain.PoolKey, since, until time.Time) ([]domain.Sample, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Sample // [since, until), as the store does
	for _, s := range m.samples[k] {
		if !s.At.Before(since) && s.At.Before(until) {
			out = append(out, s)
		}
	}
	return out, nil
}
func (m *memHistory) Pools(context.Context) ([]domain.PoolKey, error) { return nil, nil }
func (m *memHistory) SaveForecast(_ context.Context, f domain.ForecastRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forecasts = append(m.forecasts, f)
	return nil
}
func (m *memHistory) Forecasts(context.Context, domain.PoolKey, time.Time) ([]domain.ForecastRecord, error) {
	return nil, nil
}
func (m *memHistory) Coverage(context.Context, domain.PoolKey, time.Time) ([]domain.Coverage, error) {
	return nil, nil
}
func (m *memHistory) SaveDecision(_ context.Context, d domain.Decision) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveFails {
		return 0, errors.New("database away")
	}
	m.decisions = append(m.decisions, d)
	return int64(len(m.decisions)), nil
}
func (m *memHistory) Decisions(context.Context, string, int) ([]domain.Decision, error) {
	return m.decisions, nil
}
func (m *memHistory) Prune(context.Context, time.Time) error { return nil }

func (m *memHistory) PoolPrices(context.Context) (map[domain.PoolKey]domain.SeenPrice, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readFails {
		return nil, errors.New("db down")
	}
	return maps.Clone(m.prices), nil
}

func (m *memHistory) SavePoolPrice(_ context.Context, k domain.PoolKey, p domain.SeenPrice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveFails {
		return errors.New("db down")
	}
	if m.prices == nil {
		m.prices = map[domain.PoolKey]domain.SeenPrice{}
	}
	m.prices[k] = p
	m.priceSaves++
	return nil
}
func (m *memHistory) NodesAddedSince(_ context.Context, k domain.PoolKey, since time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, d := range m.decisions {
		if d.Applied && d.Plan.PoolKey == k && !d.Plan.At.Before(since) && d.Change != nil {
			n += d.Change.NodesAdded
		}
	}
	return n, nil
}

type fixedSettings struct {
	s         domain.Settings
	paused    *bool // the kill switch as read just before a change
	pausedErr error
}

func (f fixedSettings) Settings(context.Context) (domain.Settings, error) {
	s := f.s
	s.ReadAt = time.Now()
	return s, nil
}

func (f fixedSettings) Paused(context.Context, string) (bool, error) {
	if f.paused == nil {
		return f.s.Agent.Paused, f.pausedErr
	}
	return *f.paused, f.pausedErr
}

type flag struct{ v bool }

func (f *flag) Leading() bool { return f.v }

type noMetrics struct{}

func (noMetrics) Snapshot(string, bool, bool, time.Time)   {}
func (noMetrics) Plan(domain.Plan, domain.Mode)            {}
func (noMetrics) Coverage(domain.PoolKey, domain.Coverage) {}
func (noMetrics) Leading(bool)                             {}
func (noMetrics) Change(domain.PoolKey, string, string)    {}
func (noMetrics) Rollback(domain.PoolKey)                  {}
func (noMetrics) Review(domain.PoolKey, string)            {}

type rig struct {
	o      *Observer
	nm     *fakeNM
	h      *memHistory
	lead   *flag
	clock  time.Time
	paused *bool
	agent  *fakeReviewer
}

func newRig(s domain.Settings, clusters ...domain.Cluster) *rig {
	return newRigWith(fixedSettings{s: s}, clusters...)
}

func newRigWith(fs fixedSettings, clusters ...domain.Cluster) *rig {
	r := &rig{h: &memHistory{samples: map[domain.PoolKey][]domain.Sample{}}, lead: &flag{true}, agent: &fakeReviewer{},
		clock: time.Date(2026, 12, 14, 9, 0, 30, 0, time.UTC), paused: new(bool)}
	if fs.paused == nil {
		*r.paused = fs.s.Agent.Paused
		fs.paused = r.paused
	} else {
		r.paused = fs.paused
	}
	r.nm = &fakeNM{clusters: clusters, demand: map[string]int64{}, calls: map[string]int{}, fail: map[string]bool{},
		now: func() time.Time { return r.clock }}
	r.o = NewObserver(r.nm, r.h, fs, r.lead, r.h, r.agent, noMetrics{}, zap.NewNop())
	r.o.now = func() time.Time { return r.clock }
	return r
}

// minutes runs n ticks a minute apart.
func (r *rig) minutes(n int) {
	for range n {
		r.o.Tick(context.Background())
		r.clock = r.clock.Add(time.Minute)
	}
}

var c1 = domain.Cluster{ID: "c1", Name: "dev", IsTKS: true}

func TestAStepKeepsItsWorstMinuteAndIsPlanned(t *testing.T) {
	s := domain.DefaultSettings()
	s.Agent.DefaultMode = domain.ModeAuto
	r := newRig(s, c1)
	for _, cpu := range []int64{5000, 9000, 6000, 7000, 5000} { // 09:00-09:04
		r.nm.demand["c1"] = cpu
		r.minutes(1)
	}
	r.minutes(1) // 09:05 closes the first step

	k := domain.PoolKey{Cluster: "c1", Pool: "general"}
	got := r.h.samples[k]
	if len(got) != 1 || got[0].DemandCPU != 9000 || !got[0].At.Equal(time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("samples %+v", got)
	}
	if len(r.h.forecasts) != 2 || len(r.h.decisions) != 1 {
		t.Fatalf("forecasts %d decisions %d", len(r.h.forecasts), len(r.h.decisions))
	}
	// The forecast is made from the step that just closed.
	if f := r.h.forecasts[0]; f.Resource != domain.CPU || f.P90 != 9000 {
		t.Errorf("forecast %+v, want it made from the 9000m step", f)
	}
	d := r.h.decisions[0]
	// With no engine reported, nothing can be changed.
	if d.Mode != domain.ModeAuto || d.Applied || !strings.Contains(d.Verdict, "can't change this pool") || len(r.nm.sets) != 0 {
		t.Errorf("decision %+v", d)
	}
	// One step of history is not a forecast to remove capacity on.
	if !d.Plan.ExpandOnly || d.Plan.Action == domain.ActionShrink {
		t.Errorf("plan %+v", d.Plan)
	}
}

func TestAFollowerReadsNothing(t *testing.T) {
	r := newRig(domain.DefaultSettings(), c1)
	r.lead.v = false
	r.minutes(10)
	if r.nm.calls["c1"] != 0 || len(r.h.samples) != 0 {
		t.Errorf("calls %v samples %d", r.nm.calls, len(r.h.samples))
	}
}

func TestExcludedClustersAreNeverRead(t *testing.T) {
	s := domain.DefaultSettings()
	s.Agent.ExcludeClusters = []string{"c2"}
	r := newRig(s, c1, domain.Cluster{ID: "c2"})
	r.minutes(3)
	if r.nm.calls["c2"] != 0 || r.nm.calls["c1"] != 3 {
		t.Errorf("calls %v", r.nm.calls)
	}
}

func TestATenantClusterStaysInObserveWithoutOptIn(t *testing.T) {
	s := domain.DefaultSettings()
	s.Policies = []domain.Policy{{Cluster: "t1", Mode: domain.ModeAuto}}
	r := newRig(s, domain.Cluster{ID: "t1", TenantID: "acme"})
	r.minutes(6)
	if len(r.h.decisions) != 1 || !strings.Contains(r.h.decisions[0].Verdict, "until the tenant opts in") {
		t.Errorf("decisions %+v", r.h.decisions)
	}
}

func TestAFailedSnapshotLeavesAGap(t *testing.T) {
	r := newRig(domain.DefaultSettings(), c1)
	r.nm.fail["c1"] = true
	r.minutes(11)
	if n := len(r.h.samples[domain.PoolKey{Cluster: "c1", Pool: "general"}]); n != 0 {
		t.Errorf("%d samples from a cluster that never answered", n)
	}
}

func TestAnUnchangedPlanIsRecordedHourly(t *testing.T) {
	r := newRig(domain.DefaultSettings(), c1)
	r.nm.demand["c1"] = 8000
	r.minutes(6 + 55) // 12 steps, the plan never changes
	if n := len(r.h.decisions); n != 1 {
		t.Errorf("%d decisions within the hour", n)
	}
	r.minutes(10)
	if n := len(r.h.decisions); n != 2 {
		t.Errorf("%d decisions after an hour", n)
	}
	for _, d := range r.h.decisions {
		if d.Applied {
			t.Fatal("something was applied")
		}
	}
}

func TestEmptySampleIsAllMissing(t *testing.T) {
	s := domain.EmptySample(time.Time{})
	if !math.IsNaN(s.DemandCPU) || !math.IsNaN(s.UsedMemory) {
		t.Error(s)
	}
}

// expandOnly runs c1 in ExpandOnly with a 2 CPU / 4 GiB headroom floor.
func expandOnly() domain.Settings {
	s := domain.DefaultSettings()
	s.Agent.DefaultMode = domain.ModeExpandOnly
	s.Headroom = []domain.HeadroomPool{{Cluster: "c1", Pool: "general",
		Floor: domain.Resources{CPUMillis: 2000, MemoryBytes: 4 * gib}}}
	return s
}

func TestExpandOnlyRaisesPlaceholdersOnce(t *testing.T) {
	r := newRig(expandOnly(), c1)
	r.nm.caps = domain.Capabilities{Karpenter: true}
	r.nm.demand["c1"] = 8000
	r.minutes(6)
	if len(r.nm.sets) != 1 {
		t.Fatalf("SetHeadroom calls = %d, want 1", len(r.nm.sets))
	}
	c := r.nm.sets[0]
	if !c.OnlyRaise || c.Replicas < 1 || c.Total().CPUMillis <= 0 || !strings.HasPrefix(c.Reason, "Plimsoll ExpandOnly") {
		t.Errorf("change = %+v", c)
	}
	d := r.h.decisions[len(r.h.decisions)-1]
	if !d.Applied || d.Mode != domain.ModeExpandOnly || d.Change == nil || d.Change.Method != domain.MethodPlaceholders {
		t.Errorf("decision = %+v", d)
	}
	// The same plan again: what is there is enough, so nothing more is sent.
	r.minutes(15)
	if len(r.nm.sets) != 1 {
		t.Errorf("SetHeadroom calls = %d after unchanged steps, want 1", len(r.nm.sets))
	}
	// Demand falls: ExpandOnly never lowers them.
	r.nm.demand["c1"] = 1000
	r.minutes(15)
	for _, c := range r.nm.sets[1:] {
		if c.Total().CPUMillis < r.nm.sets[0].Total().CPUMillis {
			t.Errorf("lowered to %+v", c)
		}
	}
}

func TestTheKillSwitchIsReadJustBeforeAChange(t *testing.T) {
	r := newRig(expandOnly(), c1) // the settings say running...
	*r.paused = true              // ...but the switch went on since they were read
	r.nm.caps = domain.Capabilities{Karpenter: true}
	r.nm.demand["c1"] = 8000
	r.minutes(6)
	if len(r.nm.sets) != 0 {
		t.Fatalf("changed while paused: %+v", r.nm.sets)
	}
	d := r.h.decisions[len(r.h.decisions)-1]
	if d.Applied || !strings.HasPrefix(d.Verdict, "paused") || d.Mode != domain.ModeObserve {
		t.Errorf("decision = %+v", d)
	}
}

func TestNoChangeWhenTheKillSwitchCantBeRead(t *testing.T) {
	r := newRigWith(fixedSettings{s: expandOnly(), pausedErr: errors.New("api down")}, c1)
	r.nm.caps = domain.Capabilities{Karpenter: true}
	r.nm.demand["c1"] = 8000
	r.minutes(6)
	if len(r.nm.sets) != 0 {
		t.Fatalf("changed without reading the kill switch: %+v", r.nm.sets)
	}
}

func TestNoChangeWhenPlaceholdersCantBeRead(t *testing.T) {
	r := newRig(expandOnly(), c1)
	r.nm.caps = domain.Capabilities{Karpenter: true}
	r.nm.headroomFail = true
	r.nm.demand["c1"] = 8000
	r.minutes(6)
	if len(r.nm.sets) != 0 || !strings.Contains(r.h.decisions[0].Verdict, "couldn't be read") {
		t.Errorf("sets %v decisions %+v", r.nm.sets, r.h.decisions)
	}
}

func TestObserveWritesNothing(t *testing.T) {
	r := newRig(domain.DefaultSettings(), c1)
	r.nm.caps = domain.Capabilities{Karpenter: true}
	r.nm.demand["c1"] = 14000 // would expand
	r.minutes(30)
	if len(r.nm.sets) != 0 || len(r.nm.raises) != 0 {
		t.Errorf("Observe wrote: sets %v raises %v", r.nm.sets, r.nm.raises)
	}
}
