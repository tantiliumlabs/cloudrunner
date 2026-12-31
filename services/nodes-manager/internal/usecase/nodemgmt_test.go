package usecase

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// --- fakes ---

type fakeOps struct {
	mu        sync.Mutex
	facts     entity.DrainFacts
	cordoned  map[string]bool
	evictErrs map[string][]error // pod -> errors returned in order, then nil
	gone      map[string]bool
	evicted   []string
	ready     map[string]bool
	addOnPoll string // a node that turns Ready on the next ReadyNodes call
}

func (f *fakeOps) PlanDrain(_ context.Context, node string) (*entity.DrainFacts, error) {
	cp := f.facts
	cp.Node = node
	return &cp, nil
}

func (f *fakeOps) Cordon(_ context.Context, node string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cordoned == nil {
		f.cordoned = map[string]bool{}
	}
	f.cordoned[node] = on
	return nil
}

func (f *fakeOps) Evict(_ context.Context, ns, name string, _ *int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := ns + "/" + name
	if errs := f.evictErrs[key]; len(errs) > 0 {
		f.evictErrs[key] = errs[1:]
		return errs[0]
	}
	f.evicted = append(f.evicted, key)
	if f.gone == nil {
		f.gone = map[string]bool{}
	}
	f.gone[key] = true
	return nil
}

func (f *fakeOps) PodGone(_ context.Context, ns, name, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gone[ns+"/"+name], nil
}

func (f *fakeOps) ReadyNodes(context.Context) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]bool{}
	for k, v := range f.ready {
		out[k] = v
	}
	if f.addOnPoll != "" {
		if f.ready == nil {
			f.ready = map[string]bool{}
		}
		f.ready[f.addOnPoll] = true // visible from the next call
	}
	return out, nil
}

type memLog struct {
	mu   sync.Mutex
	acts []entity.NodeAction
}

func (m *memLog) Record(_ context.Context, a *entity.NodeAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acts = append(m.acts, *a)
	return nil
}
func (m *memLog) Recent(context.Context, string, string, int) ([]entity.NodeAction, error) {
	return nil, nil
}
func (m *memLog) actions() []entity.NodeAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]entity.NodeAction(nil), m.acts...)
}

type fakeProvider struct {
	mu      sync.Mutex
	groups  map[string]*entity.NodeGroup
	setErr   error
	changes  []entity.SizeChange
	replaced []string
	removed  []string
}

func (p *fakeProvider) Provider() string { return "aws" }
func (p *fakeProvider) List(context.Context, port.ClusterScope) ([]entity.NodeGroup, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []entity.NodeGroup
	for _, g := range p.groups {
		out = append(out, *g)
	}
	return out, nil
}
func (p *fakeProvider) Get(_ context.Context, _ port.ClusterScope, id string) (*entity.NodeGroup, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	g, ok := p.groups[id]
	if !ok {
		return nil, port.ErrNodeGroupNotFound
	}
	cp := *g
	return &cp, nil
}
func (p *fakeProvider) SetSize(_ context.Context, _ port.ClusterScope, id string, c entity.SizeChange) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.setErr != nil {
		return p.setErr
	}
	p.changes = append(p.changes, c)
	g := p.groups[id]
	if c.Min != nil {
		g.Min = *c.Min
	}
	if c.Max != nil {
		g.Max = *c.Max
	}
	if c.Desired != nil {
		g.Desired = *c.Desired
	}
	return nil
}

func (p *fakeProvider) RemoveInstance(_ context.Context, _ port.ClusterScope, id, instanceID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.setErr != nil {
		return p.setErr
	}
	p.removed = append(p.removed, id+"/"+instanceID)
	p.groups[id].Desired--
	return nil
}

func (p *fakeProvider) ReplaceInstance(_ context.Context, _ port.ClusterScope, id, instanceID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.setErr != nil {
		return p.setErr
	}
	p.replaced = append(p.replaced, id+"/"+instanceID)
	return nil
}

func workers() *fakeProvider {
	return &fakeProvider{groups: map[string]*entity.NodeGroup{
		"dev-workers": {ID: "dev-workers", Min: 0, Max: 9, Desired: 6, Current: 6, AutoscalerManaged: true, TerraformManaged: true,
			Instances: []entity.NodeGroupInstance{{ID: "i-1"}, {ID: "i-2"}}},
	}}
}

var scope = port.ClusterScope{ClusterID: "c1", ClusterName: "dev-kubeopera", Provider: "aws", Region: "eu-north-1"}

func fastSettings() DrainSettings {
	s := DefaultDrainSettings()
	s.PollEvery = time.Millisecond
	s.SurgeWait = 200 * time.Millisecond
	return s
}

func waitDone(t *testing.T, s *DrainService, id string) *entity.Drain {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if d, ok := s.Get(context.Background(), id); ok && d.Status != entity.DrainRunning {
			return d
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("drain did not finish")
	return nil
}

func healthyFacts() entity.DrainFacts {
	return entity.DrainFacts{Exists: true, Ready: true, SchedulableLeft: 5, InstanceID: "i-1", Pods: []entity.DrainPodPlan{
		{Namespace: "a", Name: "web-1", Action: "evict"},
		{Namespace: "kube-system", Name: "calico-x", Action: "skip", Reason: "DaemonSet pod"},
	}}
}

func req(node string) DrainRequest {
	return DrainRequest{Node: node, ConfirmName: node, Reason: "rotate the node", Actor: "admin@x"}
}

// --- drain ---

func TestDrainRefusesProtectedNodesWithoutForce(t *testing.T) {
	cases := map[string]func(f *entity.DrainFacts){
		"control-plane":     func(f *entity.DrainFacts) { f.ControlPlane = true },
		"dedicated":         func(f *entity.DrainFacts) { f.Dedicated = "database" },
		"last schedulable":  func(f *entity.DrainFacts) { f.SchedulableLeft = 0 },
		"below the minimum": func(f *entity.DrainFacts) { f.SchedulableLeft = 1 },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := healthyFacts()
			mut(&f)
			s := NewDrainService(fastSettings(), nil, nil, zap.NewNop())
			_, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: &fakeOps{facts: f}}, req("n1"))
			var refused *RefusedError
			if !errors.As(err, &refused) || len(refused.Reasons) == 0 {
				t.Fatalf("err = %v, want a refusal", err)
			}

			// force with a short reason is still refused; a real reason goes through.
			r := req("n1")
			r.Force, r.Reason = true, "short"
			if _, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: &fakeOps{facts: f}}, r); !IsValidation(err) {
				t.Fatalf("forced with a short reason: err = %v", err)
			}
			r.Reason = "replacing the database host after a kernel fault"
			if _, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: &fakeOps{facts: f}}, r); err != nil {
				t.Fatalf("forced drain: %v", err)
			}
		})
	}
}

func TestDrainNeedsTypedNameAndReason(t *testing.T) {
	s := NewDrainService(fastSettings(), nil, nil, zap.NewNop())
	c := DrainCluster{ID: "c1", Ops: &fakeOps{facts: healthyFacts()}}
	r := req("n1")
	r.ConfirmName = "n2"
	if _, err := s.Start(context.Background(), c, r); !IsValidation(err) {
		t.Errorf("wrong confirm name: err = %v", err)
	}
	r = req("n1")
	r.Reason = ""
	if _, err := s.Start(context.Background(), c, r); !IsValidation(err) {
		t.Errorf("no reason: err = %v", err)
	}
	r = req("n1")
	r.TimeoutSecs = 3600
	if _, err := s.Start(context.Background(), c, r); !IsValidation(err) {
		t.Errorf("timeout over the max: err = %v", err)
	}
}

func TestDrainEvictsAndRecords(t *testing.T) {
	log := &memLog{}
	ops := &fakeOps{facts: healthyFacts()}
	s := NewDrainService(fastSettings(), nil, log, zap.NewNop())
	d, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: ops}, req("n1"))
	if err != nil {
		t.Fatal(err)
	}
	done := waitDone(t, s, d.ID)
	if done.Status != entity.DrainSucceeded {
		t.Fatalf("status = %s (%s)", done.Status, done.Message)
	}
	if !ops.cordoned["n1"] {
		t.Error("node not cordoned")
	}
	if len(ops.evicted) != 1 || ops.evicted[0] != "a/web-1" {
		t.Errorf("evicted %v, want only a/web-1 (the DaemonSet pod is skipped)", ops.evicted)
	}
	acts := log.actions()
	if len(acts) != 2 || acts[0].Result != "started" || !strings.HasPrefix(acts[1].Result, entity.DrainSucceeded) {
		t.Errorf("audit = %+v", acts)
	}
	if _, running := s.Running("c1"); running {
		t.Error("drain still marked running")
	}
}

func TestDrainBlockedByPDBEndsPartialAndStaysCordoned(t *testing.T) {
	ops := &fakeOps{facts: healthyFacts(), evictErrs: map[string][]error{}}
	for i := 0; i < 10000; i++ {
		ops.evictErrs["a/web-1"] = append(ops.evictErrs["a/web-1"], port.ErrEvictionBlocked)
	}
	s := NewDrainService(fastSettings(), nil, nil, zap.NewNop())
	r := req("n1")
	r.TimeoutSecs = 1
	d, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: ops}, r)
	if err != nil {
		t.Fatal(err)
	}
	done := waitDone(t, s, d.ID)
	if done.Status != entity.DrainPartial {
		t.Fatalf("status = %s, want partial", done.Status)
	}
	if !ops.cordoned["n1"] {
		t.Error("a partial drain must leave the node cordoned")
	}
	for _, p := range done.Pods {
		if p.Name == "web-1" && p.Status != "blocked" {
			t.Errorf("web-1 = %s, want blocked", p.Status)
		}
	}
}

func TestDrainOneAtATimeAndRateLimit(t *testing.T) {
	ops := &fakeOps{facts: healthyFacts(), evictErrs: map[string][]error{"a/web-1": {port.ErrEvictionBlocked, port.ErrEvictionBlocked, port.ErrEvictionBlocked}}}
	set := fastSettings()
	set.PollEvery = 50 * time.Millisecond
	s := NewDrainService(set, nil, nil, zap.NewNop())
	c := DrainCluster{ID: "c1", Ops: ops}
	first, err := s.Start(context.Background(), c, req("n1"))
	if err != nil {
		t.Fatal(err)
	}
	var busy *InProgressError
	if _, err := s.Start(context.Background(), c, req("n2")); !errors.As(err, &busy) || busy.Drain.ID != first.ID {
		t.Fatalf("second drain: err = %v, want in progress with %s", err, first.ID)
	}
	// Another cluster is independent.
	if _, err := s.Start(context.Background(), DrainCluster{ID: "c2", Ops: &fakeOps{facts: healthyFacts()}}, req("x")); err != nil {
		t.Fatalf("other cluster: %v", err)
	}
	waitDone(t, s, first.ID)

	for i := 0; i < 2; i++ { // 1 used above; limit 3
		d, err := s.Start(context.Background(), c, req("n1"))
		if err != nil {
			t.Fatalf("drain %d: %v", i+2, err)
		}
		waitDone(t, s, d.ID)
	}
	if _, err := s.Start(context.Background(), c, req("n1")); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("4th drain in an hour: err = %v, want rate limited", err)
	}
}

func TestDrainReplaceFirst(t *testing.T) {
	prov := workers()
	groups := NewNodeGroupService([]port.NodeGroupProvider{prov}, 10, nil, zap.NewNop())
	ops := &fakeOps{facts: healthyFacts(), ready: map[string]bool{"n1": true, "n2": true}, addOnPoll: "n-new"}
	ops.facts.SchedulableLeft = 1 // below the minimum alone, fine with the replacement
	s := NewDrainService(fastSettings(), groups, nil, zap.NewNop())
	c := DrainCluster{ID: "c1", Scope: scope, Ops: ops}

	p, err := s.Preview(context.Background(), c, "n1")
	if err != nil || !p.CanSurge || p.NodeGroup != "dev-workers" {
		t.Fatalf("preview = %+v, %v", p, err)
	}
	if _, err := s.Start(context.Background(), c, req("n1")); !errors.Is(err, ErrRefused) {
		t.Fatalf("without surge: err = %v, want refused", err)
	}
	r := req("n1")
	r.Surge = true
	d, err := s.Start(context.Background(), c, r)
	if err != nil {
		t.Fatal(err)
	}
	done := waitDone(t, s, d.ID)
	if done.Status != entity.DrainSucceeded {
		t.Fatalf("status = %s (%s)", done.Status, done.Message)
	}
	if g := prov.groups["dev-workers"]; g.Desired != 7 {
		t.Errorf("desired = %d, want 7 after replace-first", g.Desired)
	}
}

func TestDrainReplaceFirstAtMaxFailsWithoutDraining(t *testing.T) {
	prov := workers()
	prov.groups["dev-workers"].Desired = 9
	groups := NewNodeGroupService([]port.NodeGroupProvider{prov}, 10, nil, zap.NewNop())
	ops := &fakeOps{facts: healthyFacts()}
	s := NewDrainService(fastSettings(), groups, nil, zap.NewNop())
	r := req("n1")
	r.Surge = true
	d, err := s.Start(context.Background(), DrainCluster{ID: "c1", Scope: scope, Ops: ops}, r)
	if err != nil {
		t.Fatal(err)
	}
	done := waitDone(t, s, d.ID)
	if done.Status != entity.DrainFailed || ops.cordoned["n1"] {
		t.Fatalf("status = %s, cordoned = %v; want failed without touching the node", done.Status, ops.cordoned["n1"])
	}
}

// --- node groups ---

func ip(i int) *int { return &i }

func TestResizeRules(t *testing.T) {
	cases := []struct {
		name   string
		change entity.SizeChange
		reason string
		ok     bool
	}{
		{"no reason", entity.SizeChange{Max: ip(8)}, "", false},
		{"nothing to change", entity.SizeChange{}, "x", false},
		{"negative min", entity.SizeChange{Min: ip(-1)}, "x", false},
		{"min above max", entity.SizeChange{Min: ip(10), Max: ip(9)}, "x", false},
		{"max above ceiling", entity.SizeChange{Max: ip(11)}, "x", false},
		{"desired outside range", entity.SizeChange{Desired: ip(12)}, "x", false},
		{"raise max", entity.SizeChange{Max: ip(10)}, "more headroom", true},
		{"set min", entity.SizeChange{Min: ip(2)}, "keep two warm", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := workers()
			log := &memLog{}
			g := NewNodeGroupService([]port.NodeGroupProvider{prov}, 10, log, zap.NewNop())
			_, err := g.Resize(context.Background(), scope, "dev-workers", ResizeRequest{Change: tc.change, Actor: "a", Reason: tc.reason})
			if tc.ok != (err == nil) {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if !tc.ok && !IsValidation(err) {
				t.Errorf("err = %v, want a validation error", err)
			}
			if tc.ok && (len(prov.changes) != 1 || len(log.actions()) != 1) {
				t.Errorf("changes %v, audit %v", prov.changes, log.actions())
			}
			if !tc.ok && len(prov.changes) != 0 {
				t.Errorf("an invalid change reached the provider: %v", prov.changes)
			}
		})
	}
}

func TestResizeRefusesLockedGroups(t *testing.T) {
	prov := workers()
	prov.groups["dev-database"] = &entity.NodeGroup{ID: "dev-database", Name: "dev-database", Min: 0, Max: 1, Desired: 1, Current: 1,
		Protected: true, ProtectedReason: "it runs the database node"}
	prov.groups["dev-workers"].Name = "dev-workers"
	prov.groups["dev-workers"].LimitsManagedBy = "night-mode"
	log := &memLog{}
	g := NewNodeGroupService([]port.NodeGroupProvider{prov}, 10, log, zap.NewNop())
	ctx := context.Background()

	refused := []struct {
		group  string
		change entity.SizeChange
	}{
		{"dev-database", entity.SizeChange{Desired: ip(0)}},
		{"dev-database", entity.SizeChange{Max: ip(1)}}, // even a no-op: the group is read-only
		{"dev-workers", entity.SizeChange{Max: ip(8)}},
		{"dev-workers", entity.SizeChange{Min: ip(2)}},
	}
	for _, tc := range refused {
		_, err := g.Resize(ctx, scope, tc.group, ResizeRequest{Change: tc.change, Actor: "a", Reason: "testing the lock"})
		if !errors.Is(err, port.ErrLocked) {
			t.Errorf("%s %+v: err = %v, want ErrLocked", tc.group, tc.change, err)
		}
	}
	if len(prov.changes) != 0 || len(log.actions()) != 0 {
		t.Fatalf("a refused change reached the provider or the audit log: %v %v", prov.changes, log.actions())
	}

	// Desired on the worker group is still the page's to set, and min/max
	// sent unchanged alongside it are fine.
	if _, err := g.Resize(ctx, scope, "dev-workers", ResizeRequest{Change: entity.SizeChange{Desired: ip(7), Max: ip(9)}, Actor: "a", Reason: "one more"}); err != nil {
		t.Errorf("desired on a limits-managed group: %v", err)
	}
	if len(prov.changes) != 1 || prov.changes[0].Max != nil || prov.changes[0].Desired == nil {
		t.Errorf("provider got %+v; want desired only (an unchanged max must not be sent: IAM denies it)", prov.changes)
	}
	if _, err := g.Surge(ctx, scope, "dev-database", "a", "replace"); !errors.Is(err, port.ErrLocked) {
		t.Errorf("surge on the database group: err = %v, want ErrLocked", err)
	}
}

func TestResizeWarnings(t *testing.T) {
	prov := workers()
	g := NewNodeGroupService([]port.NodeGroupProvider{prov}, 10, nil, zap.NewNop())
	res, err := g.Resize(context.Background(), scope, "dev-workers", ResizeRequest{
		Change: entity.SizeChange{Min: ip(1), Desired: ip(4)}, Actor: "a", Reason: "shrink for the night",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(res.Warnings, " | ")
	for _, want := range []string{"2 instance(s) will be terminated", "cluster autoscaler", "Terraform"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings %q lack %q", joined, want)
		}
	}
}

func TestResizeRecordsProviderFailure(t *testing.T) {
	prov := workers()
	prov.setErr = port.ErrForbidden
	log := &memLog{}
	g := NewNodeGroupService([]port.NodeGroupProvider{prov}, 10, log, zap.NewNop())
	_, err := g.Resize(context.Background(), scope, "dev-workers", ResizeRequest{Change: entity.SizeChange{Max: ip(8)}, Actor: "a", Reason: "x"})
	if !errors.Is(err, port.ErrForbidden) {
		t.Fatalf("err = %v", err)
	}
	if a := log.actions(); len(a) != 1 || !strings.HasPrefix(a[0].Result, "error") {
		t.Errorf("audit = %+v, want the failed attempt recorded", a)
	}
}

func TestUnknownProvider(t *testing.T) {
	g := NewNodeGroupService(nil, 10, nil, zap.NewNop())
	if _, err := g.List(context.Background(), port.ClusterScope{ClusterID: "x", Provider: "azure"}); !errors.Is(err, port.ErrNotSupported) {
		t.Errorf("err = %v, want not supported", err)
	}
}
