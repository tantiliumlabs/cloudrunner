package usecase

import (
	"context"
	"errors"
	"testing"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

type oneGroup struct {
	g    entity.NodeGroup
	sets []entity.SizeChange
}

func (o *oneGroup) Provider() string { return "azure" }
func (o *oneGroup) List(context.Context, port.ClusterScope) ([]entity.NodeGroup, error) {
	return []entity.NodeGroup{o.g}, nil
}
func (o *oneGroup) Get(context.Context, port.ClusterScope, string) (*entity.NodeGroup, error) {
	g := o.g
	return &g, nil
}
func (o *oneGroup) SetSize(_ context.Context, _ port.ClusterScope, _ string, c entity.SizeChange) error {
	o.sets = append(o.sets, c)
	return nil
}
func (o *oneGroup) ReplaceInstance(context.Context, port.ClusterScope, string, string) error {
	return nil
}
func (o *oneGroup) RemoveInstance(context.Context, port.ClusterScope, string, string) error {
	return nil
}

// A pool without autoscaling has no max in AKS or GKE, so the service's own
// ceiling has to stop a runaway size.
func TestAGroupWithoutLimitsStopsAtTheCeiling(t *testing.T) {
	ctx, scope := t.Context(), port.ClusterScope{ClusterID: "c1", Provider: "azure"}
	p := &oneGroup{g: entity.NodeGroup{ID: "fixed", Name: "fixed", Desired: 9, Current: 9, NoLimits: true}}
	s := NewNodeGroupService([]port.NodeGroupProvider{p}, 10, nil, zap.NewNop())
	resize := func(c entity.SizeChange) error {
		_, err := s.Resize(ctx, scope, "fixed", ResizeRequest{Change: c, Reason: "test"})
		return err
	}
	if err := resize(entity.SizeChange{Desired: new(11)}); !IsValidation(err) {
		t.Errorf("past the ceiling: %v", err)
	}
	if err := resize(entity.SizeChange{Max: new(20)}); !errors.Is(err, port.ErrLocked) {
		t.Errorf("max: %v", err)
	}
	if len(p.sets) != 0 {
		t.Fatalf("sent %+v", p.sets)
	}
	// The page sends all three; the ones it shows unchanged don't count.
	if err := resize(entity.SizeChange{Min: new(0), Max: new(10), Desired: new(10)}); err != nil || len(p.sets) != 1 || p.sets[0].Max != nil {
		t.Errorf("to the ceiling: %v, sent %+v", err, p.sets)
	}
	p.g.Desired = 12 // someone made it bigger elsewhere
	if _, err := s.Surge(ctx, scope, "fixed", "me", "test"); !IsValidation(err) {
		t.Errorf("surge past the ceiling: %v", err)
	}
	gs, err := s.List(ctx, scope)
	if err != nil || gs[0].Max != 12 {
		t.Errorf("%+v, %v", gs, err)
	}
}
