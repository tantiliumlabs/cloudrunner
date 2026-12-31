package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

type removalOps struct {
	*fakeOps
	candidates []entity.RemovalCandidate
	marked     map[string]bool
}

func (r *removalOps) RemovalCandidates(context.Context, string, map[string]string) ([]entity.RemovalCandidate, error) {
	return r.candidates, nil
}
func (r *removalOps) MarkRemoving(_ context.Context, node string, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.marked[node] = on
	return nil
}
func (r *removalOps) state(node string) (cordoned, marked bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cordoned[node], r.marked[node]
}

func fixedGroup() *fakeProvider {
	p := workers()
	p.groups["dev-workers"].AutoscalerManaged = false
	return p
}

func removalRig(p *fakeProvider, facts entity.DrainFacts) (*DrainService, *removalOps, DrainCluster) {
	ops := &removalOps{fakeOps: &fakeOps{facts: facts}, marked: map[string]bool{},
		candidates: []entity.RemovalCandidate{{Node: "w1", InstanceID: "i-1"}}}
	s := NewDrainService(fastSettings(), NewNodeGroupService([]port.NodeGroupProvider{p}, 10, nil, zap.NewNop()), nil, zap.NewNop())
	return s, ops, DrainCluster{ID: "c1", Scope: scope, Ops: ops}
}

func TestRemoveNodeDrainsThenRemovesThatInstance(t *testing.T) {
	p := fixedGroup()
	s, ops, c := removalRig(p, healthyFacts())
	d, err := s.RemoveNode(context.Background(), c, ops, "dev-workers", "plimsoll", "spare")
	if err != nil {
		t.Fatal(err)
	}
	if d = waitDone(t, s, d.ID); d.Status != entity.DrainSucceeded {
		t.Fatalf("%+v", d)
	}
	if len(p.removed) != 1 || p.removed[0] != "dev-workers/i-1" || p.groups["dev-workers"].Desired != 5 || len(p.replaced) != 0 {
		t.Errorf("removed %v replaced %v desired %d", p.removed, p.replaced, p.groups["dev-workers"].Desired)
	}
	if len(ops.evicted) != 1 {
		t.Errorf("evicted %v", ops.evicted)
	}
}

func TestANodeThatCantBeEmptiedGoesBackToWork(t *testing.T) {
	p := fixedGroup()
	s, ops, c := removalRig(p, healthyFacts())
	s.settings.DefaultTimeout = 20 * time.Millisecond
	blocked := make([]error, 100000)
	for i := range blocked {
		blocked[i] = port.ErrEvictionBlocked
	}
	ops.evictErrs = map[string][]error{"a/web-1": blocked}
	d, err := s.RemoveNode(context.Background(), c, ops, "dev-workers", "plimsoll", "spare")
	if err != nil {
		t.Fatal(err)
	}
	d = waitDone(t, s, d.ID)
	cordoned, marked := ops.state("w1")
	if d.Status != entity.DrainPartial || cordoned || marked || len(p.removed) != 0 {
		t.Errorf("status %s cordoned %v marked %v removed %v: %s", d.Status, cordoned, marked, p.removed, d.Message)
	}
}

func TestANodeTheCloudWontRemoveGoesBackToWork(t *testing.T) {
	p := fixedGroup()
	p.setErr = port.ErrForbidden
	s, ops, c := removalRig(p, healthyFacts())
	d, err := s.RemoveNode(context.Background(), c, ops, "dev-workers", "plimsoll", "spare")
	if err != nil {
		t.Fatal(err)
	}
	d = waitDone(t, s, d.ID)
	if cordoned, _ := ops.state("w1"); d.Status != entity.DrainFailed || cordoned || !strings.Contains(d.Message, "uncordoned") {
		t.Errorf("%s cordoned %v: %s", d.Status, cordoned, d.Message)
	}
}

func TestRemoveNodeRefusals(t *testing.T) {
	none := func(err error) bool { var e *NothingToRemoveError; return errors.As(err, &e) }
	refused := func(err error) bool { return errors.Is(err, ErrRefused) }
	for name, c := range map[string]struct {
		group func(*entity.NodeGroup)
		facts func(*entity.DrainFacts)
		self  string
		want  func(error) bool
	}{
		"autoscaled":   {group: func(g *entity.NodeGroup) { g.AutoscalerManaged = true }, want: func(e error) bool { return errors.Is(e, port.ErrConflict) }},
		"protected":    {group: func(g *entity.NodeGroup) { g.Protected = true }, want: func(e error) bool { return errors.Is(e, port.ErrLocked) }},
		"at minimum":   {group: func(g *entity.NodeGroup) { g.Min = g.Desired }, want: IsValidation},
		"changing":     {group: func(g *entity.NodeGroup) { g.Current-- }, want: func(e error) bool { return errors.Is(e, port.ErrConflict) }},
		"dedicated":    {facts: func(f *entity.DrainFacts) { f.Dedicated = "database" }, want: none},
		"budget":       {facts: func(f *entity.DrainFacts) { f.Pods[0].Action = "blocked" }, want: none},
		"bare pod":     {facts: func(f *entity.DrainFacts) { f.Pods[0].Reason = "no controller: it will not be recreated elsewhere" }, want: none},
		"own node":     {self: "w1", want: none},
		"too few left": {facts: func(f *entity.DrainFacts) { f.SchedulableLeft = 1 }, want: refused},
	} {
		p, f := fixedGroup(), healthyFacts()
		if c.group != nil {
			c.group(p.groups["dev-workers"])
		}
		if c.facts != nil {
			c.facts(&f)
		}
		s, ops, dc := removalRig(p, f)
		s.WithSelf(SelfPod{Node: c.self})
		_, err := s.RemoveNode(context.Background(), dc, ops, "dev-workers", "plimsoll", "spare")
		cordoned, marked := ops.state("w1")
		if !c.want(err) || cordoned || marked || len(p.removed) != 0 {
			t.Errorf("%s: err %v cordoned %v marked %v removed %v", name, err, cordoned, marked, p.removed)
		}
	}
}
