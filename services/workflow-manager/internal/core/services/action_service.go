package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// ActionService is the write side of the Workflows view: retry, stop,
// terminate and submit, each authorized against the caller's scope and
// recorded in workflow_actions.
type ActionService struct {
	registry ports.ClusterRegistry
	query    *QueryService
	actions  ports.ActionRepository
	log      *slog.Logger
}

func NewActionService(registry ports.ClusterRegistry, query *QueryService, actions ports.ActionRepository, log *slog.Logger) *ActionService {
	return &ActionService{registry: registry, query: query, actions: actions, log: log}
}

// ActionResult says what was actually done -- a retry can fall back to a
// resubmit, which creates a new Workflow under a new name.
type ActionResult struct {
	Action    string `json:"action"`
	ClusterID string `json:"cluster_id"`
	Namespace string `json:"namespace"`
	Workflow  string `json:"workflow"`
}

// authorizeRun loads a run for a write: visible to the scope, a writer
// role, and not a CI run (cicd-gateway owns those -- acting on them here
// would leave its run record out of step with the Workflow).
func (s *ActionService) authorizeRun(ctx context.Context, scope domain.Scope, clusterID, namespace, name string) (*domain.WorkflowRecord, ports.ArgoCluster, error) {
	if !scope.CanActOnRuns() {
		return nil, nil, fmt.Errorf("%w: acting on workflow runs needs the workflows:execute permission", domain.ErrForbidden)
	}
	rec, _, err := s.query.Get(ctx, scope, clusterID, namespace, name)
	if err != nil {
		return nil, nil, err
	}
	if rec.Source == domain.SourceCI {
		return nil, nil, fmt.Errorf("%w: CI/CD runs are managed from the Pipelines page", domain.ErrConflict)
	}
	if rec.DeletedFromClusterAt != nil && rec.TemplateRef == "" {
		return nil, nil, fmt.Errorf("%w: this workflow no longer exists on its cluster", domain.ErrConflict)
	}
	cl, ok := s.registry.Get(clusterID)
	if !ok {
		return nil, nil, fmt.Errorf("%w: cluster %s isn't being watched", domain.ErrUnavailable, clusterID)
	}
	return rec, cl, nil
}

// Retry reruns a failed run's failed nodes through argo-server. Where
// argo-server can't be reached (or the Workflow is already gone) it falls
// back to resubmitting the run as a new Workflow.
func (s *ActionService) Retry(ctx context.Context, scope domain.Scope, clusterID, namespace, name string) (*ActionResult, error) {
	rec, cl, err := s.authorizeRun(ctx, scope, clusterID, namespace, name)
	if err != nil {
		return nil, err
	}
	if rec.Phase != domain.PhaseFailed && rec.Phase != domain.PhaseError {
		return nil, fmt.Errorf("%w: only failed runs can be retried", domain.ErrConflict)
	}
	res := &ActionResult{Action: domain.ActionRetry, ClusterID: clusterID, Namespace: namespace, Workflow: name}
	if rec.DeletedFromClusterAt == nil {
		err = cl.Retry(ctx, namespace, name)
	} else {
		err = domain.ErrUnavailable
	}
	if errors.Is(err, domain.ErrUnavailable) {
		var newName string
		newName, err = cl.Resubmit(ctx, namespace, name, rec.TemplateRef, rec.Parameters, resubmitLabels(rec))
		res.Action, res.Workflow = domain.ActionResubmit, newName
	}
	s.audit(ctx, scope, rec, res.Action, err, res.Workflow)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (s *ActionService) Stop(ctx context.Context, scope domain.Scope, clusterID, namespace, name string) (*ActionResult, error) {
	return s.shutdown(ctx, scope, clusterID, namespace, name, "Stop", domain.ActionStop)
}

func (s *ActionService) Terminate(ctx context.Context, scope domain.Scope, clusterID, namespace, name string) (*ActionResult, error) {
	return s.shutdown(ctx, scope, clusterID, namespace, name, "Terminate", domain.ActionTerminate)
}

func (s *ActionService) shutdown(ctx context.Context, scope domain.Scope, clusterID, namespace, name, strategy, action string) (*ActionResult, error) {
	rec, cl, err := s.authorizeRun(ctx, scope, clusterID, namespace, name)
	if err != nil {
		return nil, err
	}
	if domain.IsTerminalPhase(rec.Phase) || rec.DeletedFromClusterAt != nil {
		return nil, fmt.Errorf("%w: the run has already finished", domain.ErrConflict)
	}
	err = cl.Shutdown(ctx, namespace, name, strategy)
	s.audit(ctx, scope, rec, action, err, "")
	if err != nil {
		return nil, err
	}
	return &ActionResult{Action: action, ClusterID: clusterID, Namespace: namespace, Workflow: name}, nil
}

// Submit starts a Workflow from an existing WorkflowTemplate. Tenants may
// submit into namespaces granted to them and into their own data namespace
// (where only KubeOpera-managed dp-* templates exist); admins anywhere.
func (s *ActionService) Submit(ctx context.Context, scope domain.Scope, clusterID, namespace, template string, params map[string]string) (*ActionResult, error) {
	if !scope.CanActOnRuns() {
		return nil, fmt.Errorf("%w: submitting workflows needs the workflows:execute permission", domain.ErrForbidden)
	}
	scope, err := s.query.ResolveScope(ctx, scope)
	if err != nil {
		return nil, err
	}
	isHost := clusterID == s.registry.HostID()
	ownDataNS := isHost && scope.TenantID != "" && namespace == domain.TenantNamespace(scope.TenantID)
	switch {
	case isHost && namespace == domain.CINamespace:
		return nil, fmt.Errorf("%w: CI/CD runs are started from the Pipelines page", domain.ErrConflict)
	case scope.Admin, ownDataNS, scope.Granted(clusterID, namespace):
	default:
		return nil, fmt.Errorf("%w: namespace %s", domain.ErrNotFound, namespace)
	}
	if err := validateParams(params); err != nil {
		return nil, err
	}
	cl, ok := s.registry.Get(clusterID)
	if !ok {
		return nil, fmt.Errorf("%w: cluster %s isn't being watched", domain.ErrUnavailable, clusterID)
	}
	labels := map[string]string{LabelTriggeredBy: "api"}
	if isHost && strings.HasPrefix(namespace, domain.DataNamespacePrefix) {
		labels[LabelInstanceID] = ControllerInstanceID
	}
	newName, err := cl.SubmitFromTemplate(ctx, namespace, template, params, labels)
	rec := &domain.WorkflowRecord{ClusterID: clusterID, Namespace: namespace, Name: template}
	s.audit(ctx, scope, rec, domain.ActionSubmit, err, newName)
	if err != nil {
		return nil, err
	}
	return &ActionResult{Action: domain.ActionSubmit, ClusterID: clusterID, Namespace: namespace, Workflow: newName}, nil
}

func validateParams(params map[string]string) error {
	if len(params) > 30 {
		return fmt.Errorf("%w: at most 30 parameters", domain.ErrInvalid)
	}
	for k, v := range params {
		if !paramNameRe.MatchString(k) {
			return fmt.Errorf("%w: invalid parameter name %q", domain.ErrInvalid, k)
		}
		if len(v) > 4096 {
			return fmt.Errorf("%w: parameter %q is too long", domain.ErrInvalid, k)
		}
	}
	return nil
}

// resubmitLabels carries the KubeOpera labels (tenant, pipeline, controller
// instance) over to the new Workflow so it's attributed like the original.
func resubmitLabels(rec *domain.WorkflowRecord) map[string]string {
	out := map[string]string{LabelTriggeredBy: "retry", "kubeopera.io/resubmitted-from": rec.Name}
	for k, v := range rec.Labels {
		if strings.HasPrefix(k, "kubeopera.io/") || k == LabelInstanceID || k == LabelManagedBy {
			if _, set := out[k]; !set {
				out[k] = v
			}
		}
	}
	return out
}

func (s *ActionService) audit(ctx context.Context, scope domain.Scope, rec *domain.WorkflowRecord, action string, err error, detail string) {
	a := &domain.WorkflowAction{
		ClusterID: rec.ClusterID, Namespace: rec.Namespace, Name: rec.Name, Action: action,
		TenantID: scope.TenantID, ActorUserID: scope.UserID, ActorEmail: scope.Email, Result: "ok", Detail: detail,
	}
	if err != nil {
		a.Result, a.Detail = "error", truncate(err.Error(), 500)
	}
	if aerr := s.actions.CreateAction(ctx, a); aerr != nil {
		s.log.Warn("recording workflow action failed", "action", action, "workflow", rec.Name, "error", aerr)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
