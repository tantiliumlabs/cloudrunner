package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// RemovalOps is the cluster access removing a node needs.
type RemovalOps interface {
	port.NodeOps
	RemovalCandidates(ctx context.Context, group string, groups map[string]string) ([]entity.RemovalCandidate, error)
	MarkRemoving(ctx context.Context, node string, on bool) error
}

// backOutTimeout is for uncordoning after the drain's own time ran out.
const backOutTimeout = 15 * time.Second

// NothingToRemoveError: no node of the group can go safely now.
type NothingToRemoveError struct{ Reasons []string }

func (e *NothingToRemoveError) Error() string {
	return "no node can be removed safely: " + strings.Join(e.Reasons, "; ")
}

// removal is what a drain does once the node is empty, and how it backs out.
type removal struct {
	group, instance string
	ops             RemovalOps
}

// RemoveNode takes one node out of a node group that no autoscaler manages:
// it picks the least used node whose pods fit elsewhere, drains it like any
// other drain (budgets, the hourly limit, one at a time, never forced), then
// terminates that instance and lowers desired by one. If the node can't be
// emptied in time it is uncordoned, so no capacity is lost.
func (s *DrainService) RemoveNode(ctx context.Context, c DrainCluster, ops RemovalOps, group, actor, reason string) (*entity.Drain, error) {
	if s.groups == nil {
		return nil, port.ErrNotConfigured
	}
	if strings.TrimSpace(reason) == "" {
		return nil, &ValidationError{"a reason is required"}
	}
	if err := s.groups.canRemove(ctx, c.Scope, group); err != nil {
		return nil, err
	}
	candidates, err := ops.RemovalCandidates(ctx, group, s.groups.InstanceGroups(ctx, c.Scope))
	if err != nil {
		return nil, err
	}
	refused := &NothingToRemoveError{}
	for _, n := range candidates {
		if s.self.Node != "" && n.Node == s.self.Node {
			refused.Reasons = append(refused.Reasons, n.Node+" runs nodes-manager")
			continue
		}
		f, err := ops.PlanDrain(ctx, n.Node)
		if err != nil {
			return nil, err
		}
		if why := unsafeToRemove(f); why != "" {
			refused.Reasons = append(refused.Reasons, n.Node+": "+why)
			continue
		}
		if err := ops.MarkRemoving(ctx, n.Node, true); err != nil {
			return nil, err
		}
		d, err := s.Start(ctx, c, DrainRequest{Node: n.Node, ConfirmName: n.Node, Actor: actor, Reason: reason,
			removal: &removal{group: group, instance: n.InstanceID, ops: ops}})
		if err != nil && !n.Removing {
			if merr := ops.MarkRemoving(ctx, n.Node, false); merr != nil {
				s.log.Warn("clearing the removal mark failed", zap.String("node", n.Node), zap.Error(merr))
			}
		}
		return d, err
	}
	if len(refused.Reasons) == 0 {
		refused.Reasons = []string{"the pods of every node in " + group + " need the room it offers"}
	}
	return nil, refused
}

// unsafeToRemove is why a node shouldn't be drained without a person.
func unsafeToRemove(f *entity.DrainFacts) string {
	switch {
	case !f.Exists:
		return "it is gone"
	case f.ControlPlane:
		return "control-plane node"
	case f.Dedicated != "":
		return "dedicated to " + f.Dedicated
	}
	for _, p := range f.Pods {
		switch {
		case p.Action == "blocked":
			return p.Namespace + "/" + p.Name + " is protected by a PodDisruptionBudget"
		case p.Action == "evict" && strings.HasPrefix(p.Reason, "no controller"):
			return p.Namespace + "/" + p.Name + " has no controller and would be lost"
		}
	}
	return ""
}

// finishRemoval runs when the node is empty.
func (s *DrainService) finishRemoval(ctx context.Context, c DrainCluster, d *entity.Drain, r *removal) {
	s.update(d, func(d *entity.Drain) { d.Phase = "removing" })
	if err := s.groups.RemoveInstance(ctx, c.Scope, r.group, r.instance, d.Actor, d.Reason); err != nil {
		s.finish(c, d, entity.DrainFailed, "the node was emptied but couldn't be removed: "+err.Error()+". "+s.backOut(ctx, d, r))
		return
	}
	s.finish(c, d, entity.DrainSucceeded, "all pods moved off the node and it was removed from "+r.group)
}

// backOut puts a node that stays back to work.
func (s *DrainService) backOut(ctx context.Context, d *entity.Drain, r *removal) string {
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), backOutTimeout)
		defer cancel()
	}
	if err := r.ops.Cordon(ctx, d.Node, false); err != nil {
		return "Uncordoning it failed too: " + err.Error()
	}
	if err := r.ops.MarkRemoving(ctx, d.Node, false); err != nil {
		return "It is uncordoned, but still marked for removal: " + err.Error()
	}
	return "It is uncordoned again."
}

// canRemove checks a group may lose a node.
func (s *NodeGroupService) canRemove(ctx context.Context, scope port.ClusterScope, id string) error {
	g, err := s.Get(ctx, scope, id)
	if err != nil {
		return err
	}
	switch {
	case g.Protected:
		return fmt.Errorf("%w: %s is protected (%s)", port.ErrLocked, g.Name, g.ProtectedReason)
	case g.AutoscalerManaged:
		return fmt.Errorf("%w: an autoscaler manages %s; lower its placeholders instead", port.ErrConflict, g.Name)
	case g.Desired <= g.Min:
		return &ValidationError{fmt.Sprintf("%s is at its minimum of %d", g.Name, g.Min)}
	case g.Current != g.Desired:
		return fmt.Errorf("%w: %s has %d of %d instances in service", port.ErrConflict, g.Name, g.Current, g.Desired)
	}
	return nil
}

// RemoveInstance terminates one instance and lowers desired by one, so it
// isn't replaced. The rules are checked again: the drain took a while.
func (s *NodeGroupService) RemoveInstance(ctx context.Context, scope port.ClusterScope, id, instanceID, actor, reason string) error {
	p, err := s.provider(scope)
	if err != nil {
		return err
	}
	if err := s.canRemove(ctx, scope, id); err != nil {
		return err
	}
	err = p.RemoveInstance(ctx, scope, id, instanceID)
	result := "ok"
	if err != nil {
		result = "error: " + err.Error()
	}
	s.log.Info("node group instance removed", zap.String("cluster", scope.ClusterID), zap.String("node_group", id),
		zap.String("instance", instanceID), zap.String("actor", actor), zap.String("reason", reason), zap.String("result", result))
	if s.actions != nil {
		a := &entity.NodeAction{Cluster: scope.ClusterID, Target: id, Action: "nodegroup.remove-instance", Actor: actor,
			Reason: reason, Before: instanceID, Result: result, CreatedAt: time.Now()}
		if rerr := s.actions.Record(ctx, a); rerr != nil {
			s.log.Warn("recording instance removal failed", zap.Error(rerr))
		}
	}
	if err == nil {
		s.forget(scope.ClusterID)
	}
	return err
}
