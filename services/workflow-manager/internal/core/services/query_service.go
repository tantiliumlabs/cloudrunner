package services

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// QueryService is the read side of the Workflows view: the cross-cluster
// list, a run's detail, the dashboards' summary and the watched clusters --
// all from Postgres, never from live clusters on page load.
type QueryService struct {
	runs     ports.RunRepository
	grants   ports.GrantRepository
	actions  ports.ActionRepository
	clusters ports.ClusterStore
}

func NewQueryService(runs ports.RunRepository, grants ports.GrantRepository, actions ports.ActionRepository, clusters ports.ClusterStore) *QueryService {
	return &QueryService{runs: runs, grants: grants, actions: actions, clusters: clusters}
}

// ResolveScope loads a tenant scope's access grants. Every read and write
// goes through it, so a grant takes effect on the next request.
func (s *QueryService) ResolveScope(ctx context.Context, scope domain.Scope) (domain.Scope, error) {
	if scope.Admin || scope.TenantID == "" {
		return scope, nil
	}
	g, err := s.grants.ListGrants(ctx, scope.TenantID)
	if err != nil {
		return scope, err
	}
	return scope.WithGrants(g), nil
}

func (s *QueryService) List(ctx context.Context, scope domain.Scope, f domain.RunFilter) ([]domain.WorkflowRecord, int, error) {
	scope, err := s.ResolveScope(ctx, scope)
	if err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	if f.Page <= 0 {
		f.Page = 1
	}
	return s.runs.ListRuns(ctx, scope, f)
}

// RunDetail is a run plus its recent action audit trail.
type RunDetail struct {
	*domain.WorkflowRecord
	Actions []domain.WorkflowAction `json:"actions"`
}

// Get returns a run the scope may see. A run outside the scope is reported
// as not found, never as forbidden -- its existence isn't leaked.
func (s *QueryService) Get(ctx context.Context, scope domain.Scope, clusterID, namespace, name string) (*domain.WorkflowRecord, domain.Scope, error) {
	scope, err := s.ResolveScope(ctx, scope)
	if err != nil {
		return nil, scope, err
	}
	rec, err := s.runs.GetRun(ctx, clusterID, namespace, name)
	if err != nil {
		return nil, scope, err
	}
	if rec == nil || !scope.Sees(rec.TenantID, rec.ClusterID, rec.Namespace) {
		return nil, scope, fmt.Errorf("%w: workflow %s/%s", domain.ErrNotFound, namespace, name)
	}
	return rec, scope, nil
}

func (s *QueryService) Detail(ctx context.Context, scope domain.Scope, clusterID, namespace, name string) (*RunDetail, error) {
	rec, _, err := s.Get(ctx, scope, clusterID, namespace, name)
	if err != nil {
		return nil, err
	}
	actions, err := s.actions.ListActions(ctx, clusterID, namespace, name, 50)
	if err != nil {
		return nil, err
	}
	if actions == nil {
		actions = []domain.WorkflowAction{}
	}
	return &RunDetail{WorkflowRecord: rec, Actions: actions}, nil
}

func (s *QueryService) Summary(ctx context.Context, scope domain.Scope, f domain.RunFilter) (domain.RunSummary, error) {
	scope, err := s.ResolveScope(ctx, scope)
	if err != nil {
		return domain.RunSummary{}, err
	}
	return s.runs.Summary(ctx, scope, f)
}

// Clusters lists watched clusters. Admins see all of them; a tenant sees
// the host plus the clusters it holds grants on (for its filter options).
func (s *QueryService) Clusters(ctx context.Context, scope domain.Scope) ([]domain.WorkflowCluster, error) {
	scope, err := s.ResolveScope(ctx, scope)
	if err != nil {
		return nil, err
	}
	all, err := s.clusters.ListClusters(ctx)
	if err != nil {
		return nil, err
	}
	if scope.Admin {
		return all, nil
	}
	out := []domain.WorkflowCluster{}
	for _, c := range all {
		if c.IsHost || grantedCluster(scope, c.ClusterID) {
			// Tenants get the filter facts, not the operational detail.
			out = append(out, domain.WorkflowCluster{ClusterID: c.ClusterID, Name: c.Name, Provider: c.Provider, Region: c.Region, IsHost: c.IsHost})
		}
	}
	return out, nil
}

func grantedCluster(scope domain.Scope, clusterID string) bool {
	for _, g := range scope.Grants {
		if g.ClusterID == clusterID {
			return true
		}
	}
	return false
}
