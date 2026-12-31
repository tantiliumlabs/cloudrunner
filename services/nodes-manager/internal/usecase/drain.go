package usecase

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// DrainSettings are the drain controls.
type DrainSettings struct {
	MinSchedulable int           // workers that must stay schedulable without force
	MaxPerHour     int           // drain starts per cluster per hour
	DefaultTimeout time.Duration // eviction phase
	MaxTimeout     time.Duration
	SurgeWait      time.Duration // replace-first: wait for the new node
	PollEvery      time.Duration
	MinForceReason int // characters
}

// DefaultDrainSettings are the v1 controls.
func DefaultDrainSettings() DrainSettings {
	return DrainSettings{
		MinSchedulable: 2, MaxPerHour: 3,
		DefaultTimeout: 5 * time.Minute, MaxTimeout: 15 * time.Minute,
		SurgeWait: 5 * time.Minute, PollEvery: 5 * time.Second, MinForceReason: 10,
	}
}

// DrainRequest is a drain as asked for.
type DrainRequest struct {
	Node         string
	ConfirmName  string // must equal Node: the person typed it
	Reason       string
	Force        bool
	Surge        bool
	TimeoutSecs  int
	GraceSeconds *int64
	Actor        string

	// removal: terminate the instance once the node is empty (RemoveNode).
	removal *removal
}

// Drain errors (mapped to HTTP statuses by the handler).
var (
	ErrDrainInProgress = errors.New("a drain is already running on this cluster")
	ErrRateLimited     = errors.New("too many drains on this cluster in the last hour")
	ErrRefused         = errors.New("drain refused")
)

// RefusedError lists why a drain needs force.
type RefusedError struct{ Reasons []string }

func (e *RefusedError) Error() string {
	return "drain needs force=true: " + strings.Join(e.Reasons, "; ")
}
func (e *RefusedError) Unwrap() error { return ErrRefused }

// InProgressError carries the running drain.
type InProgressError struct{ Drain *entity.Drain }

func (e *InProgressError) Error() string {
	return fmt.Sprintf("%s: %s on node %s", ErrDrainInProgress.Error(), e.Drain.ID, e.Drain.Node)
}
func (e *InProgressError) Unwrap() error { return ErrDrainInProgress }

// DrainCluster identifies the cluster a drain runs on.
type DrainCluster struct {
	ID    string
	Scope port.ClusterScope
	Ops   port.NodeOps
}

// SelfPod is where nodes-manager itself runs (from the downward API).
// Draining that node evicts this pod last, so the drain finishes and is
// saved before the process is stopped.
type SelfPod struct {
	Node, Namespace, Name string
}

// DrainService runs drains, one per cluster at a time. The running lock
// and rate limit are in memory (nodes-manager runs one replica); each
// drain is also saved to the store, so its result outlives a restart, and
// written to the action log.
type DrainService struct {
	settings DrainSettings
	groups   *NodeGroupService // nil: no replace-first
	actions  port.ActionLog    // nil: log only
	store    port.DrainStore   // nil: memory only
	self     SelfPod
	log      *zap.Logger
	now      func() time.Time

	mu      sync.Mutex
	running map[string]*entity.Drain // cluster -> drain
	drains  map[string]*entity.Drain // id -> drain (recent)
	order   []string
	starts  map[string][]time.Time // cluster -> start times
}

func NewDrainService(settings DrainSettings, groups *NodeGroupService, actions port.ActionLog, log *zap.Logger) *DrainService {
	return &DrainService{
		settings: settings, groups: groups, actions: actions, log: log, now: time.Now,
		running: map[string]*entity.Drain{}, drains: map[string]*entity.Drain{}, starts: map[string][]time.Time{},
	}
}

// WithStore saves drains to store.
func (s *DrainService) WithStore(store port.DrainStore) *DrainService {
	s.store = store
	return s
}

// WithSelf says where nodes-manager's own pod runs.
func (s *DrainService) WithSelf(self SelfPod) *DrainService {
	s.self = self
	return s
}

// Recover runs once the store is reachable after a start: drains still
// marked running were cut off by the restart, so they become interrupted
// (their nodes stay cordoned), and the last hour's drains count against
// the hourly limit again. An error means the store isn't reachable yet.
func (s *DrainService) Recover(ctx context.Context) error {
	if s.store == nil {
		return nil
	}
	now := s.now()
	cut, err := s.store.MarkInterrupted(ctx,
		"nodes-manager restarted during this drain. The node stays cordoned; check its pods and drain it again if some are still there.", now)
	if err != nil {
		return err
	}
	recent, err := s.store.StartedSince(ctx, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	s.mu.Lock()
	for i := range recent {
		d := recent[i]
		s.starts[d.Cluster] = append(s.starts[d.Cluster], d.StartedAt)
	}
	for i := range cut {
		d := cut[i]
		s.drains[d.ID] = &d
		s.order = append(s.order, d.ID)
	}
	s.mu.Unlock()
	for i := range cut {
		s.audit(ctx, &cut[i], entity.DrainInterrupted)
	}
	return nil
}

func (s *DrainService) persist(d *entity.Drain) {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.Save(ctx, d); err != nil {
		s.log.Debug("saving drain failed", zap.String("drain_id", d.ID), zap.Error(err))
	}
}

func (s *DrainService) isSelf(p entity.DrainPodResult) bool {
	return s.self.Name != "" && p.Namespace == s.self.Namespace && p.Name == s.self.Name
}

// Preview says what draining node would do and whether it needs force.
func (s *DrainService) Preview(ctx context.Context, c DrainCluster, node string) (*entity.DrainPreview, error) {
	f, err := c.Ops.PlanDrain(ctx, node)
	if err != nil {
		return nil, err
	}
	if !f.Exists {
		return nil, port.ErrNodeNotFound
	}
	p := &entity.DrainPreview{
		Cluster: c.ID, Node: node, Pods: f.Pods, SchedulableLeft: f.SchedulableLeft,
		Refusals: []string{}, Warnings: []string{},
	}
	if p.Pods == nil {
		p.Pods = []entity.DrainPodPlan{}
	}
	if s.groups != nil && f.InstanceID != "" {
		p.NodeGroup = s.groups.GroupOfInstance(ctx, c.Scope, f.InstanceID)
		p.CanSurge = p.NodeGroup != ""
	}
	p.Refusals = s.refusals(f, false)

	blocked, orphans := 0, 0
	for _, pod := range f.Pods {
		switch {
		case pod.Action == "blocked":
			blocked++
		case pod.Action == "evict" && strings.HasPrefix(pod.Reason, "no controller"):
			orphans++
		}
	}
	if blocked > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%d pod(s) are protected by a PodDisruptionBudget that allows no disruption now. The drain retries them until it times out, then stops with the node left cordoned.", blocked))
	}
	if orphans > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%d pod(s) have no controller and won't be recreated anywhere.", orphans))
	}
	if !f.Ready {
		p.Warnings = append(p.Warnings, "The node isn't Ready, so evicted pods may take a long time to terminate.")
	}
	if f.Unschedulable {
		p.Warnings = append(p.Warnings, "The node is already cordoned.")
	}
	if s.self.Node != "" && node == s.self.Node {
		p.Warnings = append(p.Warnings, "nodes-manager runs on this node. Its own pod is evicted last, after the drain has finished, and it restarts on another node; the page may be unavailable for a minute.")
	}
	if !p.CanSurge {
		p.Warnings = append(p.Warnings, "Replace-first isn't available: the node isn't in a node group this service can scale.")
	}
	return p, nil
}

// refusals are the reasons a drain needs force. surge counts the node
// replace-first will add.
func (s *DrainService) refusals(f *entity.DrainFacts, surge bool) []string {
	out := []string{}
	if f.ControlPlane {
		out = append(out, "this is a control-plane node")
	}
	if f.Dedicated != "" {
		out = append(out, fmt.Sprintf("this node is dedicated (%s=%s); its workload may have nowhere else to run", entity.DedicatedTaintKey, f.Dedicated))
	}
	left := f.SchedulableLeft
	if surge {
		left++
	}
	switch {
	case left == 0:
		out = append(out, "this is the last schedulable worker node")
	case left < s.settings.MinSchedulable:
		out = append(out, fmt.Sprintf("only %d schedulable worker(s) would remain (minimum %d)", left, s.settings.MinSchedulable))
	}
	return out
}

// Start checks the controls and starts a drain in the background.
func (s *DrainService) Start(ctx context.Context, c DrainCluster, req DrainRequest) (*entity.Drain, error) {
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case req.ConfirmName != req.Node:
		return nil, &ValidationError{"type the node's name to confirm the drain"}
	case len(req.Reason) < 3:
		return nil, &ValidationError{"a reason is required"}
	case req.Force && len(req.Reason) < s.settings.MinForceReason:
		return nil, &ValidationError{fmt.Sprintf("a forced drain needs a reason of at least %d characters", s.settings.MinForceReason)}
	}
	timeout := s.settings.DefaultTimeout
	if req.TimeoutSecs > 0 {
		timeout = time.Duration(req.TimeoutSecs) * time.Second
	}
	if timeout > s.settings.MaxTimeout {
		return nil, &ValidationError{fmt.Sprintf("timeout can't be more than %s", s.settings.MaxTimeout)}
	}

	f, err := c.Ops.PlanDrain(ctx, req.Node)
	if err != nil {
		return nil, err
	}
	if !f.Exists {
		return nil, port.ErrNodeNotFound
	}
	group := ""
	if req.Surge {
		if s.groups != nil && f.InstanceID != "" {
			group = s.groups.GroupOfInstance(ctx, c.Scope, f.InstanceID)
		}
		if group == "" {
			return nil, &ValidationError{"replace-first isn't available for this node: it isn't in a node group this service can scale"}
		}
	}
	if r := s.refusals(f, req.Surge); len(r) > 0 && !req.Force {
		return nil, &RefusedError{Reasons: r}
	}

	s.mu.Lock()
	if d, ok := s.running[c.ID]; ok {
		cp := copyDrain(d)
		s.mu.Unlock()
		return nil, &InProgressError{Drain: cp}
	}
	now := s.now()
	recent := s.starts[c.ID][:0]
	for _, t := range s.starts[c.ID] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	s.starts[c.ID] = recent
	if s.settings.MaxPerHour > 0 && len(recent) >= s.settings.MaxPerHour {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w (limit %d)", ErrRateLimited, s.settings.MaxPerHour)
	}
	d := &entity.Drain{
		ID: newID(), Cluster: c.ID, Node: req.Node, Actor: req.Actor, Reason: req.Reason,
		Force: req.Force, Surge: req.Surge, Status: entity.DrainRunning, Phase: "starting", StartedAt: now,
	}
	for _, p := range f.Pods {
		r := entity.DrainPodResult{Namespace: p.Namespace, Name: p.Name, Status: "pending", Message: p.Reason}
		if p.Action == "skip" {
			r.Status = "skipped"
		}
		d.Pods = append(d.Pods, r)
	}
	s.running[c.ID] = d
	s.starts[c.ID] = append(s.starts[c.ID], now)
	s.drains[d.ID] = d
	s.order = append(s.order, d.ID)
	if len(s.order) > 100 {
		delete(s.drains, s.order[0])
		s.order = s.order[1:]
	}
	cp := copyDrain(d)
	s.mu.Unlock()

	s.persist(cp)
	s.audit(context.Background(), cp, "started")
	// Detached from the request: the HTTP call returns at once and the
	// drain carries on (bounded by surge wait + eviction timeout).
	go s.run(c, d, group, timeout, req.GraceSeconds, req.removal)
	return cp, nil
}

// Get returns a drain by ID (a copy), from memory or, after a restart,
// from the store.
func (s *DrainService) Get(ctx context.Context, id string) (*entity.Drain, bool) {
	s.mu.Lock()
	d, ok := s.drains[id]
	if ok {
		cp := copyDrain(d)
		s.mu.Unlock()
		return cp, true
	}
	s.mu.Unlock()
	if s.store == nil {
		return nil, false
	}
	stored, err := s.store.Get(ctx, id)
	if err != nil || stored == nil {
		return nil, false
	}
	return stored, true
}

// Running returns the drain running on a cluster, if any.
func (s *DrainService) Running(cluster string) (*entity.Drain, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.running[cluster]
	if !ok {
		return nil, false
	}
	return copyDrain(d), true
}

func (s *DrainService) update(d *entity.Drain, fn func(d *entity.Drain)) {
	s.mu.Lock()
	fn(d)
	cp := copyDrain(d)
	s.mu.Unlock()
	s.persist(cp)
}

func (s *DrainService) finish(c DrainCluster, d *entity.Drain, status, msg string) {
	now := s.now()
	s.mu.Lock()
	d.Status, d.Phase, d.Message, d.FinishedAt = status, "done", msg, &now
	delete(s.running, c.ID)
	cp := copyDrain(d)
	s.mu.Unlock()
	s.persist(cp)
	s.audit(context.Background(), cp, status)
}

func (s *DrainService) run(c DrainCluster, d *entity.Drain, group string, timeout time.Duration, grace *int64, rm *removal) {
	ctx, cancel := context.WithTimeout(context.Background(), s.settings.SurgeWait+timeout+time.Minute)
	defer cancel()

	if group != "" {
		s.update(d, func(d *entity.Drain) { d.Phase = "surging" })
		before, err := c.Ops.ReadyNodes(ctx)
		if err != nil {
			s.finish(c, d, entity.DrainFailed, "couldn't list nodes before adding a replacement: "+err.Error())
			return
		}
		if _, err := s.groups.Surge(ctx, c.Scope, group, d.Actor, d.Reason); err != nil {
			s.finish(c, d, entity.DrainFailed, "couldn't add a replacement node: "+err.Error()+". Nothing was drained.")
			return
		}
		newNode, err := s.waitForNewNode(ctx, c.Ops, before)
		if err != nil {
			s.finish(c, d, entity.DrainFailed, fmt.Sprintf("no replacement node became Ready within %s; nothing was drained. The node group's desired size was raised by one, and the cluster autoscaler will lower it again if it's unneeded.", s.settings.SurgeWait))
			return
		}
		s.update(d, func(d *entity.Drain) { d.Message = "replacement node " + newNode + " is Ready" })
	}

	s.update(d, func(d *entity.Drain) { d.Phase = "cordoning" })
	if err := c.Ops.Cordon(ctx, d.Node, true); err != nil {
		s.finish(c, d, entity.DrainFailed, "cordon failed: "+err.Error())
		return
	}

	s.update(d, func(d *entity.Drain) { d.Phase = "evicting" })
	deadline := s.now().Add(timeout)
	for {
		pending := s.evictRound(ctx, c.Ops, d, grace)
		s.mu.Lock()
		progress := copyDrain(d)
		s.mu.Unlock()
		s.persist(progress)
		if pending == 0 && rm != nil {
			s.finishRemoval(ctx, c, d, rm)
			return
		}
		if pending == 0 {
			s.finishThenEvictSelf(ctx, c, d, grace)
			return
		}
		if s.now().After(deadline) || ctx.Err() != nil {
			s.update(d, func(d *entity.Drain) {
				for i := range d.Pods {
					if p := &d.Pods[i]; p.Status == "pending" || p.Status == "evicting" {
						if p.Status == "pending" && strings.Contains(p.Message, "PodDisruptionBudget") {
							p.Status = "blocked"
						} else {
							p.Status = "failed"
						}
					}
				}
			})
			if rm != nil {
				s.finish(c, d, entity.DrainPartial, fmt.Sprintf("%d pod(s) were still on the node after %s, so it wasn't removed. %s", pending, timeout, s.backOut(ctx, d, rm)))
				return
			}
			s.finish(c, d, entity.DrainPartial, fmt.Sprintf("%d pod(s) were still on the node after %s; the node stays cordoned", pending, timeout))
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.settings.PollEvery):
		}
	}
}

// finishThenEvictSelf ends a drain whose pods are all gone. When
// nodes-manager's own pod is on the node, the drain is saved as finished
// first and that pod is evicted last: evicting it stops this process.
func (s *DrainService) finishThenEvictSelf(ctx context.Context, c DrainCluster, d *entity.Drain, grace *int64) {
	self := -1
	s.mu.Lock()
	for i, p := range d.Pods {
		if s.isSelf(p) && p.Status == "pending" {
			self = i
			now := s.now()
			d.Pods[i].Status, d.Pods[i].Message, d.Pods[i].At = "evicted", "nodes-manager's own pod, evicted last; it restarts on another node", &now
		}
	}
	s.mu.Unlock()
	if self < 0 {
		s.finish(c, d, entity.DrainSucceeded, "all pods moved off the node; it stays cordoned")
		return
	}
	s.finish(c, d, entity.DrainSucceeded, "all pods moved off the node; it stays cordoned. nodes-manager's own pod was evicted last and restarts on another node.")
	s.mu.Lock()
	p := d.Pods[self]
	s.mu.Unlock()
	if err := c.Ops.Evict(ctx, p.Namespace, p.Name, grace); err != nil && !errors.Is(err, port.ErrPodGone) {
		s.log.Warn("evicting nodes-manager's own pod failed; it is still on the drained node", zap.Error(err))
	}
}

// evictRound tries every pod not yet off the node once and returns how
// many are still there. nodes-manager's own pod is left for
// finishThenEvictSelf.
func (s *DrainService) evictRound(ctx context.Context, ops port.NodeOps, d *entity.Drain, grace *int64) int {
	s.mu.Lock()
	todo := make([]int, 0, len(d.Pods))
	for i, p := range d.Pods {
		if s.isSelf(p) && p.Status == "pending" {
			continue
		}
		if p.Status == "pending" || p.Status == "evicting" {
			todo = append(todo, i)
		}
	}
	s.mu.Unlock()

	pending := 0
	for _, i := range todo {
		s.mu.Lock()
		p := d.Pods[i]
		s.mu.Unlock()

		status, msg := p.Status, p.Message
		switch p.Status {
		case "pending":
			p.Attempts++
			switch err := ops.Evict(ctx, p.Namespace, p.Name, grace); {
			case err == nil:
				status, msg = "evicting", "eviction accepted, waiting for it to terminate"
			case errors.Is(err, port.ErrPodGone):
				status, msg = "gone", ""
			case errors.Is(err, port.ErrEvictionBlocked):
				msg = "waiting: a PodDisruptionBudget allows no disruption right now"
			default:
				msg = err.Error()
				if p.Attempts >= 5 {
					status = "failed"
				}
			}
		case "evicting":
			if gone, err := ops.PodGone(ctx, p.Namespace, p.Name, d.Node); err == nil && gone {
				status, msg = "evicted", ""
			}
		}
		now := s.now()
		s.mu.Lock()
		d.Pods[i].Attempts, d.Pods[i].Status, d.Pods[i].Message = p.Attempts, status, msg
		if status != p.Status {
			d.Pods[i].At = &now
		}
		s.mu.Unlock()
		if status == "pending" || status == "evicting" {
			pending++
		}
	}
	return pending
}

func (s *DrainService) waitForNewNode(ctx context.Context, ops port.NodeOps, before map[string]bool) (string, error) {
	deadline := s.now().Add(s.settings.SurgeWait)
	for {
		if now, err := ops.ReadyNodes(ctx); err == nil {
			for n := range now {
				if !before[n] {
					return n, nil
				}
			}
		}
		if s.now().After(deadline) {
			return "", errors.New("timed out")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(s.settings.PollEvery):
		}
	}
}

func (s *DrainService) audit(ctx context.Context, d *entity.Drain, result string) {
	s.log.Info("node drain",
		zap.String("drain_id", d.ID), zap.String("cluster", d.Cluster), zap.String("node", d.Node),
		zap.String("actor", d.Actor), zap.String("reason", d.Reason), zap.Bool("force", d.Force),
		zap.Bool("surge", d.Surge), zap.String("result", result), zap.String("message", d.Message))
	if s.actions == nil {
		return
	}
	a := &entity.NodeAction{
		Cluster: d.Cluster, Target: d.Node, Action: "drain", Actor: d.Actor, Reason: d.Reason, Force: d.Force,
		After: d.ID, Result: result + strings.TrimSuffix(": "+d.Message, ": "), CreatedAt: s.now(),
	}
	if err := s.actions.Record(ctx, a); err != nil {
		s.log.Warn("recording drain failed", zap.Error(err))
	}
}

func copyDrain(d *entity.Drain) *entity.Drain {
	cp := *d
	cp.Pods = append([]entity.DrainPodResult(nil), d.Pods...)
	return &cp
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "drain-" + hex.EncodeToString(b[:])
}
