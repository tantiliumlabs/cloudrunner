package services

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/cicdgateway"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

func ts(min int) *time.Time {
	t := time.Date(2026, 10, 1, 12, min, 0, 0, time.UTC)
	return &t
}

func threeEnvSpec() *domain.RunSpec {
	return &domain.RunSpec{Commit: "abc1234", Pipeline: domain.PipelineSnapshot{
		ID: "p1", TenantID: "t1", Name: "Web App", Repository: "acme/web", Provider: "github",
		Environments: []domain.EnvironmentSpec{
			{Position: 0, Name: "dev", AppID: "a-dev"},
			{Position: 1, Name: "staging", AppID: "a-stg", RequiresApproval: true},
			{Position: 2, Name: "prod", AppID: "a-prod", RequiresApproval: true},
		},
	}}
}

func node(id, tmpl, typ, phase string, env string, started int) ports.WorkflowNode {
	n := ports.WorkflowNode{ID: id, TemplateName: tmpl, DisplayName: tmpl, Type: typ, Phase: phase, StartedAt: ts(started), Inputs: map[string]string{}, Outputs: map[string]string{}}
	if env != "" {
		n.Inputs["env"] = env
	}
	if phase == "Succeeded" || phase == "Failed" || phase == "Error" {
		n.FinishedAt = ts(started + 1)
	}
	return n
}

func stageByName(t *testing.T, st runState, name string) stageState {
	t.Helper()
	for _, s := range st.Stages {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no stage %q in %+v", name, st.Stages)
	return stageState{}
}

func TestExpectedStages_OrderAndGates(t *testing.T) {
	var names []string
	for _, s := range expectedStages(threeEnvSpec()) {
		names = append(names, s.Name)
	}
	want := []string{"build", "scan", "deploy-dev", "approve-staging", "deploy-staging", "approve-prod", "deploy-prod"}
	if len(names) != len(want) {
		t.Fatalf("stages = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("stages = %v, want %v", names, want)
		}
	}
}

func TestMapWorkflow_PausedAtStagingGate(t *testing.T) {
	build := node("n1", "build", "Pod", "Succeeded", "", 0)
	build.Outputs["digest"] = "sha256:deadbeef"
	wf := &ports.WorkflowSnapshot{Phase: "Running", Nodes: []ports.WorkflowNode{
		{ID: "root", TemplateName: "main", Type: "DAG", Phase: "Running"},
		build,
		node("n2", "scan", "Pod", "Succeeded", "", 2),
		{ID: "p0", TemplateName: "promote", Type: "Steps", Phase: "Running", Inputs: map[string]string{"index": "0"}},
		node("n3", "approval", "Skipped", "Skipped", "dev", 4),
		node("n4", "deploy", "Retry", "Succeeded", "dev", 4),
		node("n5", "deploy", "Pod", "Succeeded", "dev", 4),
		node("n6", "approval", "Suspend", "Running", "staging", 6),
	}}

	st := mapWorkflow(wf, threeEnvSpec())

	if st.Status != domain.RunAwaitingApproval {
		t.Fatalf("run status = %s, want awaiting_approval", st.Status)
	}
	if st.Digest != "sha256:deadbeef" {
		t.Fatalf("digest = %q", st.Digest)
	}
	for name, want := range map[string]string{
		"build": domain.RunSuccess, "scan": domain.RunSuccess, "deploy-dev": domain.RunSuccess,
		"approve-staging": domain.RunAwaitingApproval, "deploy-staging": domain.RunQueued,
		"approve-prod": domain.RunQueued, "deploy-prod": domain.RunQueued,
	} {
		if got := stageByName(t, st, name).Status; got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if stageByName(t, st, "deploy-dev").PodNode == nil || stageByName(t, st, "deploy-dev").PodNode.ID != "n5" {
		t.Error("deploy-dev logs must come from its Pod node, not the Retry node")
	}
}

func TestMapWorkflow_RetriedDeploy_UsesRetryOutcomeAndLatestAttempt(t *testing.T) {
	wf := &ports.WorkflowSnapshot{Phase: "Running", Nodes: []ports.WorkflowNode{
		node("n1", "build", "Pod", "Succeeded", "", 0),
		node("n2", "scan", "Pod", "Succeeded", "", 2),
		node("r", "deploy", "Retry", "Running", "dev", 4),
		node("a1", "deploy", "Pod", "Error", "dev", 4),
		node("a2", "deploy", "Pod", "Running", "dev", 6),
	}}
	st := mapWorkflow(wf, threeEnvSpec())
	dev := stageByName(t, st, "deploy-dev")
	if dev.Status != domain.RunRunning || dev.PodNode.ID != "a2" {
		t.Fatalf("deploy-dev = %s from %s, want running from the latest attempt a2", dev.Status, dev.PodNode.ID)
	}
	if st.Status != domain.RunRunning {
		t.Fatalf("run status = %s", st.Status)
	}
}

func TestMapWorkflow_ScanFailed_LaterStagesSkipped(t *testing.T) {
	scan := node("n2", "scan", "Pod", "Failed", "", 2)
	scan.Message = "Error (exit code 1)"
	wf := &ports.WorkflowSnapshot{Phase: "Failed", FinishedAt: ts(3), Nodes: []ports.WorkflowNode{
		node("n1", "build", "Pod", "Succeeded", "", 0),
		scan,
	}}
	st := mapWorkflow(wf, threeEnvSpec())
	if st.Status != domain.RunFailed {
		t.Fatalf("run status = %s", st.Status)
	}
	if st.Reason != "scan: Error (exit code 1)" {
		t.Fatalf("reason = %q", st.Reason)
	}
	for _, name := range []string{"deploy-dev", "approve-staging", "deploy-prod"} {
		if got := stageByName(t, st, name).Status; got != domain.RunSkipped {
			t.Errorf("%s = %s, want skipped", name, got)
		}
	}
}

func TestMapWorkflow_RejectedAtGate_Failed(t *testing.T) {
	gate := node("g", "approval", "Suspend", "Failed", "staging", 6)
	gate.Message = "Stopped with strategy 'Stop'"
	wf := &ports.WorkflowSnapshot{Phase: "Failed", Shutdown: "Stop", Message: "Stopped with strategy 'Stop'", FinishedAt: ts(7), Nodes: []ports.WorkflowNode{
		node("n1", "build", "Pod", "Succeeded", "", 0),
		node("n2", "scan", "Pod", "Succeeded", "", 2),
		node("d", "deploy", "Pod", "Succeeded", "dev", 4),
		gate,
	}}
	st := mapWorkflow(wf, threeEnvSpec())
	if st.Status != domain.RunFailed {
		t.Fatalf("run status = %s, want failed", st.Status)
	}
	if got := stageByName(t, st, "approve-staging").Status; got != domain.RunFailed {
		t.Fatalf("approve-staging = %s", got)
	}
	if got := stageByName(t, st, "deploy-prod").Status; got != domain.RunSkipped {
		t.Fatalf("deploy-prod = %s", got)
	}
}

func TestMapWorkflow_Terminated_Cancelled(t *testing.T) {
	wf := &ports.WorkflowSnapshot{Phase: "Failed", Shutdown: "Terminate", FinishedAt: ts(1), Nodes: []ports.WorkflowNode{
		node("n1", "build", "Pod", "Running", "", 0),
	}}
	st := mapWorkflow(wf, threeEnvSpec())
	if st.Status != domain.RunCancelled {
		t.Fatalf("run status = %s, want cancelled", st.Status)
	}
	for _, s := range st.Stages {
		if s.Status != domain.RunCancelled {
			t.Errorf("%s = %s, want cancelled", s.Name, s.Status)
		}
	}
}

func TestMapWorkflow_NotStarted_Queued(t *testing.T) {
	st := mapWorkflow(&ports.WorkflowSnapshot{}, threeEnvSpec())
	if st.Status != domain.RunQueued {
		t.Fatalf("run status = %s", st.Status)
	}
}

// ─── Fakes ───────────────────────────────────────────────────────────────────

type memExecRepo struct {
	m map[string]*domain.PipelineExecution
}

func (r *memExecRepo) CreateExecution(ctx context.Context, e *domain.PipelineExecution) error {
	r.m[e.RunID] = e
	return nil
}
func (r *memExecRepo) GetExecution(ctx context.Context, runID string) (*domain.PipelineExecution, error) {
	return r.m[runID], nil
}
func (r *memExecRepo) UpdateExecution(ctx context.Context, e *domain.PipelineExecution) error {
	r.m[e.RunID] = e
	return nil
}
func (r *memExecRepo) ListActiveExecutions(ctx context.Context, tenantID string) ([]*domain.PipelineExecution, error) {
	var out []*domain.PipelineExecution
	for _, e := range r.m {
		if e.TenantID == tenantID && (e.Status == domain.RunQueued || e.Status == domain.RunRunning) {
			out = append(out, e)
		}
	}
	return out, nil
}

type fakeEngine struct {
	submitted []ports.WorkflowSubmission
	wf        *ports.WorkflowSnapshot
}

func (f *fakeEngine) Submit(ctx context.Context, s ports.WorkflowSubmission) (string, error) {
	f.submitted = append(f.submitted, s)
	return "ci-abcde", nil
}
func (f *fakeEngine) Resume(ctx context.Context, name, env string) error { return nil }
func (f *fakeEngine) Stop(ctx context.Context, name string) error        { return nil }
func (f *fakeEngine) Terminate(ctx context.Context, name string) error   { return nil }
func (f *fakeEngine) Get(ctx context.Context, name string) (*ports.WorkflowSnapshot, error) {
	if f.wf == nil {
		return nil, errors.New("not found")
	}
	return f.wf, nil
}
func (f *fakeEngine) Watch(ctx context.Context, handle func(*ports.WorkflowSnapshot)) error {
	return nil
}
func (f *fakeEngine) NodeLogs(ctx context.Context, name string, n ports.WorkflowNode, tail int) (string, error) {
	return "log of " + n.ID, nil
}

type fakeSecrets struct{ deletedRuns []string }

func (f *fakeSecrets) EnsurePipelineGitSecret(ctx context.Context, tenantID, pipelineID, gitToken string) error {
	return nil
}
func (f *fakeSecrets) PipelineGitSecret(ctx context.Context, tenantID, pipelineID string) (string, string, error) {
	return "git-creds-pipeline-" + pipelineID, "tok", nil
}
func (f *fakeSecrets) DeletePipelineGitSecret(ctx context.Context, pipelineID string) error {
	return nil
}
func (f *fakeSecrets) CreateRunTokenSecret(ctx context.Context, runID, token string) (string, error) {
	return "ci-run-" + runID, nil
}
func (f *fakeSecrets) DeleteRunTokenSecret(ctx context.Context, runID string) error {
	f.deletedRuns = append(f.deletedRuns, runID)
	return nil
}

type fakeDeployer struct {
	setImages []string
	rollout   *ports.AppRollout
	err       error
}

func (f *fakeDeployer) SetAppImage(ctx context.Context, tenantID, appID, image, runID string) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.setImages = append(f.setImages, tenantID+"/"+appID+"="+image)
	return 42, nil
}
func (f *fakeDeployer) Rollout(ctx context.Context, tenantID, appID, image string, generation int64) (*ports.AppRollout, error) {
	return f.rollout, nil
}

type fakeReporter struct{ reports []cicdgateway.RunReport }

func (f *fakeReporter) ReportRun(ctx context.Context, runID string, r cicdgateway.RunReport) error {
	f.reports = append(f.reports, r)
	return nil
}

type runFixture struct {
	svc      *PipelineRunService
	repo     *memExecRepo
	engine   *fakeEngine
	secrets  *fakeSecrets
	deployer *fakeDeployer
	reporter *fakeReporter
}

func newRunFixture() *runFixture {
	f := &runFixture{
		repo: &memExecRepo{m: map[string]*domain.PipelineExecution{}}, engine: &fakeEngine{},
		secrets: &fakeSecrets{}, deployer: &fakeDeployer{}, reporter: &fakeReporter{},
	}
	f.svc = NewPipelineRunService(f.repo, f.engine, f.secrets, f.deployer, f.reporter, "http://build-service:8098")
	return f
}

func startReq() StartRunRequest {
	s := threeEnvSpec()
	return StartRunRequest{RunID: "11111111-2222-3333-4444-555555555555", Commit: "abc1234def5678", Branch: "main", Pipeline: s.Pipeline}
}

func TestStart_SubmitsServerComputedParameters(t *testing.T) {
	f := newRunFixture()
	if err := f.svc.Start(context.Background(), startReq()); err != nil {
		t.Fatal(err)
	}
	if len(f.engine.submitted) != 1 {
		t.Fatalf("submitted %d workflows", len(f.engine.submitted))
	}
	p := f.engine.submitted[0].Parameters
	for k, want := range map[string]string{
		"image_repo":       "registry.example.com:5000/tenant-t1/web-app",
		"image_tag":        "abc1234def56-11111111",
		"push_secret_name": "tenant-t1-registry-push",
		"git_secret_name":  "git-creds-pipeline-p1",
		"repo_url":         "https://github.com/acme/web.git",
		"run_token_secret": "ci-run-11111111-2222-3333-4444-555555555555",
		"env_count":        "3",
	} {
		if p[k] != want {
			t.Errorf("param %s = %q, want %q", k, p[k], want)
		}
	}
	// Only names and gates go into the workflow -- never app or vCluster ids.
	var envs []map[string]interface{}
	if err := json.Unmarshal([]byte(p["environments"]), &envs); err != nil {
		t.Fatal(err)
	}
	if _, leaked := envs[0]["app_id"]; leaked || envs[1]["requires_approval"] != true {
		t.Fatalf("environments param = %s", p["environments"])
	}
	exec := f.repo.m["11111111-2222-3333-4444-555555555555"]
	if exec.WorkflowName != "ci-abcde" || exec.RunTokenHash == "" {
		t.Fatalf("execution = %+v", exec)
	}
}

func TestStart_RejectsUnsafeInput(t *testing.T) {
	for name, mutate := range map[string]func(*StartRunRequest){
		"non-hex commit":       func(r *StartRunRequest) { r.Commit = "main; rm -rf /" },
		"dockerfile escape":    func(r *StartRunRequest) { r.Pipeline.DockerfilePath = "../../etc/Dockerfile" },
		"bad environment name": func(r *StartRunRequest) { r.Pipeline.Environments[0].Name = "Prod!" },
		"bad severity":         func(r *StartRunRequest) { r.Pipeline.ScanSeverity = "CRITICAL;HIGH" },
		"unknown provider":     func(r *StartRunRequest) { r.Pipeline.Provider = "bitbucket" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRunFixture()
			req := startReq()
			mutate(&req)
			if err := f.svc.Start(context.Background(), req); !errors.Is(err, ErrInvalidRun) {
				t.Fatalf("err = %v, want ErrInvalidRun", err)
			}
			if len(f.engine.submitted) != 0 {
				t.Fatal("nothing may be submitted for an invalid run")
			}
		})
	}
}

func TestStart_Idempotent(t *testing.T) {
	f := newRunFixture()
	_ = f.svc.Start(context.Background(), startReq())
	_ = f.svc.Start(context.Background(), startReq())
	if len(f.engine.submitted) != 1 {
		t.Fatalf("a repeated start submitted %d workflows", len(f.engine.submitted))
	}
}

func TestRunToken_OnlyThisRunWhileActive(t *testing.T) {
	f := newRunFixture()
	ctx := context.Background()
	_ = f.svc.Start(ctx, startReq())
	exec := f.repo.m[startReq().RunID]
	exec.RunTokenHash = hashToken("good")

	if err := f.svc.VerifyRunToken(ctx, exec.RunID, "good"); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	if err := f.svc.VerifyRunToken(ctx, exec.RunID, "bad"); err == nil {
		t.Fatal("wrong token accepted")
	}
	if err := f.svc.VerifyRunToken(ctx, "other-run", "good"); err == nil {
		t.Fatal("token accepted for another run")
	}
	exec.Status = domain.RunSuccess
	if err := f.svc.VerifyRunToken(ctx, exec.RunID, "good"); err == nil {
		t.Fatal("token accepted after the run finished")
	}
}

func TestDeploy_UsesFrozenSpecAndDigestPinnedImage(t *testing.T) {
	f := newRunFixture()
	ctx := context.Background()
	_ = f.svc.Start(ctx, startReq())
	exec := f.repo.m[startReq().RunID]
	exec.ImageDigest = "sha256:feed"

	image, err := f.svc.DeployEnvironment(ctx, exec.RunID, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := "registry.example.com:5000/tenant-t1/web-app:abc1234def56-11111111@sha256:feed"
	if image != want || f.deployer.setImages[0] != "t1/a-stg="+want {
		t.Fatalf("deployed %v, want t1/a-stg=%s", f.deployer.setImages, want)
	}
	if exec.DeployGenerations[1] != 42 {
		t.Fatalf("generation not recorded: %v", exec.DeployGenerations)
	}

	f.deployer.rollout = &ports.AppRollout{Phase: "ready"}
	r, err := f.svc.DeployStatus(ctx, exec.RunID, 1)
	if err != nil || r.Phase != "ready" {
		t.Fatalf("rollout = %+v, %v", r, err)
	}
	if _, err := f.svc.DeployStatus(ctx, exec.RunID, 2); !errors.Is(err, ErrInvalidRun) {
		t.Fatalf("status of a never-deployed environment: err = %v", err)
	}
	if _, err := f.svc.DeployEnvironment(ctx, exec.RunID, 7); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("unknown environment position: err = %v", err)
	}
}

func TestSync_ReportsAndCleansUpOnCompletion(t *testing.T) {
	f := newRunFixture()
	ctx := context.Background()
	_ = f.svc.Start(ctx, startReq())
	runID := startReq().RunID

	scan := node("n2", "scan", "Pod", "Failed", "", 2)
	wf := &ports.WorkflowSnapshot{Name: "ci-abcde", RunID: runID, Phase: "Failed", FinishedAt: ts(3), Nodes: []ports.WorkflowNode{
		node("n1", "build", "Pod", "Succeeded", "", 0), scan,
	}}
	f.svc.Sync(ctx, wf)

	last := f.reporter.reports[len(f.reporter.reports)-1]
	if last.Status != domain.RunFailed {
		t.Fatalf("reported status = %s", last.Status)
	}
	var scanReport *cicdgateway.StageReport
	for i := range last.Stages {
		if last.Stages[i].Name == "scan" {
			scanReport = &last.Stages[i]
		}
	}
	if scanReport == nil || scanReport.LogExcerpt == nil || *scanReport.LogExcerpt != "log of n2" {
		t.Fatalf("failed scan stage must carry a log excerpt: %+v", scanReport)
	}
	if len(f.secrets.deletedRuns) != 1 {
		t.Fatal("run token secret must be deleted when the run ends")
	}
	if f.repo.m[runID].Status != domain.RunFailed {
		t.Fatalf("execution status = %s", f.repo.m[runID].Status)
	}

	n := len(f.reporter.reports)
	f.svc.Sync(ctx, wf) // informer resync of a finished run
	if len(f.reporter.reports) != n {
		t.Fatal("a finished run must not be re-reported")
	}
}

func TestSetImageRegistry(t *testing.T) {
	t.Cleanup(func() { imageRegistry = DefaultImageRegistry })

	SetImageRegistry("")
	if imageRegistry != DefaultImageRegistry {
		t.Fatalf("blank must keep the default, got %q", imageRegistry)
	}
	SetImageRegistry(" registry.example.org:5000/ ")
	if imageRegistry != "registry.example.org:5000" {
		t.Fatalf("got %q", imageRegistry)
	}
}
