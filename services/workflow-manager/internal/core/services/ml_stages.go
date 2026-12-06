package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// MLStageController runs ML pipelines' control stages. An ML run's DAG
// has suspend nodes for register / gate / deploy / canary / promote /
// finalize; when one is waiting, the controller does that stage's work --
// with workflow-manager's own rights, never the tenant pod's -- and then
// completes the node (outputs set, Succeeded or Failed) through
// argo-server, so the run carries on.
//
// It is fed by the watcher (leader only) and re-checks waiting stages on a
// tick, since long stages (deployment readiness, canary analysis) don't
// change the Workflow while they wait. Every stage records its outcome in
// ml_stage_actions first, so a restart or leader change resumes instead of
// repeating it.
type MLStageController struct {
	pipelines ports.PipelineRepository
	ml        ports.MLRepository
	store     ports.ArtifactStore
	registry  ports.ClusterRegistry
	serving   *ServingService
	log       *slog.Logger
	tick      time.Duration
	now       func() time.Time

	queue  chan *domain.WorkflowRecord
	mu     sync.Mutex
	active map[string]*domain.WorkflowRecord // run UID -> latest record with a waiting stage
}

func NewMLStageController(pipelines ports.PipelineRepository, ml ports.MLRepository, store ports.ArtifactStore,
	registry ports.ClusterRegistry, serving *ServingService, log *slog.Logger) *MLStageController {
	return &MLStageController{pipelines: pipelines, ml: ml, store: store, registry: registry, serving: serving, log: log,
		tick: 30 * time.Second, now: time.Now, queue: make(chan *domain.WorkflowRecord, 256), active: map[string]*domain.WorkflowRecord{}}
}

// Stage action results.
const (
	stageRunning   = "running"
	stageWaiting   = "waiting" // approval: waits for a person
	stageSucceeded = "succeeded"
	stageFailed    = "failed"
)

// waitingStages returns the control stages a run is waiting on.
func waitingStages(rec *domain.WorkflowRecord) []string {
	var out []string
	for _, n := range rec.DAGSnapshot {
		if n.Type == "Suspend" && n.Phase == domain.PhaseRunning && strings.HasPrefix(n.TemplateName, domain.MLStageTemplatePrefix) {
			out = append(out, strings.TrimPrefix(n.TemplateName, domain.MLStageTemplatePrefix))
		}
	}
	sort.Strings(out)
	return out
}

// Observe is the watcher hook; it never blocks the watch.
func (c *MLStageController) Observe(rec *domain.WorkflowRecord) {
	if rec.Source != domain.SourceDataPipeline || rec.DataPipelineID == nil || rec.DataPipelineVersion == nil {
		return
	}
	c.mu.Lock()
	if len(waitingStages(rec)) == 0 || domain.IsTerminalPhase(rec.Phase) {
		delete(c.active, rec.UID)
		c.mu.Unlock()
		return
	}
	c.active[rec.UID] = rec
	c.mu.Unlock()
	select {
	case c.queue <- rec:
	default:
		// The tick picks it up.
	}
}

// Run processes runs until ctx is done.
func (c *MLStageController) Run(ctx context.Context) {
	t := time.NewTicker(c.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case rec := <-c.queue:
			c.Handle(ctx, rec)
		case <-t.C:
			c.mu.Lock()
			recs := make([]*domain.WorkflowRecord, 0, len(c.active))
			for _, r := range c.active {
				recs = append(recs, r)
			}
			c.mu.Unlock()
			for _, r := range recs {
				c.Handle(ctx, r)
			}
		}
	}
}

// stageRun is one stage's context.
type stageRun struct {
	rec      *domain.WorkflowRecord
	pipeline *domain.DataPipeline
	version  *domain.DataPipelineVersion
	ml       *domain.MLSpec
	action   *domain.MLStageAction
}

// stageResult is what a stage handler decides: Done false means "still in
// progress, look again on the next tick" (State is kept).
type stageResult struct {
	Done      bool
	Succeeded bool
	Message   string
	Outputs   map[string]string
}

// Handle advances every waiting control stage of one run.
func (c *MLStageController) Handle(ctx context.Context, rec *domain.WorkflowRecord) {
	stages := waitingStages(rec)
	if len(stages) == 0 {
		return
	}
	p, err := c.pipelines.GetPipeline(ctx, "", *rec.DataPipelineID)
	if err != nil || p == nil || pipelineType(p) != domain.PipelineTypeML {
		return
	}
	v, err := c.pipelines.GetVersion(ctx, p.ID, *rec.DataPipelineVersion)
	if err != nil || v == nil || v.Spec == nil || v.Spec.ML == nil {
		return
	}
	// Only the stages this version's spec compiles to: a template that
	// merely looks like a control stage gets nothing done.
	expected := map[string]bool{}
	for _, s := range domain.MLStages(v.Spec.ML) {
		expected[s] = true
	}
	for _, stage := range stages {
		if !expected[stage] {
			continue
		}
		if err := c.handleStage(ctx, &stageRun{rec: rec, pipeline: p, version: v, ml: v.Spec.ML}, stage); err != nil {
			c.log.Warn("ML stage failed to advance; retrying on the next tick", "workflow", rec.Name, "stage", stage, "error", err)
		}
	}
}

func (c *MLStageController) handleStage(ctx context.Context, sr *stageRun, stage string) error {
	a, err := c.ml.GetStageAction(ctx, sr.rec.UID, stage)
	if err != nil {
		return err
	}
	if a == nil {
		a = &domain.MLStageAction{RunUID: sr.rec.UID, Stage: stage, Result: stageRunning, State: map[string]string{}}
	}
	if a.State == nil {
		a.State = map[string]string{}
	}
	sr.action = a
	switch a.Result {
	case stageSucceeded, stageFailed:
		// Done earlier; the node is still waiting, so completing it
		// didn't get through -- send it again.
		return c.complete(ctx, sr.rec, stage, a.Result == stageSucceeded, a.Detail, a.Outputs)
	case stageWaiting:
		return nil // a person decides (approve)
	}

	var res stageResult
	switch stage {
	case domain.StageRegister:
		res, err = c.register(ctx, sr)
	case domain.StageGate:
		res, err = c.gate(ctx, sr)
	case domain.StageDeployStaging:
		res, err = c.deploy(ctx, sr, domain.EnvStaging)
	case domain.StageApprove:
		a.Result, a.Detail = stageWaiting, "waiting for approval"
		a.State["model"] = sr.ml.Model.Name
		a.State["tenant_id"] = sr.pipeline.TenantID
		a.State["namespace"], a.State["workflow"], a.State["cluster_id"] = sr.rec.Namespace, sr.rec.Name, sr.rec.ClusterID
		return c.ml.SaveStageAction(ctx, a)
	case domain.StageDeployCanary:
		res, err = c.deploy(ctx, sr, domain.EnvProduction)
	case domain.StageAnalyze:
		res, err = c.analyze(ctx, sr)
	case domain.StagePromote:
		res, err = c.promote(ctx, sr)
	case domain.StageFinalize:
		res, err = c.finalize(ctx, sr)
	default:
		return nil
	}
	if err != nil {
		// A refusal (bad input, conflict) fails the stage; an outage is
		// retried on the next tick.
		if errors.Is(err, domain.ErrUnavailable) {
			return err
		}
		res = stageResult{Done: true, Succeeded: false, Message: err.Error()}
	}
	if !res.Done {
		a.Result, a.Detail = stageRunning, res.Message
		return c.ml.SaveStageAction(ctx, a)
	}
	a.Result, a.Detail, a.Outputs = stageSucceeded, truncate(res.Message, 1000), res.Outputs
	if !res.Succeeded {
		a.Result = stageFailed
	}
	if err := c.ml.SaveStageAction(ctx, a); err != nil {
		return err
	}
	return c.complete(ctx, sr.rec, stage, res.Succeeded, a.Detail, res.Outputs)
}

func (c *MLStageController) complete(ctx context.Context, rec *domain.WorkflowRecord, stage string, ok bool, msg string, outputs map[string]string) error {
	cl, found := c.registry.Get(rec.ClusterID)
	if !found {
		return fmt.Errorf("%w: cluster %s isn't watched", domain.ErrUnavailable, rec.ClusterID)
	}
	err := cl.CompleteSuspendedNode(ctx, rec.Namespace, rec.Name, domain.MLStageTemplate(stage), ok, msg, outputs)
	if err == nil {
		c.log.Info("ML stage completed", "workflow", rec.Name, "stage", stage, "succeeded", ok, "message", msg)
	}
	return err
}

// ---- register ---------------------------------------------------------------

// outputArtifact finds a step's output artifact key in the run (the step
// node, or for retried steps the retry node, carries the outputs).
func outputArtifact(rec *domain.WorkflowRecord, step, artifact string) string {
	for _, n := range rec.DAGSnapshot {
		if n.DisplayName != step || n.Phase != domain.PhaseSucceeded {
			continue
		}
		for _, a := range n.Artifacts {
			if a.Name == artifact && a.Key != "" {
				return a.Key
			}
		}
	}
	return ""
}

func stepPath(spec *domain.PipelineSpec, step, artifact string) string {
	for _, s := range spec.Steps {
		if s.Name != step {
			continue
		}
		for _, o := range s.OutputArtifacts {
			if o.Name == artifact {
				return o.Path
			}
		}
	}
	return ""
}

const maxModelFiles = 2000

func (c *MLStageController) register(ctx context.Context, sr *stageRun) (stageResult, error) {
	ml := sr.ml
	modelKey := outputArtifact(sr.rec, ml.ModelArtifact.Step, ml.ModelArtifact.Artifact)
	scoreKey := outputArtifact(sr.rec, ml.Scorecard.Step, ml.Scorecard.Artifact)
	if modelKey == "" || scoreKey == "" {
		return stageResult{}, fmt.Errorf("%w: the run has no %s/%s or %s/%s artifact in the artifact repository", domain.ErrInvalid,
			ml.ModelArtifact.Step, ml.ModelArtifact.Artifact, ml.Scorecard.Step, ml.Scorecard.Artifact)
	}
	// Artifacts must be the tenant's own (they always are for its runs;
	// this guards the copy below, which runs with our credentials).
	tenantPrefix := domain.ArtifactPrefix(sr.pipeline.Namespace)
	if !strings.HasPrefix(modelKey, tenantPrefix) || !strings.HasPrefix(scoreKey, tenantPrefix) {
		return stageResult{}, fmt.Errorf("%w: artifacts outside the tenant's prefix", domain.ErrForbidden)
	}
	scorecard, rawScore, err := c.readScorecard(ctx, scoreKey)
	if err != nil {
		return stageResult{}, err
	}

	model := &domain.MLModel{TenantID: sr.pipeline.TenantID, Name: ml.Model.Name, Framework: ml.Model.Framework, Task: ml.Model.Task}
	lineage := c.lineage(sr, modelKey)
	v := &domain.MLModelVersion{TenantID: sr.pipeline.TenantID, Status: domain.ModelRegistered, Scorecard: scorecard,
		Lineage: lineage, RunUID: sr.rec.UID, CreatedBy: "pipeline:" + sr.pipeline.Name}
	versionPrefix := func(n int) string {
		return fmt.Sprintf("%s%s/v%d/", domain.ModelPrefix(sr.pipeline.Namespace), model.Name, n)
	}
	if _, err := c.ml.RegisterVersion(ctx, model, v, func(n int) string {
		return fmt.Sprintf("s3://%s/%s", c.store.Bucket(), versionPrefix(n))
	}); err != nil {
		return stageResult{}, fmt.Errorf("%w: registering: %v", domain.ErrUnavailable, err)
	}
	prefix := versionPrefix(v.Version)

	n, err := c.copyModel(ctx, modelKey, prefix+"model/", ModelFileName(stepPath(sr.version.Spec, ml.ModelArtifact.Step, ml.ModelArtifact.Artifact)))
	if err != nil {
		return stageResult{}, err
	}
	if err := c.store.Put(ctx, prefix+"eval_scorecard.json", "application/json", rawScore); err != nil {
		return stageResult{}, fmt.Errorf("%w: writing the scorecard: %v", domain.ErrUnavailable, err)
	}
	lineage.RegisteredAt = c.now().UTC()
	lj, _ := json.MarshalIndent(lineage, "", "  ")
	if err := c.store.Put(ctx, prefix+"lineage.json", "application/json", lj); err != nil {
		return stageResult{}, fmt.Errorf("%w: writing lineage: %v", domain.ErrUnavailable, err)
	}
	return stageResult{Done: true, Succeeded: true,
		Message: fmt.Sprintf("registered %s v%d (%d model file(s))", model.Name, v.Version, n),
		Outputs: map[string]string{"version": strconv.Itoa(v.Version), "uri": v.URI}}, nil
}

// copyModel copies a model artifact -- one object (a file), or every
// object under key/ (a directory) -- into dst.
func (c *MLStageController) copyModel(ctx context.Context, key, dst, fileName string) (int, error) {
	isFile, _, err := c.store.Stat(ctx, key)
	if err != nil {
		return 0, fmt.Errorf("%w: reading the model artifact: %v", domain.ErrUnavailable, err)
	}
	if isFile {
		if err := c.store.Copy(ctx, key, dst+fileName); err != nil {
			return 0, fmt.Errorf("%w: copying the model: %v", domain.ErrUnavailable, err)
		}
		return 1, nil
	}
	keys, err := c.store.List(ctx, key+"/", maxModelFiles)
	if err != nil {
		return 0, fmt.Errorf("%w: listing the model artifact: %v", domain.ErrUnavailable, err)
	}
	if len(keys) == 0 {
		return 0, fmt.Errorf("%w: the model artifact is empty -- is it saved unarchived? (it is when compiled by Tantilium)", domain.ErrInvalid)
	}
	for _, k := range keys {
		rel := strings.TrimPrefix(k, key+"/")
		if rel == "" || strings.Contains(rel, "..") {
			continue
		}
		if err := c.store.Copy(ctx, k, dst+rel); err != nil {
			return 0, fmt.Errorf("%w: copying %s: %v", domain.ErrUnavailable, rel, err)
		}
	}
	return len(keys), nil
}

const maxScorecardBytes = 1 << 20

// readScorecard reads eval_scorecard.json: a JSON object whose numeric
// values (nested objects flattened with dots) are the metrics.
func (c *MLStageController) readScorecard(ctx context.Context, key string) (map[string]float64, []byte, error) {
	rc, _, err := c.store.Open(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: reading the scorecard: %v", domain.ErrUnavailable, err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxScorecardBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: reading the scorecard: %v", domain.ErrUnavailable, err)
	}
	if len(raw) > maxScorecardBytes {
		return nil, nil, fmt.Errorf("%w: the scorecard is larger than 1 MiB", domain.ErrInvalid)
	}
	out, err := ParseScorecard(raw)
	if err != nil {
		return nil, nil, err
	}
	return out, raw, nil
}

// ParseScorecard flattens a scorecard document into metric -> value.
func ParseScorecard(raw []byte) (map[string]float64, error) {
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("%w: the scorecard must be a JSON object of metric -> number", domain.ErrInvalid)
	}
	out := map[string]float64{}
	var walk func(prefix string, v interface{})
	walk = func(prefix string, v interface{}) {
		switch t := v.(type) {
		case float64:
			if !math.IsNaN(t) && !math.IsInf(t, 0) && len(out) < 500 {
				out[prefix] = t
			}
		case bool:
			if t {
				out[prefix] = 1
			} else {
				out[prefix] = 0
			}
		case map[string]interface{}:
			for k, val := range t {
				key := k
				if prefix != "" {
					key = prefix + "." + k
				}
				walk(key, val)
			}
		}
	}
	walk("", doc)
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: the scorecard has no numeric metrics", domain.ErrInvalid)
	}
	return out, nil
}

func (c *MLStageController) lineage(sr *stageRun, modelKey string) domain.ModelLineage {
	l := domain.ModelLineage{
		PipelineID: sr.pipeline.ID, PipelineName: sr.pipeline.Name, PipelineVersion: sr.version.Version,
		ClusterID: sr.rec.ClusterID, Namespace: sr.rec.Namespace, Workflow: sr.rec.Name, RunUID: sr.rec.UID,
		Parameters: sr.rec.Parameters, SourceArtifact: modelKey, Images: map[string]string{}, Artifacts: map[string]string{},
	}
	if sr.pipeline.GitStatus != nil {
		l.GitCommit = sr.pipeline.GitStatus.Commit
	}
	if sr.ml.Tracking.MLflow {
		l.MLflowExperiment = domain.TenantKey(sr.pipeline.Namespace) + "/" + sr.pipeline.Name
	}
	for _, s := range sr.version.Spec.Steps {
		switch {
		case s.PyTorchJob != nil:
			l.Images[s.Name] = s.PyTorchJob.Image
		case s.Image != "":
			l.Images[s.Name] = s.Image
		}
	}
	for _, n := range sr.rec.DAGSnapshot {
		for _, a := range n.Artifacts {
			if a.Key != "" && a.Name != domain.LogsArtifactName {
				l.Artifacts[n.DisplayName+"/"+a.Name] = a.Key
			}
		}
	}
	return l
}

// ---- gate -------------------------------------------------------------------------

func (c *MLStageController) registeredVersion(ctx context.Context, sr *stageRun) (*domain.MLModel, *domain.MLModelVersion, error) {
	reg, err := c.ml.GetStageAction(ctx, sr.rec.UID, domain.StageRegister)
	if err != nil {
		return nil, nil, err
	}
	if reg == nil || reg.Result != stageSucceeded {
		return nil, nil, fmt.Errorf("%w: the model wasn't registered", domain.ErrConflict)
	}
	n, _ := strconv.Atoi(reg.Outputs["version"])
	m, err := c.ml.FindModel(ctx, sr.pipeline.TenantID, sr.ml.Model.Name)
	if err != nil || m == nil {
		return nil, nil, fmt.Errorf("%w: model %s: %v", domain.ErrConflict, sr.ml.Model.Name, err)
	}
	v, err := c.ml.GetModelVersion(ctx, m.ID, n)
	if err != nil || v == nil {
		return nil, nil, fmt.Errorf("%w: model version %d: %v", domain.ErrConflict, n, err)
	}
	return m, v, nil
}

func (c *MLStageController) gate(ctx context.Context, sr *stageRun) (stageResult, error) {
	m, v, err := c.registeredVersion(ctx, sr)
	if err != nil {
		return stageResult{}, err
	}
	var champion *domain.MLModelVersion
	if sr.ml.Gate.CompareToChampion && m.ProductionVersion != nil && *m.ProductionVersion != v.Version {
		if champion, err = c.ml.GetModelVersion(ctx, m.ID, *m.ProductionVersion); err != nil {
			return stageResult{}, err
		}
	}
	res := EvaluateGate(sr.ml.Gate, v.Scorecard, champion, c.now())
	v.GateResult = &res
	v.Status = domain.ModelCandidate
	verdict := "passed"
	if !res.Passed {
		v.Status, verdict = domain.ModelRejected, "failed"
	}
	if err := c.ml.UpdateModelVersion(ctx, v); err != nil {
		return stageResult{}, err
	}
	reason := gateSummary(res)
	// The node succeeds either way: a failed gate keeps the version
	// (rejected) and skips deployment via the `when` on the deploy stages.
	return stageResult{Done: true, Succeeded: true, Message: fmt.Sprintf("v%d %s the gate: %s", v.Version, verdict, reason),
		Outputs: map[string]string{"gate": verdict, "reason": truncate(reason, 500)}}, nil
}

// EvaluateGate checks a scorecard against the gate's thresholds and,
// optionally, the production version's scorecard.
func EvaluateGate(g domain.GateSpec, scorecard map[string]float64, champion *domain.MLModelVersion, now time.Time) domain.GateResult {
	res := domain.GateResult{Passed: true, At: now.UTC(), Checks: []domain.GateCheck{}}
	if champion != nil {
		cv := champion.Version
		res.Against = &cv
	}
	for _, m := range g.Metrics {
		chk := domain.GateCheck{Metric: m.Name, Op: m.Op, Threshold: m.Threshold, Passed: true}
		val, ok := scorecard[m.Name]
		if !ok {
			chk.Passed, chk.Reason = false, "missing from the scorecard"
		} else {
			chk.Value = &val
			if (m.Op == ">=" && val < m.Threshold) || (m.Op == "<=" && val > m.Threshold) {
				chk.Passed, chk.Reason = false, fmt.Sprintf("%g %s %g not met", val, m.Op, m.Threshold)
			}
			if champion != nil {
				if cv, ok := champion.Scorecard[m.Name]; ok {
					chk.Champion = &cv
					tol := math.Abs(cv) * g.MaxRegression
					worse := (m.Op == ">=" && val < cv-tol) || (m.Op == "<=" && val > cv+tol)
					if worse {
						chk.Passed = false
						chk.Reason = strings.TrimPrefix(chk.Reason+"; ", "; ") +
							fmt.Sprintf("worse than production v%d (%g vs %g, %g%% allowed)", champion.Version, val, cv, g.MaxRegression*100)
					}
				}
			}
		}
		if !chk.Passed {
			res.Passed = false
		}
		res.Checks = append(res.Checks, chk)
	}
	return res
}

func gateSummary(r domain.GateResult) string {
	if len(r.Checks) == 0 {
		return "no thresholds configured"
	}
	var parts []string
	for _, c := range r.Checks {
		if c.Passed {
			parts = append(parts, fmt.Sprintf("%s ok", c.Metric))
		} else {
			parts = append(parts, fmt.Sprintf("%s: %s", c.Metric, c.Reason))
		}
	}
	return strings.Join(parts, ", ")
}

// ---- deploy / analyze / promote / finalize ------------------------------------

func (c *MLStageController) deploy(ctx context.Context, sr *stageRun, env string) (stageResult, error) {
	if c.serving == nil {
		return stageResult{}, fmt.Errorf("%w: model serving isn't enabled on this installation", domain.ErrNotConfigured)
	}
	m, v, err := c.registeredVersion(ctx, sr)
	if err != nil {
		return stageResult{}, err
	}
	a := sr.action
	if a.State["applied"] == "" {
		dep, err := c.serving.Apply(ctx, DeployTarget{Model: m, Version: v, DataNS: sr.pipeline.Namespace, Env: env,
			Spec: sr.ml.Deploy, RunUID: sr.rec.UID, Canary: env == domain.EnvProduction})
		if err != nil {
			return stageResult{}, err
		}
		a.State["applied"] = c.now().UTC().Format(time.RFC3339)
		a.State["mode"] = "full"
		if dep.Status == domain.DeployCanary {
			a.State["mode"] = "canary"
		}
		status := domain.ModelStaging
		if env == domain.EnvProduction {
			status = domain.ModelCanary
			if a.State["mode"] == "full" {
				status = domain.ModelProduction
			}
		}
		if v.Status == domain.ModelCandidate || v.Status == domain.ModelStaging {
			v.Status = status
			_ = c.ml.UpdateModelVersion(ctx, v)
		}
		return stageResult{Message: "deploying " + env}, nil
	}
	dep, err := c.ml.GetDeployment(ctx, m.ID, env)
	if err != nil || dep == nil {
		return stageResult{}, fmt.Errorf("%w: deployment record missing: %v", domain.ErrUnavailable, err)
	}
	st, err := c.serving.State(ctx, dep)
	if err != nil {
		return stageResult{}, err
	}
	applied, _ := time.Parse(time.RFC3339, a.State["applied"])
	switch {
	case st.Ready:
		a.State["revision"] = st.LatestRevision
		if a.State["mode"] == "full" {
			dep.Status = domain.DeployReady
			if env == domain.EnvProduction {
				if err := c.makeProduction(ctx, m, v); err != nil {
					return stageResult{}, err
				}
			}
		}
		dep.Message = ""
		if err := c.ml.SaveDeployment(ctx, dep); err != nil {
			return stageResult{}, err
		}
		out := map[string]string{"mode": a.State["mode"]}
		if env == domain.EnvStaging {
			out = map[string]string{"url": "https://" + dep.Host}
		}
		return stageResult{Done: true, Succeeded: true, Message: fmt.Sprintf("%s ready (revision %s)", env, st.LatestRevision), Outputs: out}, nil
	case st.Failed || c.now().Sub(applied) > c.serving.cfg.ReadyTimeout:
		msg := fmt.Sprintf("the %s deployment didn't become ready: %s", env, st.Message)
		if a.State["mode"] == "canary" {
			_ = c.serving.RollbackCanary(ctx, dep, msg)
		} else {
			dep.Status, dep.Message = domain.DeployFailed, truncate(msg, 500)
			_ = c.ml.SaveDeployment(ctx, dep)
		}
		v.Status = domain.ModelRolledBack
		_ = c.ml.UpdateModelVersion(ctx, v)
		return stageResult{Done: true, Succeeded: false, Message: msg}, nil
	}
	return stageResult{Message: "waiting for the " + env + " deployment to become ready"}, nil
}

func (c *MLStageController) makeProduction(ctx context.Context, m *domain.MLModel, v *domain.MLModelVersion) error {
	return makeProduction(ctx, c.ml, m, v)
}

// makeProduction records v as the model's production version and retires
// the one it replaces.
func makeProduction(ctx context.Context, repo ports.MLRepository, m *domain.MLModel, v *domain.MLModelVersion) error {
	if m.ProductionVersion != nil && *m.ProductionVersion != v.Version {
		if old, err := repo.GetModelVersion(ctx, m.ID, *m.ProductionVersion); err == nil && old != nil && old.Status == domain.ModelProduction {
			old.Status = domain.ModelRetired
			_ = repo.UpdateModelVersion(ctx, old)
		}
	}
	n := v.Version
	if err := repo.SetProductionVersion(ctx, m.ID, &n); err != nil {
		return err
	}
	m.ProductionVersion = &n
	v.Status = domain.ModelProduction
	return repo.UpdateModelVersion(ctx, v)
}

func (c *MLStageController) analyze(ctx context.Context, sr *stageRun) (stageResult, error) {
	canary, err := c.ml.GetStageAction(ctx, sr.rec.UID, domain.StageDeployCanary)
	if err != nil {
		return stageResult{}, err
	}
	if canary == nil || canary.State["mode"] != "canary" {
		return stageResult{Done: true, Succeeded: true, Message: "first deployment: nothing to compare with",
			Outputs: map[string]string{"verdict": "skipped"}}, nil
	}
	a := sr.action
	if a.State["started"] == "" {
		a.State["started"] = c.now().UTC().Format(time.RFC3339)
	}
	started, _ := time.Parse(time.RFC3339, a.State["started"])
	window := time.Duration(sr.ml.Deploy.AnalysisMinutes) * time.Minute
	if window == 0 {
		window = 10 * time.Minute
	}
	if elapsed := c.now().Sub(started); elapsed < window {
		return stageResult{Message: fmt.Sprintf("analyzing the canary (%d of %d minutes)", int(elapsed.Minutes()), int(window.Minutes()))}, nil
	}
	m, v, err := c.registeredVersion(ctx, sr)
	if err != nil {
		return stageResult{}, err
	}
	dep, err := c.ml.GetDeployment(ctx, m.ID, domain.EnvProduction)
	if err != nil || dep == nil {
		return stageResult{}, fmt.Errorf("%w: production deployment missing: %v", domain.ErrUnavailable, err)
	}
	verdict, err := c.serving.AnalyzeCanary(ctx, dep.Namespace, canary.State["revision"], window, sr.ml.Deploy)
	if err != nil {
		return stageResult{}, fmt.Errorf("%w: canary metrics: %v", domain.ErrUnavailable, err)
	}
	if !verdict.Passed {
		if err := c.serving.RollbackCanary(ctx, dep, "canary analysis failed: "+verdict.Reason); err != nil {
			return stageResult{}, err
		}
		v.Status = domain.ModelRolledBack
		_ = c.ml.UpdateModelVersion(ctx, v)
		return stageResult{Done: true, Succeeded: false, Message: "canary rolled back: " + verdict.Reason}, nil
	}
	return stageResult{Done: true, Succeeded: true, Message: "canary healthy: " + verdict.Reason,
		Outputs: map[string]string{"verdict": "passed"}}, nil
}

func (c *MLStageController) promote(ctx context.Context, sr *stageRun) (stageResult, error) {
	m, v, err := c.registeredVersion(ctx, sr)
	if err != nil {
		return stageResult{}, err
	}
	dep, err := c.ml.GetDeployment(ctx, m.ID, domain.EnvProduction)
	if err != nil || dep == nil {
		return stageResult{}, fmt.Errorf("%w: production deployment missing: %v", domain.ErrUnavailable, err)
	}
	if dep.Status == domain.DeployCanary && dep.CanaryVersion != nil && *dep.CanaryVersion == v.Version {
		if err := c.serving.Promote(ctx, dep); err != nil {
			return stageResult{}, err
		}
	}
	if m.ProductionVersion == nil || *m.ProductionVersion != v.Version {
		if err := c.makeProduction(ctx, m, v); err != nil {
			return stageResult{}, err
		}
	}
	return stageResult{Done: true, Succeeded: true, Message: fmt.Sprintf("v%d serves 100%% of production traffic", v.Version)}, nil
}

// finalize is the exit handler: a run that stops or fails with its canary
// still taking traffic sends that traffic back to the stable version.
func (c *MLStageController) finalize(ctx context.Context, sr *stageRun) (stageResult, error) {
	m, err := c.ml.FindModel(ctx, sr.pipeline.TenantID, sr.ml.Model.Name)
	if err != nil {
		return stageResult{}, err
	}
	if m != nil {
		dep, err := c.ml.GetDeployment(ctx, m.ID, domain.EnvProduction)
		if err != nil {
			return stageResult{}, err
		}
		if dep != nil && dep.RunUID == sr.rec.UID && dep.Status == domain.DeployCanary {
			if err := c.serving.RollbackCanary(ctx, dep, "the run ended before the canary was promoted"); err != nil {
				return stageResult{}, err
			}
			return stageResult{Done: true, Succeeded: true, Message: "rolled back the unpromoted canary"}, nil
		}
	}
	return stageResult{Done: true, Succeeded: true, Message: "nothing to clean up"}, nil
}

// Decide resolves a waiting approval: approve lets the run deploy to
// production, reject fails the approval stage (the run ends; finalize
// leaves production untouched).
func (c *MLStageController) Decide(ctx context.Context, runUID string, approve bool, actor string) error {
	a, err := c.ml.GetStageAction(ctx, runUID, domain.StageApprove)
	if err != nil {
		return err
	}
	if a == nil || a.Result != stageWaiting {
		return fmt.Errorf("%w: no approval is waiting for this run", domain.ErrConflict)
	}
	rec := &domain.WorkflowRecord{UID: runUID, ClusterID: a.State["cluster_id"], Namespace: a.State["namespace"], Name: a.State["workflow"]}
	a.Result, a.Detail = stageSucceeded, "approved by "+actor
	if !approve {
		a.Result, a.Detail = stageFailed, "rejected by "+actor
	}
	if err := c.ml.SaveStageAction(ctx, a); err != nil {
		return err
	}
	return c.complete(ctx, rec, domain.StageApprove, approve, a.Detail, nil)
}
