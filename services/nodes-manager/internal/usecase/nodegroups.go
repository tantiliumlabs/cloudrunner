package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// NodeGroupService serves cloud node groups through the provider matching
// each cluster's cloud, and guards every size change.
type NodeGroupService struct {
	providers map[string]port.NodeGroupProvider
	ceiling   int
	actions   port.ActionLog
	log       *zap.Logger

	mu    sync.Mutex
	index map[string]instanceIndex // cluster ID -> instance ID -> group
}

type instanceIndex struct {
	groups map[string]string
	at     time.Time
}

// indexTTL is how long the instance -> node group map is reused.
const indexTTL = 30 * time.Second

// NewNodeGroupService: ceiling caps any group's max size, so a typo can't
// launch a hundred nodes. actions may be nil.
func NewNodeGroupService(providers []port.NodeGroupProvider, ceiling int, actions port.ActionLog, log *zap.Logger) *NodeGroupService {
	m := map[string]port.NodeGroupProvider{}
	for _, p := range providers {
		m[p.Provider()] = p
	}
	if ceiling <= 0 {
		ceiling = 10
	}
	return &NodeGroupService{providers: m, ceiling: ceiling, actions: actions, log: log, index: map[string]instanceIndex{}}
}

// Ceiling is the largest max size a change may set.
func (s *NodeGroupService) Ceiling() int { return s.ceiling }

func (s *NodeGroupService) provider(scope port.ClusterScope) (port.NodeGroupProvider, error) {
	if scope.Provider == "" {
		return nil, fmt.Errorf("%w: the cluster's cloud provider is unknown", port.ErrNotSupported)
	}
	p, ok := s.providers[scope.Provider]
	if !ok {
		return nil, fmt.Errorf("%w: no node group support for %q", port.ErrNotSupported, scope.Provider)
	}
	return p, nil
}

func (s *NodeGroupService) List(ctx context.Context, scope port.ClusterScope) ([]entity.NodeGroup, error) {
	p, err := s.provider(scope)
	if err != nil {
		return nil, err
	}
	groups, err := p.List(ctx, scope)
	if err == nil {
		for i := range groups {
			s.limit(&groups[i])
		}
		s.remember(scope.ClusterID, groups)
	}
	return groups, err
}

func (s *NodeGroupService) Get(ctx context.Context, scope port.ClusterScope, id string) (*entity.NodeGroup, error) {
	p, err := s.provider(scope)
	if err != nil {
		return nil, err
	}
	return s.get(ctx, p, scope, id)
}

func (s *NodeGroupService) get(ctx context.Context, p port.NodeGroupProvider, scope port.ClusterScope, id string) (*entity.NodeGroup, error) {
	g, err := p.Get(ctx, scope, id)
	if err == nil {
		s.limit(g)
	}
	return g, err
}

// limit gives a group that has no max in its cloud this service's ceiling,
// so a typo or a bad plan can't fill it without end.
func (s *NodeGroupService) limit(g *entity.NodeGroup) {
	if g.NoLimits {
		g.Max = max(s.ceiling, g.Desired)
	}
}

// GroupOfInstance returns the node group an instance belongs to ("" if
// none or unknown). Cached briefly; never fails the caller.
func (s *NodeGroupService) GroupOfInstance(ctx context.Context, scope port.ClusterScope, instanceID string) string {
	return s.InstanceGroups(ctx, scope)[instanceID]
}

// InstanceGroups maps instance ID -> node group ID for a cluster.
func (s *NodeGroupService) InstanceGroups(ctx context.Context, scope port.ClusterScope) map[string]string {
	s.mu.Lock()
	idx, ok := s.index[scope.ClusterID]
	s.mu.Unlock()
	if ok && time.Since(idx.at) < indexTTL {
		return idx.groups
	}
	if _, err := s.List(ctx, scope); err != nil {
		return map[string]string{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.index[scope.ClusterID].groups
}

func (s *NodeGroupService) remember(cluster string, groups []entity.NodeGroup) {
	m := map[string]string{}
	for _, g := range groups {
		for _, i := range g.Instances {
			m[i.ID] = g.ID
		}
	}
	s.mu.Lock()
	s.index[cluster] = instanceIndex{groups: m, at: time.Now()}
	s.mu.Unlock()
}

func (s *NodeGroupService) forget(cluster string) {
	s.mu.Lock()
	delete(s.index, cluster)
	s.mu.Unlock()
}

// ResizeRequest is a size change and who asked for it.
type ResizeRequest struct {
	Change entity.SizeChange
	Actor  string
	Reason string
}

// ResizeResult is the group before and after, plus what the person should
// know about the change.
type ResizeResult struct {
	Before   entity.NodeGroup `json:"before"`
	After    entity.NodeGroup `json:"after"`
	Warnings []string         `json:"warnings"`
}

// ValidationError is a change that breaks a rule; the message is for the
// person.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// Resize validates and applies a min/max/desired change, and records it.
func (s *NodeGroupService) Resize(ctx context.Context, scope port.ClusterScope, id string, req ResizeRequest) (*ResizeResult, error) {
	if strings.TrimSpace(req.Reason) == "" {
		return nil, &ValidationError{"a reason is required"}
	}
	c := req.Change
	if c.Min == nil && c.Max == nil && c.Desired == nil {
		return nil, &ValidationError{"nothing to change: give min, max or desired"}
	}
	p, err := s.provider(scope)
	if err != nil {
		return nil, err
	}
	before, err := s.get(ctx, p, scope, id)
	if err != nil {
		return nil, err
	}
	// Send only what changes. The page sends all three fields, and the
	// IAM policy denies any min/max on a group whose limits something
	// else owns, even an unchanged one.
	if c.Min != nil && *c.Min == before.Min {
		c.Min = nil
	}
	if c.Max != nil && *c.Max == before.Max {
		c.Max = nil
	}
	if c.Desired != nil && *c.Desired == before.Desired {
		c.Desired = nil
	}
	if c.Min == nil && c.Max == nil && c.Desired == nil && !before.Protected {
		return nil, &ValidationError{"nothing to change: the sizes given are the group's current ones"}
	}
	if err := locked(*before, c); err != nil {
		s.log.Info("node group resize refused", zap.String("cluster", scope.ClusterID), zap.String("node_group", id),
			zap.String("actor", req.Actor), zap.Error(err))
		return nil, err
	}
	after, warnings, err := s.plan(*before, c)
	if err != nil {
		return nil, err
	}

	err = p.SetSize(ctx, scope, id, c)
	s.record(ctx, scope.ClusterID, id, req, before, &after, err)
	if err != nil {
		return nil, err
	}
	s.forget(scope.ClusterID)
	return &ResizeResult{Before: *before, After: after, Warnings: warnings}, nil
}

// locked refuses changes nodes-manager mustn't make: anything on a
// protected group, and min or max on a group whose limits something else
// owns (that owner would put them back anyway).
func locked(g entity.NodeGroup, c entity.SizeChange) error {
	if g.Protected {
		return fmt.Errorf("%w: %s is protected (%s); change it in Terraform", port.ErrLocked, g.Name, g.ProtectedReason)
	}
	if g.NoLimits && (c.Min != nil || c.Max != nil) {
		return fmt.Errorf("%w: %s doesn't autoscale, so it has no min or max; only desired can be changed", port.ErrLocked, g.Name)
	}
	if g.LimitsManagedBy != "" && ((c.Min != nil && *c.Min != g.Min) || (c.Max != nil && *c.Max != g.Max)) {
		return fmt.Errorf("%w: min and max of %s are set by %s, which would put them back; only desired can be changed here",
			port.ErrLocked, g.Name, g.LimitsManagedBy)
	}
	return nil
}

// plan applies c to g, checks the rules and collects warnings.
func (s *NodeGroupService) plan(g entity.NodeGroup, c entity.SizeChange) (entity.NodeGroup, []string, error) {
	after := g
	after.Instances, after.Activity = nil, nil
	if c.Min != nil {
		after.Min = *c.Min
	}
	if c.Max != nil {
		after.Max = *c.Max
	}
	if c.Desired != nil {
		after.Desired = *c.Desired
	}
	switch {
	case after.Min < 0:
		return after, nil, &ValidationError{"min can't be negative"}
	case after.Min > after.Max:
		return after, nil, &ValidationError{fmt.Sprintf("min (%d) can't be above max (%d)", after.Min, after.Max)}
	case c.Max != nil && after.Max > s.ceiling:
		return after, nil, &ValidationError{fmt.Sprintf("max (%d) is above this cluster's ceiling of %d nodes per group", after.Max, s.ceiling)}
	}
	// AWS moves desired into [min, max] itself when only those change; an
	// explicit desired must already fit.
	if c.Desired != nil && (after.Desired < after.Min || after.Desired > after.Max) {
		return after, nil, &ValidationError{fmt.Sprintf("desired (%d) must be between min (%d) and max (%d)", after.Desired, after.Min, after.Max)}
	}
	if c.Desired == nil {
		after.Desired = min(max(after.Desired, after.Min), after.Max)
	}

	var warnings []string
	if after.Desired < g.Current {
		warnings = append(warnings, fmt.Sprintf(
			"%d instance(s) will be terminated, and the cloud provider chooses which. Drain specific nodes first to control it.",
			g.Current-after.Desired))
	}
	if g.AutoscalerManaged && c.Desired != nil {
		warnings = append(warnings, "The cluster autoscaler manages this group and will move desired to match pending pods. Min and max are the settings that stick.")
	}
	if g.TerraformManaged && c.Min != nil && after.Min != g.Min {
		warnings = append(warnings, "This group is managed by Terraform. Its min size must be in the Terraform ignore list, or the next apply will put it back.")
	}
	return after, warnings, nil
}

func (s *NodeGroupService) record(ctx context.Context, cluster, id string, req ResizeRequest, before, after *entity.NodeGroup, applyErr error) {
	result := "ok"
	if applyErr != nil {
		result = "error: " + applyErr.Error()
	}
	size := func(g *entity.NodeGroup) string {
		b, _ := json.Marshal(map[string]int{"min": g.Min, "max": g.Max, "desired": g.Desired})
		return string(b)
	}
	s.log.Info("node group resize",
		zap.String("cluster", cluster), zap.String("node_group", id), zap.String("actor", req.Actor),
		zap.String("reason", req.Reason), zap.String("before", size(before)), zap.String("after", size(after)),
		zap.String("result", result))
	if s.actions == nil {
		return
	}
	a := &entity.NodeAction{
		Cluster: cluster, Target: id, Action: "nodegroup.resize", Actor: req.Actor, Reason: req.Reason,
		Before: size(before), After: size(after), Result: result, CreatedAt: time.Now(),
	}
	if err := s.actions.Record(ctx, a); err != nil {
		s.log.Warn("recording node group change failed", zap.Error(err))
	}
}

// Surge raises a group's desired capacity by one, for drain's replace-first
// option. Returns the new desired.
func (s *NodeGroupService) Surge(ctx context.Context, scope port.ClusterScope, id, actor, reason string) (int, error) {
	p, err := s.provider(scope)
	if err != nil {
		return 0, err
	}
	g, err := s.get(ctx, p, scope, id)
	if err != nil {
		return 0, err
	}
	if g.Protected {
		return 0, fmt.Errorf("%w: %s is protected (%s), so a replacement can't be added", port.ErrLocked, id, g.ProtectedReason)
	}
	if g.Desired+1 > g.Max {
		return 0, &ValidationError{fmt.Sprintf("node group %s is at its max size (%d), so a replacement can't be added", id, g.Max)}
	}
	want := g.Desired + 1
	req := ResizeRequest{Change: entity.SizeChange{Desired: &want}, Actor: actor, Reason: "replace before drain: " + reason}
	after := *g
	after.Desired = want
	err = p.SetSize(ctx, scope, id, req.Change)
	s.record(ctx, scope.ClusterID, id, req, g, &after, err)
	if err != nil {
		return 0, err
	}
	s.forget(scope.ClusterID)
	return want, nil
}

// ReplaceInstance has the cloud terminate one instance of a group and
// launch a replacement (node repair). Refused on protected groups, and
// recorded like any other node group change.
func (s *NodeGroupService) ReplaceInstance(ctx context.Context, scope port.ClusterScope, id, instanceID, actor, reason string) error {
	p, err := s.provider(scope)
	if err != nil {
		return err
	}
	g, err := s.get(ctx, p, scope, id)
	if err != nil {
		return err
	}
	if g.Protected {
		return fmt.Errorf("%w: %s is protected (%s), so its instances aren't replaced automatically", port.ErrLocked, id, g.ProtectedReason)
	}
	err = p.ReplaceInstance(ctx, scope, id, instanceID)
	result := "ok"
	if err != nil {
		result = "error: " + err.Error()
	}
	s.log.Info("node group instance replaced", zap.String("cluster", scope.ClusterID), zap.String("node_group", id),
		zap.String("instance", instanceID), zap.String("actor", actor), zap.String("reason", reason), zap.String("result", result))
	if s.actions != nil {
		a := &entity.NodeAction{Cluster: scope.ClusterID, Target: id, Action: "nodegroup.replace-instance", Actor: actor,
			Reason: reason, Before: instanceID, Result: result, CreatedAt: time.Now()}
		if rerr := s.actions.Record(ctx, a); rerr != nil {
			s.log.Warn("recording instance replacement failed", zap.Error(rerr))
		}
	}
	if err == nil {
		s.forget(scope.ClusterID)
	}
	return err
}

// IsValidation reports whether err is a rule violation (HTTP 400).
func IsValidation(err error) bool {
	var v *ValidationError
	return errors.As(err, &v)
}
