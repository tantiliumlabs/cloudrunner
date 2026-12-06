package services

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// ---- fakes ------------------------------------------------------------------------

type memML struct {
	mu       sync.Mutex
	models   map[string]*domain.MLModel
	versions map[string][]*domain.MLModelVersion
	deps     map[string]*domain.MLDeployment
	actions  map[string]*domain.MLStageAction
	n        int
}

func newMemML() *memML {
	return &memML{models: map[string]*domain.MLModel{}, versions: map[string][]*domain.MLModelVersion{},
		deps: map[string]*domain.MLDeployment{}, actions: map[string]*domain.MLStageAction{}}
}

func (m *memML) RegisterVersion(_ context.Context, model *domain.MLModel, v *domain.MLModelVersion, uriFor func(int) string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var existing *domain.MLModel
	for _, x := range m.models {
		if x.TenantID == model.TenantID && x.Name == model.Name {
			existing = x
		}
	}
	if existing == nil {
		m.n++
		model.ID = "model-" + strconv.Itoa(m.n)
		c := *model
		existing = &c
		m.models[model.ID] = existing
	}
	for _, x := range m.versions[existing.ID] {
		if x.RunUID == v.RunUID {
			*v = *x
			*model = *existing
			return false, nil
		}
	}
	existing.LatestVersion++
	v.ModelID, v.Version = existing.ID, existing.LatestVersion
	v.URI = uriFor(v.Version)
	c := *v
	m.versions[existing.ID] = append(m.versions[existing.ID], &c)
	*model = *existing
	return true, nil
}

func (m *memML) GetModel(_ context.Context, tenant, id string) (*domain.MLModel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x := m.models[id]
	if x == nil || (tenant != "" && x.TenantID != tenant) {
		return nil, nil
	}
	c := *x
	return &c, nil
}
func (m *memML) FindModel(_ context.Context, tenant, name string) (*domain.MLModel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.models {
		if x.TenantID == tenant && x.Name == name {
			c := *x
			return &c, nil
		}
	}
	return nil, nil
}
func (m *memML) ListModels(context.Context, string) ([]domain.MLModel, error) { return nil, nil }
func (m *memML) SetProductionVersion(_ context.Context, id string, v *int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.models[id].ProductionVersion = v
	return nil
}
func (m *memML) GetModelVersion(_ context.Context, id string, n int) (*domain.MLModelVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.versions[id] {
		if x.Version == n {
			c := *x
			return &c, nil
		}
	}
	return nil, nil
}
func (m *memML) ListModelVersions(_ context.Context, id string) ([]domain.MLModelVersion, error) {
	var out []domain.MLModelVersion
	for _, x := range m.versions[id] {
		out = append(out, *x)
	}
	return out, nil
}
func (m *memML) UpdateModelVersion(_ context.Context, v *domain.MLModelVersion) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.versions[v.ModelID] {
		if x.Version == v.Version {
			x.Status, x.GateResult, x.Scorecard = v.Status, v.GateResult, v.Scorecard
		}
	}
	return nil
}
func (m *memML) GetDeployment(_ context.Context, id, env string) (*domain.MLDeployment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := m.deps[id+"/"+env]; d != nil {
		c := *d
		return &c, nil
	}
	return nil, nil
}
func (m *memML) ListDeployments(context.Context, string) ([]domain.MLDeployment, error) {
	return nil, nil
}
func (m *memML) SaveDeployment(_ context.Context, d *domain.MLDeployment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *d
	m.deps[d.ModelID+"/"+d.Env] = &c
	return nil
}
func (m *memML) DeploymentByHost(_ context.Context, host string) (*domain.MLDeployment, error) {
	for _, d := range m.deps {
		if d.Host == host {
			c := *d
			return &c, nil
		}
	}
	return nil, nil
}
func (m *memML) GetStageAction(_ context.Context, run, stage string) (*domain.MLStageAction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.actions[run+"/"+stage]; a != nil {
		c := *a
		c.State = map[string]string{}
		for k, v := range a.State {
			c.State[k] = v
		}
		return &c, nil
	}
	return nil, nil
}
func (m *memML) SaveStageAction(_ context.Context, a *domain.MLStageAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *a
	c.State = map[string]string{}
	for k, v := range a.State {
		c.State[k] = v
	}
	m.actions[a.RunUID+"/"+a.Stage] = &c
	return nil
}
func (m *memML) ListStageActions(_ context.Context, stage, result string) ([]domain.MLStageAction, error) {
	var out []domain.MLStageAction
	for _, a := range m.actions {
		if a.Stage == stage && a.Result == result {
			out = append(out, *a)
		}
	}
	return out, nil
}

// memStore is an in-memory bucket.
type memStore struct {
	fakeStore
	objects map[string][]byte
	copies  []string
}

func (s *memStore) Bucket() string { return "artifacts" }
func (s *memStore) Open(_ context.Context, key string) (io.ReadCloser, int64, error) {
	b, ok := s.objects[key]
	if !ok {
		return nil, 0, errors.New("NoSuchKey")
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}
func (s *memStore) Stat(_ context.Context, key string) (bool, int64, error) {
	b, ok := s.objects[key]
	return ok, int64(len(b)), nil
}
func (s *memStore) List(_ context.Context, prefix string, _ int) ([]string, error) {
	var out []string
	for k := range s.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}
func (s *memStore) Copy(_ context.Context, src, dst string) error {
	s.objects[dst] = s.objects[src]
	s.copies = append(s.copies, dst)
	return nil
}
func (s *memStore) Put(_ context.Context, key, _ string, body []byte) error {
	s.objects[key] = body
	return nil
}

// fakeServingPlane records InferenceServices; ready controls readiness.
type fakeServingPlane struct {
	isvc    map[string]map[string]interface{}
	patches []map[string]interface{}
	secrets map[string]map[string][]byte
	ready   bool
}

func newFakeServingPlane() *fakeServingPlane {
	return &fakeServingPlane{isvc: map[string]map[string]interface{}{}, secrets: map[string]map[string][]byte{}}
}
func (f *fakeServingPlane) EnsureServingNamespace(context.Context, ports.ServingNamespaceSpec) error {
	return nil
}
func (f *fakeServingPlane) ApplyInferenceService(_ context.Context, obj map[string]interface{}) error {
	md := obj["metadata"].(map[string]interface{})
	f.isvc[md["name"].(string)] = obj
	return nil
}
func (f *fakeServingPlane) GetInferenceService(_ context.Context, _, name string) (map[string]interface{}, error) {
	obj := f.isvc[name]
	if obj == nil {
		return nil, nil
	}
	status := "False"
	if f.ready {
		status = "True"
	}
	obj["status"] = map[string]interface{}{
		"conditions": []interface{}{map[string]interface{}{"type": "Ready", "status": status}},
		"components": map[string]interface{}{"predictor": map[string]interface{}{
			"latestCreatedRevision": name + "-predictor-00002", "latestReadyRevision": name + "-predictor-00002"}},
	}
	return obj, nil
}
func (f *fakeServingPlane) PatchInferenceService(_ context.Context, _, _ string, patch map[string]interface{}) error {
	f.patches = append(f.patches, patch)
	return nil
}
func (f *fakeServingPlane) DeleteInferenceService(context.Context, string, string) error { return nil }
func (f *fakeServingPlane) EnsureEndpoint(context.Context, ports.Endpoint) error         { return nil }
func (f *fakeServingPlane) ReadSecret(_ context.Context, ns, name string) (map[string][]byte, bool, error) {
	d, ok := f.secrets[ns+"/"+name]
	return d, ok, nil
}
func (f *fakeServingPlane) UpsertSecret(_ context.Context, ns, name string, _ map[string]string, data map[string][]byte) error {
	f.secrets[ns+"/"+name] = data
	return nil
}

type fakeMetrics struct{ values map[string]float64 }

func (f fakeMetrics) Query(_ context.Context, q string) (float64, bool, error) {
	// The longest matching key wins: an error-rate query contains both the
	// request metric and the 5xx filter, and map order is random.
	best, value, found := "", 0.0, false
	for k, v := range f.values {
		if strings.Contains(q, k) && len(k) > len(best) {
			best, value, found = k, v, true
		}
	}
	return value, found, nil
}

// ---- fixture ---------------------------------------------------------------------

type stageFixture struct {
	ctl     *MLStageController
	ml      *memML
	store   *memStore
	plane   *fakeServingPlane
	host    *fakeCluster
	clock   time.Time
	p       *domain.DataPipeline
	metrics *fakeMetrics
}

func newStageFixture(t *testing.T, deploy domain.DeploySpec) *stageFixture {
	t.Helper()
	spec := mlSpec()
	spec.ML.Deploy = deploy
	if !deploy.Staging {
		spec.Steps = spec.Steps[:4] // no smoke test
	}
	pipes := newMemPipelines()
	p := &domain.DataPipeline{ID: "p1", TenantID: "tenant-a", Name: "fraud", Type: domain.PipelineTypeML, Namespace: testNS, CurrentVersion: 1}
	_ = pipes.CreatePipeline(context.Background(), p, &domain.DataPipelineVersion{Version: 1, Mode: domain.ModeForm, Spec: &spec})
	f := &stageFixture{ml: newMemML(), plane: newFakeServingPlane(), host: &fakeCluster{}, p: p,
		clock:   time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC),
		metrics: &fakeMetrics{values: map[string]float64{}},
		store: &memStore{objects: map[string][]byte{
			"tenants/tenant-a/run1/train/model/model.joblib": []byte("weights"),
			"tenants/tenant-a/run1/train/model/meta.json":    []byte("{}"),
			"tenants/tenant-a/run1/evaluate/scorecard":       []byte(`{"accuracy": 0.91, "p95_latency_ms": 120, "slices": {"eu": 0.9}}`),
		}}}
	plane := newFakePlane()
	plane.secrets[testNS+"/"+ArtifactSecretName] = map[string][]byte{"accessKey": []byte("AKIA"), "secretKey": []byte("s")}
	serving := NewServingService(f.ml, f.plane, plane, f.store, f.metrics,
		ServingConfig{Domain: "models.example.com", Gateway: "kourier-internal.kourier-system.svc.cluster.local:80", AuthURL: "http://wm/auth"})
	f.ctl = NewMLStageController(pipes, f.ml, f.store, &fakeRegistry{clusters: map[string]*fakeCluster{"host": f.host}}, serving, slog.New(slog.NewTextHandler(io.Discard, nil)))
	f.ctl.now = func() time.Time { return f.clock }
	return f
}

// run builds the watcher's record of run uid waiting on the given stages.
func (f *stageFixture) run(uid string, waiting ...string) *domain.WorkflowRecord {
	pid, ver := f.p.ID, 1
	rec := &domain.WorkflowRecord{UID: uid, ClusterID: "host", Namespace: testNS, Name: "dp-fraud-" + uid, Phase: domain.PhaseRunning,
		Source: domain.SourceDataPipeline, DataPipelineID: &pid, DataPipelineVersion: &ver,
		DAGSnapshot: []domain.DAGNode{
			{ID: "n1", DisplayName: "train", Type: "Pod", Phase: domain.PhaseSucceeded,
				Artifacts: []domain.ArtifactRef{{Name: "model", Key: "tenants/tenant-a/run1/train/model"}}},
			{ID: "n2", DisplayName: "evaluate", Type: "Pod", Phase: domain.PhaseSucceeded,
				Artifacts: []domain.ArtifactRef{{Name: "scorecard", Key: "tenants/tenant-a/run1/evaluate/scorecard"}}},
		}}
	for _, st := range waiting {
		rec.DAGSnapshot = append(rec.DAGSnapshot, domain.DAGNode{ID: st, DisplayName: st, Type: "Suspend",
			Phase: domain.PhaseRunning, TemplateName: domain.MLStageTemplate(st)})
	}
	return rec
}

func (f *stageFixture) completed(t *testing.T, stage string) completedNode {
	t.Helper()
	c, ok := f.host.completed[domain.MLStageTemplate(stage)]
	if !ok {
		t.Fatalf("stage %s wasn't completed (completed: %v)", stage, f.host.completed)
	}
	return c
}

// ---- tests --------------------------------------------------------------------------

func TestMLStages_RegisterCopiesModelOnceAndGates(t *testing.T) {
	f := newStageFixture(t, domain.DeploySpec{Enabled: false})
	ctx := context.Background()

	f.ctl.Handle(ctx, f.run("run-1", domain.StageRegister))
	reg := f.completed(t, domain.StageRegister)
	if !reg.Succeeded || reg.Outputs["version"] != "1" || reg.Outputs["uri"] != "s3://artifacts/models/tenant-a/fraud-detector/v1/" {
		t.Fatalf("register = %+v", reg)
	}
	for _, key := range []string{"models/tenant-a/fraud-detector/v1/model/model.joblib", "models/tenant-a/fraud-detector/v1/model/meta.json",
		"models/tenant-a/fraud-detector/v1/eval_scorecard.json", "models/tenant-a/fraud-detector/v1/lineage.json"} {
		if _, ok := f.store.objects[key]; !ok {
			t.Errorf("missing %s", key)
		}
	}
	if !strings.Contains(string(f.store.objects["models/tenant-a/fraud-detector/v1/lineage.json"]), `"workflow": "dp-fraud-run-1"`) {
		t.Fatal("lineage doesn't name the run")
	}

	// Replaying the same run (restart, resync) registers nothing new.
	delete(f.host.completed, domain.MLStageTemplate(domain.StageRegister))
	f.ml.actions = map[string]*domain.MLStageAction{} // even with its action record lost
	f.ctl.Handle(ctx, f.run("run-1", domain.StageRegister))
	if f.completed(t, domain.StageRegister).Outputs["version"] != "1" {
		t.Fatal("a replayed run registered a second version")
	}
	// A new run gets v2.
	f.ctl.Handle(ctx, f.run("run-2", domain.StageRegister))
	if f.completed(t, domain.StageRegister).Outputs["version"] != "2" {
		t.Fatal("second run didn't get v2")
	}

	f.ctl.Handle(ctx, f.run("run-2", domain.StageGate))
	gate := f.completed(t, domain.StageGate)
	if !gate.Succeeded || gate.Outputs["gate"] != "passed" {
		t.Fatalf("gate = %+v", gate)
	}
	v2, _ := f.ml.GetModelVersion(ctx, "model-1", 2)
	if v2.Status != domain.ModelCandidate || v2.Scorecard["slices.eu"] != 0.9 {
		t.Fatalf("v2 = %+v", v2)
	}
}

func TestMLStages_FailedGateKeepsVersionRejected(t *testing.T) {
	f := newStageFixture(t, domain.DeploySpec{Enabled: false})
	f.store.objects["tenants/tenant-a/run1/evaluate/scorecard"] = []byte(`{"accuracy": 0.5, "p95_latency_ms": 120}`)
	ctx := context.Background()
	f.ctl.Handle(ctx, f.run("run-1", domain.StageRegister))
	f.ctl.Handle(ctx, f.run("run-1", domain.StageGate))
	gate := f.completed(t, domain.StageGate)
	// The node succeeds (registration stands); deployment is skipped by
	// the `when` on gate=failed.
	if !gate.Succeeded || gate.Outputs["gate"] != "failed" || !strings.Contains(gate.Outputs["reason"], "accuracy") {
		t.Fatalf("gate = %+v", gate)
	}
	v1, _ := f.ml.GetModelVersion(ctx, "model-1", 1)
	if v1.Status != domain.ModelRejected || v1.GateResult == nil || v1.GateResult.Passed {
		t.Fatalf("v1 = %+v", v1)
	}
}

func TestEvaluateGate_Champion(t *testing.T) {
	g := domain.GateSpec{Metrics: []domain.MetricThreshold{{Name: "accuracy", Op: ">=", Threshold: 0.8}, {Name: "p95", Op: "<=", Threshold: 300}},
		CompareToChampion: true, MaxRegression: 0.01}
	champ := &domain.MLModelVersion{Version: 3, Scorecard: map[string]float64{"accuracy": 0.92, "p95": 100}}
	now := time.Now()
	if r := EvaluateGate(g, map[string]float64{"accuracy": 0.915, "p95": 105}, champ, now); r.Passed {
		t.Fatalf("p95 regressed beyond the tolerance but passed: %+v", r)
	}
	if r := EvaluateGate(g, map[string]float64{"accuracy": 0.915, "p95": 100.5}, champ, now); !r.Passed || *r.Against != 3 {
		t.Fatalf("within tolerance should pass: %+v", r)
	}
	if r := EvaluateGate(g, map[string]float64{"accuracy": 0.95}, nil, now); r.Passed {
		t.Fatal("a missing metric passed")
	}
}

func TestMLStages_CanaryPromoteAndRollback(t *testing.T) {
	deploy := domain.DeploySpec{Enabled: true, CanaryPercent: 20, AnalysisMinutes: 5, MaxErrorRate: 0.01, MinReplicas: 0, MaxReplicas: 2}
	f := newStageFixture(t, deploy)
	ctx := context.Background()

	// v1: the first deployment goes straight to 100%.
	f.ctl.Handle(ctx, f.run("run-1", domain.StageRegister))
	f.ctl.Handle(ctx, f.run("run-1", domain.StageGate))
	f.ctl.Handle(ctx, f.run("run-1", domain.StageDeployCanary)) // applies
	if _, done := f.host.completed[domain.MLStageTemplate(domain.StageDeployCanary)]; done {
		t.Fatal("deploy completed before the service was ready")
	}
	isvc := f.plane.isvc["fraud-detector"]
	pred := isvc["spec"].(map[string]interface{})["predictor"].(map[string]interface{})
	if pred["canaryTrafficPercent"] != nil || pred["model"].(map[string]interface{})["storageUri"] != "s3://artifacts/models/tenant-a/fraud-detector/v1/model" {
		t.Fatalf("first deployment = %v", pred)
	}
	f.plane.ready = true
	f.ctl.Handle(ctx, f.run("run-1", domain.StageDeployCanary))
	if c := f.completed(t, domain.StageDeployCanary); c.Outputs["mode"] != "full" {
		t.Fatalf("deploy-canary = %+v", c)
	}
	f.ctl.Handle(ctx, f.run("run-1", domain.StageAnalyze))
	if c := f.completed(t, domain.StageAnalyze); c.Outputs["verdict"] != "skipped" {
		t.Fatalf("analysis of a first deployment = %+v", c)
	}
	f.ctl.Handle(ctx, f.run("run-1", domain.StagePromote))
	m, _ := f.ml.FindModel(ctx, "tenant-a", "fraud-detector")
	if m.ProductionVersion == nil || *m.ProductionVersion != 1 {
		t.Fatalf("production = %v", m.ProductionVersion)
	}

	// v2: a canary at 20%, rolled back when its error rate is too high.
	f.host.completed = nil
	f.plane.ready = false
	f.ctl.Handle(ctx, f.run("run-2", domain.StageRegister))
	f.ctl.Handle(ctx, f.run("run-2", domain.StageGate))
	f.ctl.Handle(ctx, f.run("run-2", domain.StageDeployCanary))
	pred = f.plane.isvc["fraud-detector"]["spec"].(map[string]interface{})["predictor"].(map[string]interface{})
	if pred["canaryTrafficPercent"] != int64(20) {
		t.Fatalf("canary split = %v", pred["canaryTrafficPercent"])
	}
	f.plane.ready = true
	f.ctl.Handle(ctx, f.run("run-2", domain.StageDeployCanary))
	if c := f.completed(t, domain.StageDeployCanary); c.Outputs["mode"] != "canary" {
		t.Fatalf("deploy-canary = %+v", c)
	}
	f.ctl.Handle(ctx, f.run("run-2", domain.StageAnalyze)) // window starts
	if _, done := f.host.completed[domain.MLStageTemplate(domain.StageAnalyze)]; done {
		t.Fatal("analysis finished before its window")
	}
	f.clock = f.clock.Add(6 * time.Minute)
	f.metrics.values[`response_code_class="5xx"`] = 30
	f.metrics.values["revision_request_count"] = 1000
	f.ctl.Handle(ctx, f.run("run-2", domain.StageAnalyze))
	an := f.completed(t, domain.StageAnalyze)
	if an.Succeeded || !strings.Contains(an.Message, "error rate 3.00%") {
		t.Fatalf("analysis = %+v", an)
	}
	last := f.plane.patches[len(f.plane.patches)-1]["spec"].(map[string]interface{})["predictor"].(map[string]interface{})
	if last["canaryTrafficPercent"] != int64(0) {
		t.Fatalf("rollback patch = %v", last)
	}
	dep, _ := f.ml.GetDeployment(ctx, m.ID, domain.EnvProduction)
	if dep.Status != domain.DeployRolledBack || *dep.Version != 1 {
		t.Fatalf("deployment after rollback = %+v", dep)
	}
	v2, _ := f.ml.GetModelVersion(ctx, m.ID, 2)
	if v2.Status != domain.ModelRolledBack {
		t.Fatalf("v2 status = %s", v2.Status)
	}
}

func TestMLStages_ApprovalWaitsForAPerson(t *testing.T) {
	f := newStageFixture(t, domain.DeploySpec{Enabled: true, RequireApproval: true})
	ctx := context.Background()
	f.ctl.Handle(ctx, f.run("run-1", domain.StageApprove))
	if len(f.host.completed) != 0 {
		t.Fatal("approval completed by itself")
	}
	if err := f.ctl.Decide(ctx, "run-1", true, "admin@tenant-a"); err != nil {
		t.Fatal(err)
	}
	if c := f.completed(t, domain.StageApprove); !c.Succeeded || !strings.Contains(c.Message, "admin@tenant-a") {
		t.Fatalf("approval = %+v", c)
	}
	if err := f.ctl.Decide(ctx, "run-1", true, "x"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("second decision = %v", err)
	}
}

func TestMLStages_IgnoresStagesOutsideTheSpec(t *testing.T) {
	// Deployment is off, so this version has no deploy stage: a suspend
	// node named like one (e.g. from hand-written YAML) does nothing.
	f := newStageFixture(t, domain.DeploySpec{Enabled: false})
	f.ctl.Handle(context.Background(), f.run("run-1", domain.StageDeployCanary))
	if len(f.host.completed) != 0 || len(f.plane.isvc) != 0 {
		t.Fatal("acted on a stage the pipeline doesn't have")
	}
}

func TestServing_AuthorizeChecksHostAndToken(t *testing.T) {
	f := newStageFixture(t, domain.DeploySpec{Enabled: true})
	ctx := context.Background()
	f.ctl.Handle(ctx, f.run("run-1", domain.StageRegister))
	f.ctl.Handle(ctx, f.run("run-1", domain.StageGate))
	f.ctl.Handle(ctx, f.run("run-1", domain.StageDeployCanary))
	host := "fraud-detector.tenant-a.models.example.com"
	token := string(f.plane.secrets["kubeopera-serve-tenant-a/endpoint-fraud-detector"]["token"])
	s := f.ctl.serving
	if token == "" || !s.Authorize(ctx, host, "Bearer "+token) {
		t.Fatal("valid token refused")
	}
	if s.Authorize(ctx, host, "Bearer wrong") || s.Authorize(ctx, "other.tenant-b.models.example.com", "Bearer "+token) || s.Authorize(ctx, host, "") {
		t.Fatal("bad token, wrong host or no token accepted")
	}
}

func TestParseScorecard(t *testing.T) {
	got, err := ParseScorecard([]byte(`{"accuracy": 0.9, "fair": true, "name": "x", "per_class": {"a": 0.8}}`))
	if err != nil || got["accuracy"] != 0.9 || got["fair"] != 1 || got["per_class.a"] != 0.8 || len(got) != 3 {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := ParseScorecard([]byte(`[1,2]`)); err == nil {
		t.Fatal("a list was accepted")
	}
}
