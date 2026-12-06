package usecase

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

type fakeAPOps struct {
	mu      sync.Mutex
	nodes   []entity.NodeSummary
	pods    map[string][]entity.NodePod
	blocked map[string]bool // pods whose PDB blocks eviction
	evicted []string
	taints  map[string]bool // node -> pressure taint on
	deleted []string
	podDel  []string // pods deleted (evacuation)
}

func (f *fakeAPOps) List(context.Context) ([]entity.NodeSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]entity.NodeSummary, len(f.nodes))
	copy(out, f.nodes)
	for i := range out {
		out[i].TaintKeys = nil
		if f.taints[out[i].Name] {
			out[i].TaintKeys = []string{entity.PressureTaintKey}
		}
	}
	return out, nil
}
func (f *fakeAPOps) Pods(_ context.Context, node string) ([]entity.NodePod, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]entity.NodePod(nil), f.pods[node]...), nil
}
func (f *fakeAPOps) Evict(_ context.Context, ns, name string, _ *int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocked[ns+"/"+name] {
		return port.ErrEvictionBlocked
	}
	f.evicted = append(f.evicted, ns+"/"+name)
	return nil
}
func (f *fakeAPOps) SetTaint(_ context.Context, node, _, _ string, on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.taints == nil {
		f.taints = map[string]bool{}
	}
	f.taints[node] = on
	return nil
}
func (f *fakeAPOps) DeletePod(_ context.Context, ns, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.podDel = append(f.podDel, ns+"/"+name)
	return nil
}
func (f *fakeAPOps) DeleteNode(_ context.Context, node string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, node)
	return nil
}

const gib = int64(1 << 30)

func worker(name, instance string, usedFrac float64) entity.NodeSummary {
	used := int64(usedFrac * float64(3*gib))
	return entity.NodeSummary{Name: name, Roles: []string{"worker"}, Ready: true, InstanceID: instance,
		ReadyChangedAt: time.Now().Add(-24 * time.Hour),
		Memory:         entity.ResourceUse{Allocatable: 3 * gib, Used: &used}}
}

func down(n entity.NodeSummary, since time.Duration) entity.NodeSummary {
	n.Ready = false
	n.ReadyChangedAt = time.Now().Add(-since)
	return n
}

func pod(ns, name string, usedMi, requestMi int64) entity.NodePod {
	u := usedMi << 20
	return entity.NodePod{Namespace: ns, Name: name, Phase: "Running", OwnerKind: "ReplicaSet", MemoryUsed: &u, MemoryRequest: requestMi << 20}
}

func apCluster(ops *fakeAPOps) AutopilotCluster {
	return AutopilotCluster{ID: "c1", Scope: scope, Ops: ops}
}

func groupsWith(prov *fakeProvider, log *memLog) *NodeGroupService {
	return NewNodeGroupService([]port.NodeGroupProvider{prov}, 10, log, zap.NewNop())
}

func TestRepairReplacesANodeNotReadyTooLong(t *testing.T) {
	prov := workers() // dev-workers holds i-1 and i-2
	log := &memLog{}
	ops := &fakeAPOps{nodes: []entity.NodeSummary{
		down(worker("w1", "i-1", 0.5), 6*time.Minute),
		worker("w2", "i-2", 0.5), worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5),
		{Name: "cp", Roles: []string{"control-plane"}, Ready: true},
	}}
	ap := NewAutopilot(DefaultAutopilotSettings(), groupsWith(prov, log), log, SelfPod{}, zap.NewNop())
	ap.Tick(context.Background(), apCluster(ops))

	if len(prov.replaced) != 1 || prov.replaced[0] != "dev-workers/i-1" {
		t.Fatalf("replaced = %v, want dev-workers/i-1", prov.replaced)
	}
	if len(ops.deleted) != 1 || ops.deleted[0] != "w1" {
		t.Errorf("deleted nodes = %v, want w1", ops.deleted)
	}
	acts := log.actions()
	if len(acts) != 2 || acts[1].Action != "node.repair" || acts[1].Actor != AutopilotActor || !strings.HasPrefix(acts[1].Result, "ok") {
		t.Errorf("audit = %+v", acts)
	}

	// The next pass doesn't replace it again.
	ap.Tick(context.Background(), apCluster(ops))
	if len(prov.replaced) != 1 {
		t.Errorf("replaced twice: %v", prov.replaced)
	}
}

func TestRepairWaitsAndRefusesWhenItLooksClusterWide(t *testing.T) {
	prov := workers()
	ap := NewAutopilot(DefaultAutopilotSettings(), groupsWith(prov, nil), nil, SelfPod{}, zap.NewNop())

	// NotReady for only 2 minutes: too soon.
	ops := &fakeAPOps{nodes: []entity.NodeSummary{down(worker("w1", "i-1", 0.5), 2*time.Minute), worker("w2", "i-2", 0.5)}}
	ap.Tick(context.Background(), apCluster(ops))
	if len(prov.replaced) != 0 {
		t.Fatalf("replaced a node down for 2 minutes: %v", prov.replaced)
	}

	// 2 of 5 workers down (40% > 20%): cluster-wide, replace nothing.
	ops = &fakeAPOps{nodes: []entity.NodeSummary{
		down(worker("w1", "i-1", 0.5), time.Hour), down(worker("w2", "i-2", 0.5), time.Hour),
		worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5),
	}}
	ap.Tick(context.Background(), apCluster(ops))
	if len(prov.replaced) != 0 {
		t.Fatalf("replaced during a cluster-wide outage: %v", prov.replaced)
	}
}

func TestRepairNeverTouchesProtectedNodesOrGroups(t *testing.T) {
	prov := workers()
	prov.groups["dev-database"] = &entity.NodeGroup{ID: "dev-database", Name: "dev-database", Min: 0, Max: 1, Desired: 1,
		Protected: true, ProtectedReason: "it runs the database node", Instances: []entity.NodeGroupInstance{{ID: "i-db"}}}
	log := &memLog{}
	ap := NewAutopilot(DefaultAutopilotSettings(), groupsWith(prov, log), log, SelfPod{}, zap.NewNop())

	db := down(worker("db", "i-db", 0.5), time.Hour)
	ops := &fakeAPOps{nodes: []entity.NodeSummary{db, worker("w2", "i-2", 0.5), worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5)}}
	ap.Tick(context.Background(), apCluster(ops))
	if len(prov.replaced) != 0 || len(ops.deleted) != 0 {
		t.Fatalf("touched the database node: replaced %v, deleted %v", prov.replaced, ops.deleted)
	}
	if a := log.actions(); len(a) != 1 || a[0].Result != "skipped" || !strings.Contains(a[0].Reason, "protected") {
		t.Errorf("audit = %+v, want one skipped record", a)
	}
	// Logged once, not every 30 seconds.
	ap.Tick(context.Background(), apCluster(ops))
	if a := log.actions(); len(a) != 1 {
		t.Errorf("refusal recorded %d times", len(a))
	}
}

func TestReliefTaintsAndEvictsTheBiggestOverUsersFirst(t *testing.T) {
	log := &memLog{}
	ops := &fakeAPOps{
		nodes: []entity.NodeSummary{worker("w1", "i-1", 0.95), worker("w2", "i-2", 0.40)},
		pods: map[string][]entity.NodePod{"w1": {
			pod("a", "fits-its-request", 300, 300),
			pod("a", "overuser", 900, 100),     // 800Mi over its request
			pod("a", "pdb-blocked", 1200, 100), // even more over, but its PDB blocks
			pod("kube-system", "coredns", 2000, 70),
			{Namespace: "a", Name: "ds", Phase: "Running", DaemonSet: true, OwnerKind: "DaemonSet", MemoryUsed: new(int64)},
		}},
		blocked: map[string]bool{"a/pdb-blocked": true},
	}
	ap := NewAutopilot(DefaultAutopilotSettings(), nil, log, SelfPod{}, zap.NewNop())

	// First high reading: no action yet (needs 2 in a row).
	ap.Tick(context.Background(), apCluster(ops))
	if ops.taints["w1"] || len(ops.evicted) != 0 {
		t.Fatalf("acted on a single reading: taints %v, evicted %v", ops.taints, ops.evicted)
	}
	ap.Tick(context.Background(), apCluster(ops))
	if !ops.taints["w1"] {
		t.Fatal("hot node not tainted")
	}
	if ops.taints["w2"] {
		t.Error("tainted a calm node")
	}
	// 95% of 3Gi = 2918Mi; target 80% = 2458Mi. Evicting the 900Mi over-user
	// brings it under target, so one eviction is enough. coredns is in
	// kube-system and the blocked pod's PDB refuses.
	if len(ops.evicted) != 1 || ops.evicted[0] != "a/overuser" {
		t.Fatalf("evicted %v, want only a/overuser", ops.evicted)
	}
	var kinds []string
	for _, a := range log.actions() {
		kinds = append(kinds, a.Action)
	}
	if strings.Join(kinds, ",") != "node.pressure,node.pressure.evict" {
		t.Errorf("audit actions = %v", kinds)
	}
}

func TestReliefHonoursTheEvictionBudget(t *testing.T) {
	var pods []entity.NodePod
	for _, n := range []string{"p1", "p2", "p3", "p4", "p5"} {
		pods = append(pods, pod("a", n, 100, 10)) // small: none brings it under target alone
	}
	ops := &fakeAPOps{nodes: []entity.NodeSummary{worker("w1", "i-1", 0.99)}, pods: map[string][]entity.NodePod{"w1": pods}}
	ap := NewAutopilot(DefaultAutopilotSettings(), nil, nil, SelfPod{}, zap.NewNop())
	for i := 0; i < 5; i++ {
		ap.Tick(context.Background(), apCluster(ops))
	}
	if len(ops.evicted) != 3 {
		t.Errorf("evicted %d pods in one window, want the budget of 3", len(ops.evicted))
	}
}

func TestReliefRemovesTheTaintOnceCalm(t *testing.T) {
	ops := &fakeAPOps{nodes: []entity.NodeSummary{worker("w1", "i-1", 0.50)}, taints: map[string]bool{"w1": true}}
	s := DefaultAutopilotSettings()
	ap := NewAutopilot(s, nil, nil, SelfPod{}, zap.NewNop())
	clock := time.Now()
	ap.now = func() time.Time { return clock }

	ap.Tick(context.Background(), apCluster(ops))
	if !ops.taints["w1"] {
		t.Fatal("untainted on the first calm reading")
	}
	clock = clock.Add(s.ClearAfter + time.Second)
	ap.Tick(context.Background(), apCluster(ops))
	if ops.taints["w1"] {
		t.Error("still tainted after staying calm")
	}
}

func TestReliefSkipsProtectedNodesAndItsOwnPod(t *testing.T) {
	db := worker("db", "i-db", 0.99)
	db.Protected = "dedicated node (kubeopera.io/dedicated=database)"
	ops := &fakeAPOps{
		nodes: []entity.NodeSummary{db, worker("w1", "i-1", 0.99)},
		pods: map[string][]entity.NodePod{
			"db": {pod("x", "big", 2000, 10)},
			"w1": {pod("kubeopera-core", "nodes-manager-abc", 2000, 10)},
		},
	}
	ap := NewAutopilot(DefaultAutopilotSettings(), nil, nil, SelfPod{Namespace: "kubeopera-core", Name: "nodes-manager-abc"}, zap.NewNop())
	ap.Tick(context.Background(), apCluster(ops))
	ap.Tick(context.Background(), apCluster(ops))
	if ops.taints["db"] {
		t.Error("tainted the dedicated database node")
	}
	if len(ops.evicted) != 0 {
		t.Errorf("evicted %v; want nothing (protected node, own pod)", ops.evicted)
	}
}

func TestRepairBacksOffAfterAFailedReplacement(t *testing.T) {
	prov := workers()
	prov.setErr = errors.New("not authorized")
	log := &memLog{}
	ops := &fakeAPOps{nodes: []entity.NodeSummary{
		down(worker("w1", "i-1", 0.5), 6*time.Minute),
		worker("w2", "i-2", 0.5), worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5),
	}}
	s := DefaultAutopilotSettings()
	ap := NewAutopilot(s, groupsWith(prov, log), log, SelfPod{}, zap.NewNop())
	clock := time.Now()
	ap.now = func() time.Time { return clock }

	repairs := func() int {
		n := 0
		for _, a := range log.actions() {
			if a.Action == "node.repair" {
				n++
			}
		}
		return n
	}
	for i := 0; i < 10; i++ { // 5 minutes of 30-second passes
		ap.Tick(context.Background(), apCluster(ops))
		clock = clock.Add(30 * time.Second)
	}
	if got := repairs(); got != 1 {
		t.Fatalf("failed replacement recorded %d times in 5 minutes, want 1", got)
	}

	// After the repair interval it tries again, and succeeds now.
	prov.setErr = nil
	clock = clock.Add(s.RepairEvery)
	ap.Tick(context.Background(), apCluster(ops))
	if len(prov.replaced) != 1 || repairs() != 2 {
		t.Errorf("replaced %v, %d repair records; want a retry after the interval", prov.replaced, repairs())
	}
}

func TestEvacuateMovesDeploymentPodsOffANotReadyNodeOnce(t *testing.T) {
	sts := pod("monitoring", "prometheus-0", 500, 500)
	sts.OwnerKind = "StatefulSet"
	ds := pod("kube-system", "kube-proxy-x", 50, 50)
	ds.OwnerKind, ds.DaemonSet = "DaemonSet", true
	log := &memLog{}
	ops := &fakeAPOps{
		nodes: []entity.NodeSummary{
			down(worker("w1", "i-1", 0.5), 70*time.Second),
			worker("w2", "i-2", 0.5), worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5),
		},
		pods: map[string][]entity.NodePod{"w1": {pod("kubeopera-core", "authapi-abc", 60, 32), sts, ds}},
	}
	ap := NewAutopilot(DefaultAutopilotSettings(), groupsWith(workers(), log), log, SelfPod{}, zap.NewNop())
	ap.Tick(context.Background(), apCluster(ops))

	if strings.Join(ops.podDel, ",") != "kubeopera-core/authapi-abc" {
		t.Fatalf("deleted pods %v, want only the Deployment pod", ops.podDel)
	}
	acts := log.actions()
	if len(acts) != 1 || acts[0].Action != "node.evacuate" || !strings.Contains(acts[0].Result, "monitoring/prometheus-0") {
		t.Errorf("audit = %+v", acts)
	}
	// Not repaired yet (that waits for RepairAfter), and not evacuated twice.
	ap.Tick(context.Background(), apCluster(ops))
	if len(ops.podDel) != 1 || len(ops.deleted) != 0 {
		t.Errorf("second pass: deleted pods %v, nodes %v", ops.podDel, ops.deleted)
	}
}

func TestEvacuateWaitsAndSkipsClusterWideAndProtected(t *testing.T) {
	p := map[string][]entity.NodePod{
		"w1": {pod("a", "x", 10, 10)}, "w2": {pod("a", "y", 10, 10)}, "db": {pod("a", "z", 10, 10)},
	}
	ap := NewAutopilot(DefaultAutopilotSettings(), nil, nil, SelfPod{}, zap.NewNop())

	// NotReady for 30 seconds: too soon.
	ops := &fakeAPOps{pods: p, nodes: []entity.NodeSummary{down(worker("w1", "i-1", 0.5), 30*time.Second), worker("w2", "i-2", 0.5)}}
	ap.Tick(context.Background(), apCluster(ops))
	if len(ops.podDel) != 0 {
		t.Fatalf("evacuated after 30s: %v", ops.podDel)
	}

	// 2 of 5 down: cluster-wide, leave everything.
	ops = &fakeAPOps{pods: p, nodes: []entity.NodeSummary{
		down(worker("w1", "i-1", 0.5), time.Hour), down(worker("w2", "i-2", 0.5), time.Hour),
		worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5),
	}}
	ap.Tick(context.Background(), apCluster(ops))
	if len(ops.podDel) != 0 {
		t.Fatalf("evacuated during a cluster-wide outage: %v", ops.podDel)
	}

	// The dedicated database node is never evacuated.
	db := down(worker("db", "i-db", 0.5), time.Hour)
	db.Protected = "dedicated node"
	ops = &fakeAPOps{pods: p, nodes: []entity.NodeSummary{db, worker("w2", "i-2", 0.5), worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5)}}
	ap.Tick(context.Background(), apCluster(ops))
	if len(ops.podDel) != 0 {
		t.Errorf("evacuated the protected node: %v", ops.podDel)
	}
}

type fakeKarpenter struct {
	claims   map[string]string // node -> NodeClaim
	replaced []string
	err      error
}

func (f *fakeKarpenter) ReplaceDeadNode(_ context.Context, node string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.replaced = append(f.replaced, node)
	return f.claims[node], nil
}

func TestAutopilotEvacuatesAndRepairsKarpenterNodes(t *testing.T) {
	prov := workers()
	log := &memLog{}
	kn := down(worker("k1", "i-k1", 0.5), 4*time.Minute)
	kn.KarpenterPool = "web"
	ops := &fakeAPOps{
		nodes: []entity.NodeSummary{kn, worker("w2", "i-2", 0.5), worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5)},
		pods:  map[string][]entity.NodePod{"k1": {pod("a", "x", 10, 10)}},
	}
	karp := &fakeKarpenter{claims: map[string]string{"k1": "web-abc"}}
	c := apCluster(ops)
	c.Karpenter = karp
	ap := NewAutopilot(DefaultAutopilotSettings(), groupsWith(prov, log), log, SelfPod{}, zap.NewNop())
	ap.Tick(context.Background(), c)

	if len(ops.podDel) != 1 {
		t.Errorf("Karpenter node not evacuated: pods %v", ops.podDel)
	}
	if !reflect.DeepEqual(karp.replaced, []string{"k1"}) {
		t.Errorf("Karpenter repair = %v, want k1", karp.replaced)
	}
	if len(prov.replaced) != 0 || len(ops.deleted) != 0 {
		t.Errorf("went through the node group too: replaced %v, nodes deleted %v", prov.replaced, ops.deleted)
	}
	var repair *entity.NodeAction
	for _, a := range log.actions() {
		if a.Action == "node.repair" {
			a := a
			repair = &a
		}
	}
	if repair == nil || !strings.Contains(repair.Result, "NodeClaim web-abc deleted") || repair.Actor != AutopilotActor {
		t.Errorf("repair audit = %+v", repair)
	}

	// Not twice.
	ap.Tick(context.Background(), c)
	if len(karp.replaced) != 1 {
		t.Errorf("repaired twice: %v", karp.replaced)
	}
}

func TestAutopilotKarpenterRepairRefusals(t *testing.T) {
	kn := down(worker("k1", "i-k1", 0.5), 4*time.Minute)
	kn.KarpenterPool = "web"
	nodes := []entity.NodeSummary{kn, worker("w2", "i-2", 0.5), worker("w3", "i-3", 0.5), worker("w4", "i-4", 0.5), worker("w5", "i-5", 0.5)}

	// Karpenter unreachable: refused once, recorded, nothing replaced.
	log := &memLog{}
	ap := NewAutopilot(DefaultAutopilotSettings(), groupsWith(workers(), log), log, SelfPod{}, zap.NewNop())
	ap.Tick(context.Background(), apCluster(&fakeAPOps{nodes: nodes}))
	acts := log.actions()
	if len(acts) != 1 || acts[0].Result != "skipped" || !strings.Contains(acts[0].Reason, "isn't reachable") {
		t.Errorf("unreachable: audit %+v", acts)
	}

	// Deferring to Karpenter: evacuated, but repair left to Karpenter.
	s := DefaultAutopilotSettings()
	s.DeferToKarpenter = true
	karp := &fakeKarpenter{claims: map[string]string{"k1": "web-abc"}}
	ops := &fakeAPOps{nodes: nodes, pods: map[string][]entity.NodePod{"k1": {pod("a", "x", 10, 10)}}}
	c := apCluster(ops)
	c.Karpenter = karp
	ap = NewAutopilot(s, groupsWith(workers(), &memLog{}), &memLog{}, SelfPod{}, zap.NewNop())
	ap.Tick(context.Background(), c)
	if len(karp.replaced) != 0 || len(ops.podDel) != 1 {
		t.Errorf("defer: replaced %v, evacuated %v", karp.replaced, ops.podDel)
	}

	// A failed hand-back is retried only after RepairEvery.
	log = &memLog{}
	karp = &fakeKarpenter{err: errors.New("boom")}
	c = apCluster(&fakeAPOps{nodes: nodes})
	c.Karpenter = karp
	ap = NewAutopilot(DefaultAutopilotSettings(), groupsWith(workers(), log), log, SelfPod{}, zap.NewNop())
	ap.Tick(context.Background(), c)
	ap.Tick(context.Background(), c)
	if n := len(log.actions()); n != 1 || !strings.HasPrefix(log.actions()[0].Result, "error: boom") {
		t.Errorf("failure audit = %+v", log.actions())
	}
}
