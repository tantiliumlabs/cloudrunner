package usecase

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// AutopilotActor is the actor recorded for the autopilot's own actions.
const AutopilotActor = "nodes-manager/autopilot"

// AutopilotSettings tune the autopilot. Three behaviours, each with its own
// switch:
//
//   - Evacuate: a worker that has been NotReady for EvacuateAfter has its
//     Deployment pods deleted so their ReplicaSets start replacements on
//     healthy nodes at once, instead of after Kubernetes' default 5-minute
//     wait for an unreachable node. StatefulSet, DaemonSet and bare pods
//     are left alone: a node that is only cut off from the network could
//     still be running them, and two copies of a database must never run.
//   - Repair: a worker that has been NotReady for RepairAfter is replaced
//     through its node group (the cloud terminates it and launches a new
//     one), and its Node object is removed so its pods are cleaned up. A
//     node Karpenter launched is handed back to Karpenter instead: its
//     NodeClaim is deleted with a drain deadline of now, so Karpenter
//     terminates it and buys capacity for anything still waiting.
//   - Relief: a worker whose real memory use (metrics-server) stays at or
//     above MemoryHigh is tainted so nothing new lands there, and pods
//     using the most memory beyond their requests are evicted (honouring
//     PodDisruptionBudgets) until it is projected under MemoryTarget. The
//     taint comes off once use has stayed under MemoryLow for ClearAfter.
//     Evicted pods go Pending if nothing has room, and the cluster
//     autoscaler adds a node for them.
type AutopilotSettings struct {
	EvacuateEnabled bool
	EvacuateAfter   time.Duration // NotReady for this long

	RepairEnabled bool
	RepairAfter   time.Duration // NotReady for this long
	RepairEvery   time.Duration // at most one repair per cluster in this window; also the wait before retrying a node whose replacement failed
	// MaxUnhealthy: when more than this fraction of workers is NotReady
	// at once, the problem is cluster-wide (network, control plane), so
	// nothing is evacuated or replaced. At least one node may always be.
	MaxUnhealthy float64

	ReliefEnabled    bool
	MemoryHigh       float64 // fraction of allocatable
	MemoryTarget     float64
	MemoryLow        float64
	HighSamples      int // consecutive high readings before acting
	ClearAfter       time.Duration
	EvictionsPerNode int // per EvictionWindow
	EvictionWindow   time.Duration
	// SkipNamespaces are never evicted from (cluster plumbing).
	SkipNamespaces []string

	// DeferToKarpenter leaves repair of nodes Karpenter launched (label
	// karpenter.sh/nodepool) to Karpenter's own node repair. Off by default:
	// Karpenter's AWS provider waits a fixed 30 minutes of NotReady before
	// it repairs, far too long. Evacuation and memory relief cover Karpenter
	// nodes either way; Karpenter has neither.
	DeferToKarpenter bool
}

// DefaultAutopilotSettings are the defaults for a dev/test cluster.
func DefaultAutopilotSettings() AutopilotSettings {
	return AutopilotSettings{
		EvacuateEnabled: true, EvacuateAfter: time.Minute,
		RepairEnabled: true, RepairAfter: 3 * time.Minute, RepairEvery: 10 * time.Minute, MaxUnhealthy: 0.2,
		ReliefEnabled: true, MemoryHigh: 0.90, MemoryTarget: 0.80, MemoryLow: 0.75, HighSamples: 2,
		ClearAfter: 5 * time.Minute, EvictionsPerNode: 3, EvictionWindow: 10 * time.Minute,
		SkipNamespaces:   []string{"kube-system", "kube-public", "kube-node-lease", "flux-system", "sealed-secrets", "database"},
		DeferToKarpenter: false,
	}
}

// AutopilotOps is what the autopilot needs from a cluster's Kubernetes API.
type AutopilotOps interface {
	List(ctx context.Context) ([]entity.NodeSummary, error)
	Pods(ctx context.Context, node string) ([]entity.NodePod, error)
	Evict(ctx context.Context, namespace, name string, graceSeconds *int64) error
	DeletePod(ctx context.Context, namespace, name string) error
	SetTaint(ctx context.Context, node, key, value string, on bool) error
	DeleteNode(ctx context.Context, node string) error
}

// KarpenterRepair hands a dead Karpenter node back to Karpenter.
type KarpenterRepair interface {
	// ReplaceDeadNode deletes the node's NodeClaim with a drain deadline of
	// now and returns its name ("" when no NodeClaim owns the node).
	ReplaceDeadNode(ctx context.Context, node string) (string, error)
}

// AutopilotCluster is one cluster the autopilot looks after.
type AutopilotCluster struct {
	ID        string
	Scope     port.ClusterScope
	Ops       AutopilotOps
	Karpenter KarpenterRepair // nil: Karpenter isn't reachable on this cluster
}

type nodeState struct {
	high      int       // consecutive high readings
	lowSince  time.Time // first low reading of the current low streak
	evictions []time.Time
}

// Autopilot keeps nodes healthy without anyone opening a pull request.
type Autopilot struct {
	settings AutopilotSettings
	groups   *NodeGroupService // nil: no repair
	actions  port.ActionLog    // nil: log only
	self     SelfPod
	log      *zap.Logger
	now      func() time.Time

	mu        sync.Mutex
	state     map[string]map[string]*nodeState // cluster -> node -> state
	repairAt  map[string]time.Time             // cluster -> last repair
	repaired  map[string]time.Time             // cluster/node -> when
	failed    map[string]time.Time             // cluster/node -> last failed replacement
	refused   map[string]bool                  // cluster/node -> already logged a refusal
	evacuated map[string]time.Time             // cluster/node -> the NotReady episode (ReadyChangedAt) already evacuated
}

func NewAutopilot(settings AutopilotSettings, groups *NodeGroupService, actions port.ActionLog, self SelfPod, log *zap.Logger) *Autopilot {
	return &Autopilot{
		settings: settings, groups: groups, actions: actions, self: self, log: log, now: time.Now,
		state: map[string]map[string]*nodeState{}, repairAt: map[string]time.Time{},
		repaired: map[string]time.Time{}, failed: map[string]time.Time{}, refused: map[string]bool{},
		evacuated: map[string]time.Time{},
	}
}

// Settings returns the active settings.
func (a *Autopilot) Settings() AutopilotSettings { return a.settings }

// Tick runs one pass over a cluster.
func (a *Autopilot) Tick(ctx context.Context, c AutopilotCluster) {
	nodes, err := c.Ops.List(ctx)
	if err != nil {
		a.log.Warn("autopilot: listing nodes failed", zap.String("cluster", c.ID), zap.Error(err))
		return
	}
	workers := make([]entity.NodeSummary, 0, len(nodes))
	for _, n := range nodes {
		if !isControlPlaneRole(n.Roles) {
			workers = append(workers, n)
		}
	}
	if a.settings.EvacuateEnabled {
		a.evacuate(ctx, c, workers)
	}
	if a.settings.RepairEnabled {
		a.repair(ctx, c, workers)
	}
	if a.settings.ReliefEnabled {
		a.relieve(ctx, c, workers)
	}
	a.forgetGone(c.ID, workers)
}

// notReadyFor returns the workers NotReady for at least d, or nil when
// more of them are down than MaxUnhealthy allows (a cluster-wide problem,
// where acting on every node would only make it worse).
func (a *Autopilot) notReadyFor(c AutopilotCluster, workers []entity.NodeSummary, d time.Duration, what string) []entity.NodeSummary {
	now := a.now()
	var down []entity.NodeSummary
	for _, n := range workers {
		if !n.Ready && !n.ReadyChangedAt.IsZero() && now.Sub(n.ReadyChangedAt) >= d {
			down = append(down, n)
		}
	}
	allowed := int(math.Floor(a.settings.MaxUnhealthy * float64(len(workers))))
	if allowed < 1 {
		allowed = 1
	}
	if len(down) > allowed {
		a.log.Warn("autopilot: too many workers are NotReady at once; not "+what+" any (looks cluster-wide)",
			zap.String("cluster", c.ID), zap.Int("not_ready", len(down)), zap.Int("workers", len(workers)))
		return nil
	}
	return down
}

// --- evacuate ---

// evacuate deletes the Deployment pods on workers NotReady for
// EvacuateAfter, once per NotReady episode, so replacements start on
// healthy nodes within about a minute. Pods are deleted, not evicted: they
// are already down, and a PodDisruptionBudget would only keep them down.
func (a *Autopilot) evacuate(ctx context.Context, c AutopilotCluster, workers []entity.NodeSummary) {
	for _, n := range a.notReadyFor(c, workers, a.settings.EvacuateAfter, "evacuating") {
		if n.Protected != "" {
			continue
		}
		key := c.ID + "/" + n.Name
		a.mu.Lock()
		done := a.evacuated[key].Equal(n.ReadyChangedAt)
		a.mu.Unlock()
		if done {
			continue
		}
		pods, err := c.Ops.Pods(ctx, n.Name)
		if err != nil {
			a.log.Warn("autopilot: listing pods on NotReady node failed", zap.String("node", n.Name), zap.Error(err))
			continue
		}
		var moved, left []string
		failed := false
		for _, p := range pods {
			if p.OwnerKind != "ReplicaSet" || p.Mirror || p.DaemonSet {
				if !p.DaemonSet && !p.Mirror {
					left = append(left, p.Namespace+"/"+p.Name)
				}
				continue
			}
			if err := c.Ops.DeletePod(ctx, p.Namespace, p.Name); err != nil && !errors.Is(err, port.ErrPodGone) {
				a.log.Warn("autopilot: deleting pod on NotReady node failed", zap.String("pod", p.Namespace+"/"+p.Name), zap.Error(err))
				failed = true
				continue
			}
			moved = append(moved, p.Namespace+"/"+p.Name)
		}
		if failed {
			continue // try the rest again next pass
		}
		a.mu.Lock()
		a.evacuated[key] = n.ReadyChangedAt
		a.mu.Unlock()
		if len(moved) == 0 {
			continue
		}
		down := a.now().Sub(n.ReadyChangedAt).Round(time.Second)
		result := fmt.Sprintf("restarted %d Deployment pod(s) elsewhere", len(moved))
		if len(left) > 0 {
			result += fmt.Sprintf("; left %d StatefulSet/other pod(s) for the node's replacement: %s", len(left), strings.Join(left, ", "))
		}
		a.log.Info("autopilot: evacuated NotReady node", zap.String("cluster", c.ID), zap.String("node", n.Name),
			zap.Int("pods", len(moved)), zap.Duration("not_ready_for", down))
		a.record(ctx, c.ID, n.Name, "node.evacuate", fmt.Sprintf("NotReady for %s", down), result)
	}
}

// --- repair ---

func (a *Autopilot) repair(ctx context.Context, c AutopilotCluster, workers []entity.NodeSummary) {
	now := a.now()
	down := a.notReadyFor(c, workers, a.settings.RepairAfter, "replacing")
	if len(down) == 0 {
		return
	}
	a.mu.Lock()
	last := a.repairAt[c.ID]
	a.mu.Unlock()
	if !last.IsZero() && now.Sub(last) < a.settings.RepairEvery {
		return
	}
	for _, n := range down {
		if a.karpenterOwns(n) {
			continue
		}
		key := c.ID + "/" + n.Name
		a.mu.Lock()
		at, done := a.repaired[key]
		failedAt, failed := a.failed[key]
		a.mu.Unlock()
		if done && now.Sub(at) < 30*time.Minute {
			continue // replaced already; its Node object may still be going away
		}
		if failed && now.Sub(failedAt) < a.settings.RepairEvery {
			continue // the last attempt failed; don't hammer the cloud API or the action log
		}
		if a.repairNode(ctx, c, n) {
			return // one per cycle
		}
	}
}

// repairNode replaces one NotReady node. Reports whether it acted.
func (a *Autopilot) repairNode(ctx context.Context, c AutopilotCluster, n entity.NodeSummary) bool {
	key := c.ID + "/" + n.Name
	refuse := func(why string) bool {
		a.mu.Lock()
		seen := a.refused[key]
		a.refused[key] = true
		a.mu.Unlock()
		if !seen {
			a.log.Warn("autopilot: NotReady node not replaced", zap.String("cluster", c.ID), zap.String("node", n.Name), zap.String("why", why))
			a.record(ctx, c.ID, n.Name, "node.repair", "not replaced: "+why, "skipped")
		}
		return false
	}
	if n.Protected != "" {
		return refuse(n.Protected)
	}
	if n.KarpenterPool != "" {
		return a.repairKarpenterNode(ctx, c, n, refuse)
	}
	if a.groups == nil {
		return refuse("node groups are not configured")
	}
	if n.InstanceID == "" {
		return refuse("no cloud instance ID")
	}
	group := a.groups.GroupOfInstance(ctx, c.Scope, n.InstanceID)
	if group == "" {
		return refuse("its instance isn't in a node group this service manages")
	}
	down := a.now().Sub(n.ReadyChangedAt).Round(time.Second)
	reason := fmt.Sprintf("NotReady for %s", down)
	err := a.groups.ReplaceInstance(ctx, c.Scope, group, n.InstanceID, AutopilotActor, reason)
	if errors.Is(err, port.ErrLocked) {
		return refuse(err.Error())
	}
	if err != nil {
		a.mu.Lock()
		a.failed[key] = a.now()
		a.mu.Unlock()
		a.log.Warn("autopilot: replacing NotReady node failed; retrying after the repair interval",
			zap.String("cluster", c.ID), zap.String("node", n.Name), zap.Duration("retry_in", a.settings.RepairEvery), zap.String("error", err.Error()))
		a.record(ctx, c.ID, n.Name, "node.repair", reason, "error: "+err.Error()+fmt.Sprintf(" (retrying in %s)", a.settings.RepairEvery))
		return false
	}
	now := a.now()
	a.mu.Lock()
	a.repairAt[c.ID] = now
	a.repaired[key] = now
	a.mu.Unlock()
	result := "ok: instance " + n.InstanceID + " in " + group + " is being replaced"
	if derr := c.Ops.DeleteNode(ctx, n.Name); derr != nil {
		result += "; removing the Node object failed: " + derr.Error()
	}
	a.log.Info("autopilot: replaced NotReady node", zap.String("cluster", c.ID), zap.String("node", n.Name),
		zap.String("instance", n.InstanceID), zap.String("node_group", group), zap.Duration("not_ready_for", down))
	a.record(ctx, c.ID, n.Name, "node.repair", reason, result)
	return true
}

// repairKarpenterNode hands a dead Karpenter node back to Karpenter by
// deleting its NodeClaim. Reports whether it acted.
func (a *Autopilot) repairKarpenterNode(ctx context.Context, c AutopilotCluster, n entity.NodeSummary, refuse func(string) bool) bool {
	key := c.ID + "/" + n.Name
	if c.Karpenter == nil {
		return refuse("Karpenter launched it, but Karpenter isn't reachable on this cluster")
	}
	down := a.now().Sub(n.ReadyChangedAt).Round(time.Second)
	reason := fmt.Sprintf("NotReady for %s", down)
	claim, err := c.Karpenter.ReplaceDeadNode(ctx, n.Name)
	if err != nil {
		a.mu.Lock()
		a.failed[key] = a.now()
		a.mu.Unlock()
		a.log.Warn("autopilot: handing NotReady node back to Karpenter failed; retrying after the repair interval",
			zap.String("cluster", c.ID), zap.String("node", n.Name), zap.String("error", err.Error()))
		a.record(ctx, c.ID, n.Name, "node.repair", reason, "error: "+err.Error()+fmt.Sprintf(" (retrying in %s)", a.settings.RepairEvery))
		return false
	}
	if claim == "" {
		return refuse("Karpenter launched it, but no NodeClaim owns it")
	}
	now := a.now()
	a.mu.Lock()
	a.repairAt[c.ID] = now
	a.repaired[key] = now
	a.mu.Unlock()
	a.log.Info("autopilot: handed NotReady node back to Karpenter", zap.String("cluster", c.ID), zap.String("node", n.Name),
		zap.String("nodeclaim", claim), zap.String("node_pool", n.KarpenterPool), zap.Duration("not_ready_for", down))
	a.record(ctx, c.ID, n.Name, "node.repair", reason, "ok: NodeClaim "+claim+" deleted; Karpenter terminates the instance and replaces the capacity")
	return true
}

// --- relief ---

func (a *Autopilot) relieve(ctx context.Context, c AutopilotCluster, workers []entity.NodeSummary) {
	now := a.now()
	for _, n := range workers {
		if !n.Ready || n.Protected != "" || n.Memory.Used == nil || n.Memory.Allocatable <= 0 {
			continue
		}
		frac := float64(*n.Memory.Used) / float64(n.Memory.Allocatable)
		pressure := contains(n.Pressure, "MemoryPressure")
		tainted := contains(n.TaintKeys, entity.PressureTaintKey)
		st := a.nodeState(c.ID, n.Name)

		switch {
		case frac >= a.settings.MemoryHigh || pressure:
			a.mu.Lock()
			st.high++
			st.lowSince = time.Time{}
			high := st.high
			a.mu.Unlock()
			if high < a.settings.HighSamples && !pressure {
				continue
			}
			if !tainted {
				if err := c.Ops.SetTaint(ctx, n.Name, entity.PressureTaintKey, "memory", true); err != nil {
					a.log.Warn("autopilot: tainting node under memory pressure failed", zap.String("node", n.Name), zap.Error(err))
					continue
				}
				a.record(ctx, c.ID, n.Name, "node.pressure",
					fmt.Sprintf("memory use %.0f%% of allocatable", frac*100), "tainted "+entity.PressureTaintKey+":NoSchedule")
			}
			a.evictFrom(ctx, c, n, frac)
		case frac < a.settings.MemoryLow:
			a.mu.Lock()
			st.high = 0
			if st.lowSince.IsZero() {
				st.lowSince = now
			}
			calm := now.Sub(st.lowSince)
			a.mu.Unlock()
			if tainted && calm >= a.settings.ClearAfter {
				if err := c.Ops.SetTaint(ctx, n.Name, entity.PressureTaintKey, "", false); err != nil {
					a.log.Warn("autopilot: removing pressure taint failed", zap.String("node", n.Name), zap.Error(err))
					continue
				}
				a.record(ctx, c.ID, n.Name, "node.pressure",
					fmt.Sprintf("memory use %.0f%% for %s", frac*100, calm.Round(time.Second)), "untainted")
			}
		default:
			a.mu.Lock()
			st.high = 0
			st.lowSince = time.Time{}
			a.mu.Unlock()
		}
	}
}

// evictFrom evicts the pods that use the most memory beyond their requests
// until the node is projected under MemoryTarget, within the per-node
// eviction budget.
func (a *Autopilot) evictFrom(ctx context.Context, c AutopilotCluster, n entity.NodeSummary, frac float64) {
	st := a.nodeState(c.ID, n.Name)
	now := a.now()
	a.mu.Lock()
	recent := st.evictions[:0]
	for _, t := range st.evictions {
		if now.Sub(t) < a.settings.EvictionWindow {
			recent = append(recent, t)
		}
	}
	st.evictions = recent
	budget := a.settings.EvictionsPerNode - len(recent)
	a.mu.Unlock()
	if budget <= 0 {
		return
	}
	pods, err := c.Ops.Pods(ctx, n.Name)
	if err != nil {
		a.log.Warn("autopilot: listing pods failed", zap.String("node", n.Name), zap.Error(err))
		return
	}
	used := float64(*n.Memory.Used)
	target := a.settings.MemoryTarget * float64(n.Memory.Allocatable)
	for _, p := range a.evictionCandidates(pods) {
		if budget <= 0 || used <= target {
			return
		}
		err := c.Ops.Evict(ctx, p.Namespace, p.Name, nil)
		switch {
		case errors.Is(err, port.ErrPodGone):
			continue
		case errors.Is(err, port.ErrEvictionBlocked):
			continue // its PodDisruptionBudget allows no disruption now; try the next pod
		case err != nil:
			a.log.Warn("autopilot: eviction failed", zap.String("pod", p.Namespace+"/"+p.Name), zap.Error(err))
			continue
		}
		budget--
		used -= float64(*p.MemoryUsed)
		a.mu.Lock()
		st.evictions = append(st.evictions, a.now())
		a.mu.Unlock()
		a.record(ctx, c.ID, n.Name, "node.pressure.evict",
			fmt.Sprintf("memory use %.0f%% of allocatable; pod uses %s, requests %s", frac*100, mib(*p.MemoryUsed), mib(p.MemoryRequest)),
			"evicted "+p.Namespace+"/"+p.Name)
	}
}

// evictionCandidates are pods that can be moved, most memory beyond their
// request first: the ones the scheduler under-counts.
func (a *Autopilot) evictionCandidates(pods []entity.NodePod) []entity.NodePod {
	out := make([]entity.NodePod, 0, len(pods))
	for _, p := range pods {
		switch {
		case p.DaemonSet, p.Mirror, p.OwnerKind == "", p.MemoryUsed == nil, p.Phase != "Running":
			continue
		case contains(a.settings.SkipNamespaces, p.Namespace):
			continue
		case a.self.Name != "" && p.Namespace == a.self.Namespace && p.Name == a.self.Name:
			continue
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		oi, oj := *out[i].MemoryUsed-out[i].MemoryRequest, *out[j].MemoryUsed-out[j].MemoryRequest
		if oi != oj {
			return oi > oj
		}
		return *out[i].MemoryUsed > *out[j].MemoryUsed
	})
	return out
}

// --- helpers ---

// karpenterOwns reports whether Karpenter launched the node and the
// autopilot should leave its repair to Karpenter (DeferToKarpenter).
func (a *Autopilot) karpenterOwns(n entity.NodeSummary) bool {
	return a.settings.DeferToKarpenter && n.KarpenterPool != ""
}

func (a *Autopilot) nodeState(cluster, node string) *nodeState {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.state[cluster]
	if m == nil {
		m = map[string]*nodeState{}
		a.state[cluster] = m
	}
	st := m[node]
	if st == nil {
		st = &nodeState{}
		m[node] = st
	}
	return st
}

func (a *Autopilot) forgetGone(cluster string, workers []entity.NodeSummary) {
	present := map[string]bool{}
	for _, n := range workers {
		present[n.Name] = true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for name := range a.state[cluster] {
		if !present[name] {
			delete(a.state[cluster], name)
		}
	}
	for _, m := range []map[string]bool{a.refused} {
		for key := range m {
			if c, n, ok := strings.Cut(key, "/"); ok && c == cluster && !present[n] {
				delete(m, key)
			}
		}
	}
	for _, m := range []map[string]time.Time{a.failed, a.evacuated} {
		for key := range m {
			if c, n, ok := strings.Cut(key, "/"); ok && c == cluster && !present[n] {
				delete(m, key)
			}
		}
	}
}

func (a *Autopilot) record(ctx context.Context, cluster, target, action, reason, result string) {
	if a.actions == nil {
		return
	}
	act := &entity.NodeAction{Cluster: cluster, Target: target, Action: action, Actor: AutopilotActor,
		Reason: reason, Result: result, CreatedAt: a.now()}
	if err := a.actions.Record(ctx, act); err != nil {
		a.log.Debug("autopilot: recording action failed", zap.Error(err))
	}
}

func isControlPlaneRole(roles []string) bool {
	return contains(roles, "control-plane") || contains(roles, "master")
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func mib(b int64) string { return fmt.Sprintf("%dMi", b/(1<<20)) }
