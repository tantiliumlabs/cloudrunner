package services

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// ModelRegistryService is the model registry's API: models, their
// immutable versions (scorecard, gate verdict, lineage), deployments, and
// the manual operations -- promote, roll back, archive, approve -- which
// need models:promote.
type ModelRegistryService struct {
	ml        ports.MLRepository
	pipelines ports.PipelineRepository
	store     ports.ArtifactStore
	serving   *ServingService
	stages    *MLStageController
}

func NewModelRegistryService(ml ports.MLRepository, pipelines ports.PipelineRepository, store ports.ArtifactStore,
	serving *ServingService, stages *MLStageController) *ModelRegistryService {
	return &ModelRegistryService{ml: ml, pipelines: pipelines, store: store, serving: serving, stages: stages}
}

func requireModels(scope domain.Scope, need string) error {
	if scope.TenantID == "" && !scope.Admin {
		return fmt.Errorf("%w: a tenant is required", domain.ErrForbidden)
	}
	if need != needRead && !scope.Can(domain.ResourceModels, need) {
		return fmt.Errorf("%w: this needs the %s:%s permission", domain.ErrForbidden, domain.ResourceModels, need)
	}
	return nil
}

func (s *ModelRegistryService) List(ctx context.Context, scope domain.Scope) ([]domain.MLModel, error) {
	if err := requireModels(scope, needRead); err != nil {
		return nil, err
	}
	return s.ml.ListModels(ctx, scope.TenantID)
}

// DeploymentView is a deployment with its live state and endpoint URL.
type DeploymentView struct {
	domain.MLDeployment
	URL      string `json:"url"`
	Ready    bool   `json:"ready"`
	Revision string `json:"revision,omitempty"`
	Live     string `json:"live_message,omitempty"`
}

// PendingApproval is a run waiting for someone to approve production.
type PendingApproval struct {
	RunUID    string `json:"run_uid"`
	ClusterID string `json:"cluster_id"`
	Namespace string `json:"namespace"`
	Workflow  string `json:"workflow"`
	Version   string `json:"version,omitempty"`
}

type ModelDetail struct {
	*domain.MLModel
	Versions    []domain.MLModelVersion `json:"versions"`
	Deployments []DeploymentView        `json:"deployments"`
	Approvals   []PendingApproval       `json:"pending_approvals"`
}

func (s *ModelRegistryService) load(ctx context.Context, scope domain.Scope, id string) (*domain.MLModel, error) {
	// A tenant reads its own models; a super_admin any (or, acting for a
	// tenant, that tenant's).
	m, err := s.ml.GetModel(ctx, scope.TenantID, id)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("%w: model %s", domain.ErrNotFound, id)
	}
	return m, nil
}

func (s *ModelRegistryService) Get(ctx context.Context, scope domain.Scope, id string) (*ModelDetail, error) {
	if err := requireModels(scope, needRead); err != nil {
		return nil, err
	}
	m, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	versions, err := s.ml.ListModelVersions(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	deps, err := s.ml.ListDeployments(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	out := &ModelDetail{MLModel: m, Versions: versions, Deployments: []DeploymentView{}, Approvals: []PendingApproval{}}
	for _, d := range deps {
		view := DeploymentView{MLDeployment: d, URL: "https://" + d.Host}
		if s.serving != nil {
			if st, err := s.serving.State(ctx, &d); err == nil {
				view.Ready, view.Revision, view.Live = st.Ready, st.LatestRevision, st.Message
			} else {
				view.Live = "state unavailable: " + err.Error()
			}
		}
		out.Deployments = append(out.Deployments, view)
	}
	waiting, err := s.ml.ListStageActions(ctx, domain.StageApprove, stageWaiting)
	if err != nil {
		return nil, err
	}
	for _, a := range waiting {
		if a.State["tenant_id"] != m.TenantID || a.State["model"] != m.Name {
			continue
		}
		pa := PendingApproval{RunUID: a.RunUID, ClusterID: a.State["cluster_id"], Namespace: a.State["namespace"], Workflow: a.State["workflow"]}
		if reg, err := s.ml.GetStageAction(ctx, a.RunUID, domain.StageRegister); err == nil && reg != nil {
			pa.Version = reg.Outputs["version"]
		}
		out.Approvals = append(out.Approvals, pa)
	}
	return out, nil
}

// File streams a version's scorecard or lineage document.
func (s *ModelRegistryService) File(ctx context.Context, scope domain.Scope, id string, version int, name string) (io.ReadCloser, int64, error) {
	if err := requireModels(scope, needRead); err != nil {
		return nil, 0, err
	}
	if name != "eval_scorecard.json" && name != "lineage.json" {
		return nil, 0, fmt.Errorf("%w: file %s", domain.ErrNotFound, name)
	}
	m, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, 0, err
	}
	v, err := s.ml.GetModelVersion(ctx, m.ID, version)
	if err != nil || v == nil {
		return nil, 0, fmt.Errorf("%w: version %d", domain.ErrNotFound, version)
	}
	key := strings.TrimPrefix(strings.TrimSuffix(v.URI, "/"), "s3://"+s.store.Bucket()+"/") + "/" + name
	rc, size, err := s.store.Open(ctx, key)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", domain.ErrNotFound, err)
	}
	return rc, size, nil
}

// deploySpec is the deployment settings of the pipeline version that
// registered v (a manual promote deploys it the same way).
func (s *ModelRegistryService) deploySpec(ctx context.Context, v *domain.MLModelVersion) domain.DeploySpec {
	if pv, err := s.pipelines.GetVersion(ctx, v.Lineage.PipelineID, v.Lineage.PipelineVersion); err == nil && pv != nil && pv.Spec != nil && pv.Spec.ML != nil {
		return pv.Spec.ML.Deploy
	}
	return domain.DeploySpec{Enabled: true, MinReplicas: 1, MaxReplicas: 3}
}

func (s *ModelRegistryService) version(ctx context.Context, m *domain.MLModel, version int) (*domain.MLModelVersion, error) {
	v, err := s.ml.GetModelVersion(ctx, m.ID, version)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, fmt.Errorf("%w: version %d", domain.ErrNotFound, version)
	}
	return v, nil
}

// Promote deploys a version to production outright (no canary): a person
// overriding the gate or bringing back an earlier version.
func (s *ModelRegistryService) Promote(ctx context.Context, scope domain.Scope, id string, version int) (*domain.MLModelVersion, error) {
	if err := requireModels(scope, domain.ActionPromote); err != nil {
		return nil, err
	}
	m, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	v, err := s.version(ctx, m, version)
	if err != nil {
		return nil, err
	}
	if v.Status == domain.ModelArchived {
		return nil, fmt.Errorf("%w: v%d is archived", domain.ErrConflict, version)
	}
	if s.serving == nil {
		return nil, fmt.Errorf("%w: model serving isn't enabled on this installation", domain.ErrNotConfigured)
	}
	if _, err := s.serving.Apply(ctx, DeployTarget{Model: m, Version: v, DataNS: domain.TenantNamespace(m.TenantID),
		Env: domain.EnvProduction, Spec: s.deploySpec(ctx, v), RunUID: "manual:" + scope.Email}); err != nil {
		return nil, err
	}
	if err := makeProduction(ctx, s.ml, m, v); err != nil {
		return nil, err
	}
	return v, nil
}

// Rollback puts the previous production version back (or a given one),
// marking the version it replaces rolled back.
func (s *ModelRegistryService) Rollback(ctx context.Context, scope domain.Scope, id string, to int) (*domain.MLModelVersion, error) {
	if err := requireModels(scope, domain.ActionPromote); err != nil {
		return nil, err
	}
	m, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if m.ProductionVersion == nil {
		return nil, fmt.Errorf("%w: %s has no production version", domain.ErrConflict, m.Name)
	}
	current := *m.ProductionVersion
	if to == 0 {
		versions, err := s.ml.ListModelVersions(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		sort.Slice(versions, func(i, j int) bool { return versions[i].Version > versions[j].Version })
		for _, v := range versions {
			if v.Version < current && v.Status == domain.ModelRetired {
				to = v.Version
				break
			}
		}
		if to == 0 {
			return nil, fmt.Errorf("%w: there's no earlier production version to roll back to", domain.ErrConflict)
		}
	}
	if to == current {
		return nil, fmt.Errorf("%w: v%d is already in production", domain.ErrConflict, to)
	}
	v, err := s.Promote(ctx, scope, id, to)
	if err != nil {
		return nil, err
	}
	if old, err := s.ml.GetModelVersion(ctx, m.ID, current); err == nil && old != nil {
		old.Status = domain.ModelRolledBack
		_ = s.ml.UpdateModelVersion(ctx, old)
	}
	return v, nil
}

func (s *ModelRegistryService) Archive(ctx context.Context, scope domain.Scope, id string, version int) (*domain.MLModelVersion, error) {
	if err := requireModels(scope, domain.ActionPromote); err != nil {
		return nil, err
	}
	m, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	v, err := s.version(ctx, m, version)
	if err != nil {
		return nil, err
	}
	if m.ProductionVersion != nil && *m.ProductionVersion == version {
		return nil, fmt.Errorf("%w: v%d is in production -- promote another version first", domain.ErrConflict, version)
	}
	v.Status = domain.ModelArchived
	return v, s.ml.UpdateModelVersion(ctx, v)
}

// EndpointInfo is a deployment's URL and bearer token, with a ready-made
// request (tenant admins).
type EndpointInfo struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Curl  string `json:"curl"`
}

func (s *ModelRegistryService) Endpoint(ctx context.Context, scope domain.Scope, id, env string) (*EndpointInfo, error) {
	if err := requireModels(scope, domain.ActionPromote); err != nil {
		return nil, err
	}
	m, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	dep, err := s.ml.GetDeployment(ctx, m.ID, env)
	if err != nil {
		return nil, err
	}
	if dep == nil || s.serving == nil {
		return nil, fmt.Errorf("%w: %s has no %s deployment", domain.ErrNotFound, m.Name, env)
	}
	token, err := s.serving.Token(ctx, dep)
	if err != nil {
		return nil, err
	}
	url := "https://" + dep.Host
	path := fmt.Sprintf("/v1/models/%s:predict", dep.Service)
	body := `{"instances": [[1.0, 2.0, 3.0]]}`
	if m.Framework == domain.FrameworkHuggingFace {
		path = "/openai/v1/completions"
		body = fmt.Sprintf(`{"model": %q, "prompt": "Hello", "max_tokens": 32}`, m.Name)
	}
	return &EndpointInfo{URL: url, Token: token,
		Curl: fmt.Sprintf("curl -H 'Authorization: Bearer %s' -H 'Content-Type: application/json' -d '%s' %s%s", token, body, url, path)}, nil
}

// Decide approves or rejects a run waiting to deploy this model to
// production.
func (s *ModelRegistryService) Decide(ctx context.Context, scope domain.Scope, id, runUID string, approve bool) error {
	if err := requireModels(scope, domain.ActionPromote); err != nil {
		return err
	}
	m, err := s.load(ctx, scope, id)
	if err != nil {
		return err
	}
	a, err := s.ml.GetStageAction(ctx, runUID, domain.StageApprove)
	if err != nil {
		return err
	}
	if a == nil || a.State["tenant_id"] != m.TenantID || a.State["model"] != m.Name {
		return fmt.Errorf("%w: no approval for %s in run %s", domain.ErrNotFound, m.Name, runUID)
	}
	if s.stages == nil {
		return fmt.Errorf("%w: ML pipelines aren't enabled on this installation", domain.ErrNotConfigured)
	}
	actor := scope.Email
	if actor == "" {
		actor = scope.UserID
	}
	return s.stages.Decide(ctx, runUID, approve, actor)
}

// ---- experiment tracking --------------------------------------------------------

// TrackingService reads an ML pipeline's MLflow runs for the UI, with the
// admin login, limited to that pipeline's experiment.
type TrackingService struct {
	tracking  ports.Tracking
	pipelines ports.PipelineRepository
}

func NewTrackingService(t ports.Tracking, pipelines ports.PipelineRepository) *TrackingService {
	return &TrackingService{tracking: t, pipelines: pipelines}
}

// ExperimentName is an ML pipeline's MLflow experiment.
func ExperimentName(p *domain.DataPipeline) string {
	return domain.TenantKey(p.Namespace) + "/" + p.Name
}

func (s *TrackingService) experiment(ctx context.Context, scope domain.Scope, pipelineID string) (*ports.TrackingExperiment, error) {
	if s.tracking == nil {
		return nil, fmt.Errorf("%w: experiment tracking isn't enabled on this installation", domain.ErrNotConfigured)
	}
	if scope.TenantID == "" && !scope.Admin {
		return nil, fmt.Errorf("%w: a tenant is required", domain.ErrForbidden)
	}
	tenant := scope.TenantID
	p, err := s.pipelines.GetPipeline(ctx, tenant, pipelineID)
	if err != nil {
		return nil, err
	}
	if p == nil || pipelineType(p) != domain.PipelineTypeML {
		return nil, fmt.Errorf("%w: ML pipeline %s", domain.ErrNotFound, pipelineID)
	}
	return s.tracking.ExperimentByName(ctx, ExperimentName(p))
}

func (s *TrackingService) Runs(ctx context.Context, scope domain.Scope, pipelineID string) ([]ports.TrackingRun, error) {
	exp, err := s.experiment(ctx, scope, pipelineID)
	if err != nil {
		return nil, err
	}
	if exp == nil {
		return []ports.TrackingRun{}, nil
	}
	return s.tracking.SearchRuns(ctx, []string{exp.ID}, "", 200)
}

func (s *TrackingService) Metric(ctx context.Context, scope domain.Scope, pipelineID, runID, key string) ([]ports.TrackingMetric, error) {
	exp, err := s.experiment(ctx, scope, pipelineID)
	if err != nil {
		return nil, err
	}
	run, err := s.tracking.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if exp == nil || run == nil || run.ExperimentID != exp.ID {
		return nil, fmt.Errorf("%w: run %s", domain.ErrNotFound, runID)
	}
	return s.tracking.MetricHistory(ctx, runID, key)
}
