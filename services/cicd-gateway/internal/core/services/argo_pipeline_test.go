package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// memRepo is an in-memory ports.PipelineRepository with the same tenant
// scoping rules as the Postgres one.
type memRepo struct {
	mu        sync.Mutex // the commit status poster reads concurrently
	pipelines map[string]*domain.Pipeline
	runs      map[string]*domain.PipelineRun
	approvals []domain.StageApproval
	nextID    int
}

func newMemRepo() *memRepo {
	return &memRepo{pipelines: map[string]*domain.Pipeline{}, runs: map[string]*domain.PipelineRun{}}
}

func (m *memRepo) id(prefix string) string { m.nextID++; return fmt.Sprintf("%s-%d", prefix, m.nextID) }

func (m *memRepo) CreatePipeline(ctx context.Context, p *domain.Pipeline) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p.ID = m.id("pipe")
	m.pipelines[p.ID] = p
	return nil
}
func (m *memRepo) UpdatePipeline(ctx context.Context, p *domain.Pipeline) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pipelines[p.ID] = p
	return nil
}
func (m *memRepo) GetPipeline(ctx context.Context, tenantID, id string) (*domain.Pipeline, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getPipeline(tenantID, id)
}
func (m *memRepo) getPipeline(tenantID, id string) (*domain.Pipeline, error) {
	p, ok := m.pipelines[id]
	if !ok || (tenantID != "" && p.TenantID != tenantID) {
		return nil, errors.New("not found")
	}
	return p, nil
}
func (m *memRepo) GetPipelineUnscoped(ctx context.Context, id string) (*domain.Pipeline, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getPipeline("", id)
}
func (m *memRepo) FindPipelineByRepository(ctx context.Context, repository string) (*domain.Pipeline, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.pipelines {
		if p.Engine != domain.EngineArgo && p.Repository == domain.NormalizeRepository(repository) {
			return p, nil
		}
	}
	return nil, nil
}
func (m *memRepo) ListPipelinesByRepository(ctx context.Context, repository string) ([]*domain.Pipeline, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*domain.Pipeline
	for _, p := range m.pipelines {
		if p.Repository == domain.NormalizeRepository(repository) {
			out = append(out, p)
		}
	}
	return out, nil
}
func (m *memRepo) ListPipelines(ctx context.Context, tenantID, clusterID string, page, limit int) ([]*domain.Pipeline, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*domain.Pipeline
	for _, p := range m.pipelines {
		if tenantID == "" || p.TenantID == tenantID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
func (m *memRepo) DeletePipeline(ctx context.Context, tenantID, id string) error { return nil }
func (m *memRepo) ReplaceEnvironments(ctx context.Context, pipelineID string, envs []domain.PipelineEnvironment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pipelines[pipelineID].Environments = envs
	return nil
}
func (m *memRepo) CreateRun(ctx context.Context, r *domain.PipelineRun) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r.ID = m.id("run")
	m.runs[r.ID] = r
	return nil
}
func (m *memRepo) GetRun(ctx context.Context, id string) (*domain.PipelineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[id]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *r
	return &cp, nil
}
func (m *memRepo) FindRunByCommit(ctx context.Context, pipelineID, commit string) (*domain.PipelineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runs {
		if r.PipelineID == pipelineID && r.Commit == commit {
			cp := *r
			return &cp, nil
		}
	}
	return nil, nil
}
func (m *memRepo) ListRunsByCommit(ctx context.Context, tenantID, repository, commit string) ([]*domain.PipelineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*domain.PipelineRun
	for _, r := range m.runs {
		p := m.pipelines[r.PipelineID]
		if p != nil && p.TenantID == tenantID && p.Repository == repository && r.Commit == commit {
			cp := *r
			out = append(out, &cp)
		}
	}
	return out, nil
}
func (m *memRepo) ListRunsByPipeline(ctx context.Context, pipelineID string, limit int) ([]*domain.PipelineRun, error) {
	return nil, nil
}
func (m *memRepo) LatestRuns(ctx context.Context, pipelineIDs []string) ([]*domain.PipelineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := map[string]bool{}
	for _, id := range pipelineIDs {
		want[id] = true
	}
	latest := map[string]*domain.PipelineRun{}
	for _, r := range m.runs {
		if want[r.PipelineID] && (latest[r.PipelineID] == nil || r.StartedAt.After(latest[r.PipelineID].StartedAt)) {
			cp := *r
			latest[r.PipelineID] = &cp
		}
	}
	out := make([]*domain.PipelineRun, 0, len(latest))
	for _, r := range latest {
		out = append(out, r)
	}
	return out, nil
}
func (m *memRepo) UpdateRun(ctx context.Context, id string, u domain.RunUpdate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[id]
	if u.Status != "" {
		r.Status = u.Status
	}
	if u.StatusReason != "" {
		r.StatusReason = u.StatusReason
	}
	for _, st := range u.Stages {
		if existing := r.Stage(st.Name); existing != nil {
			*existing = st
		} else {
			r.Stages = append(r.Stages, st)
		}
	}
	return nil
}
func (m *memRepo) CreateApproval(ctx context.Context, a *domain.StageApproval) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.approvals = append(m.approvals, *a)
	return nil
}
func (m *memRepo) ListPendingApprovals(ctx context.Context) ([]ports.PendingApproval, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ports.PendingApproval
	for _, r := range m.runs {
		for _, st := range r.Stages {
			if st.Kind == domain.StageKindApproval && st.Status == domain.StatusAwaitingApproval && !r.IsTerminal() {
				p := m.pipelines[r.PipelineID]
				out = append(out, ports.PendingApproval{
					RunID: r.ID, PipelineID: p.ID, TenantID: p.TenantID, Environment: st.Environment,
					WaitingSince: *st.StartedAt, TimeoutHours: p.Environment(st.Environment).ApprovalTimeoutHours,
				})
			}
		}
	}
	return out, nil
}
func (m *memRepo) GetTenantRunSummary(ctx context.Context, tenantID string) (*domain.RunSummary, error) {
	return nil, nil
}
func (m *memRepo) GetPipelineRunSummary(ctx context.Context, pipelineID string) (*domain.RunSummary, error) {
	return nil, nil
}

type fakeExecutor struct {
	started   []string
	resumed   []string
	stopped   []string
	cancelled []string
}

func (f *fakeExecutor) StartRun(ctx context.Context, p *domain.Pipeline, run *domain.PipelineRun) error {
	f.started = append(f.started, run.ID)
	return nil
}
func (f *fakeExecutor) ResumeRun(ctx context.Context, runID, env string) error {
	f.resumed = append(f.resumed, runID+"/"+env)
	return nil
}
func (f *fakeExecutor) StopRun(ctx context.Context, runID, reason string) error {
	f.stopped = append(f.stopped, runID)
	return nil
}
func (f *fakeExecutor) CancelRun(ctx context.Context, runID string) error {
	f.cancelled = append(f.cancelled, runID)
	return nil
}

type fixture struct {
	repo      *memRepo
	exec      *fakeExecutor
	pipelines *PipelineService
	runs      *RunService
	webhooks  *WebhookService
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	box, err := NewSecretBox(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{repo: newMemRepo(), exec: &fakeExecutor{}}
	f.pipelines = NewPipelineService(f.repo, nil, box)
	f.runs = NewRunService(f.pipelines, f.repo, f.exec)
	f.webhooks = NewWebhookService("", "", f.pipelines, f.runs, f.repo)
	return f
}

func (f *fixture) argoPipeline(t *testing.T, tenant, repo string, envs ...domain.PipelineEnvironment) *CreatedPipeline {
	t.Helper()
	created, err := f.pipelines.CreatePipeline(context.Background(), tenant, &domain.Pipeline{
		Engine: domain.EngineArgo, Name: "web", Repository: repo, Branch: "main",
		Provider: domain.ProviderGitHub, Environments: envs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func pushBody(repo, branch, commit string) []byte {
	return []byte(fmt.Sprintf(`{"ref":"refs/heads/%s","head_commit":{"id":%q,"message":"m","author":{"name":"a"}},"repository":{"full_name":%q}}`, branch, commit, repo))
}

func TestCreateArgoPipeline_ReturnsWebhookSecretNotReportToken(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web")
	if c.WebhookSecret == "" || c.ReportToken != "" {
		t.Fatalf("want a webhook secret and no report token, got secret=%q token=%q", c.WebhookSecret, c.ReportToken)
	}
	// No report token exists for argo pipelines, so nothing a tenant holds
	// can PATCH an argo run's status.
	if _, err := f.pipelines.VerifyPipelineToken(context.Background(), c.Pipeline.ID, ""); err == nil {
		t.Fatal("an empty report token must never verify")
	}
}

func TestCreateExternalPipeline_OtherTenantsRepository_Conflict(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.pipelines.CreatePipeline(ctx, "tenant-a", &domain.Pipeline{Name: "a", Repository: "acme/web"}); err != nil {
		t.Fatal(err)
	}
	_, err := f.pipelines.CreatePipeline(ctx, "tenant-b", &domain.Pipeline{Name: "b", Repository: "acme/web"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v (another tenant's pipeline must never be returned)", err)
	}
}

func TestGitHubWebhook_ArgoPipeline_MatchedOnlyByItsOwnSecret(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	a := f.argoPipeline(t, "tenant-a", "acme/web")
	b := f.argoPipeline(t, "tenant-b", "acme/web")

	body := pushBody("acme/web", "main", "abc123")
	if err := f.webhooks.HandleGitHub(ctx, "push", sign(b.WebhookSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
	if len(f.exec.started) != 1 {
		t.Fatalf("want exactly one run started, got %d", len(f.exec.started))
	}
	run := f.repo.runs[f.exec.started[0]]
	if run.PipelineID != b.Pipeline.ID {
		t.Fatalf("run started for pipeline %s, want tenant-b's %s", run.PipelineID, b.Pipeline.ID)
	}
	_ = a
}

func TestGitHubWebhook_ArgoPipeline_ForgedSignatureStartsNothing(t *testing.T) {
	f := newFixture(t)
	f.argoPipeline(t, "tenant-a", "acme/web")

	body := pushBody("acme/web", "main", "abc123")
	_ = f.webhooks.HandleGitHub(context.Background(), "push", sign("guessed-secret", body), "application/json", body)
	if len(f.exec.started) != 0 || len(f.repo.runs) != 0 {
		t.Fatal("a delivery signed with the wrong secret must not create or start a run")
	}
}

func TestGitHubWebhook_ArgoPipeline_OtherBranchIgnored(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web")

	body := pushBody("acme/web", "feature-x", "abc123")
	if err := f.webhooks.HandleGitHub(context.Background(), "push", sign(c.WebhookSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
	if len(f.repo.runs) != 0 {
		t.Fatal("a push to a non-trigger branch must not create a run")
	}
}

func awaitingRun(t *testing.T, f *fixture, pipelineID, env string, since time.Time) *domain.PipelineRun {
	t.Helper()
	run := &domain.PipelineRun{PipelineID: pipelineID, Status: domain.StatusAwaitingApproval}
	if err := f.repo.CreateRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	run.Stages = []domain.StageRun{{
		Name: domain.ApprovalStageName(env), Kind: domain.StageKindApproval, Environment: env,
		Status: domain.StatusAwaitingApproval, StartedAt: &since,
	}}
	return run
}

func TestApprove_ResumesAndRecords(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web",
		domain.PipelineEnvironment{Name: "dev", AppID: "app-1", CloudSpaceID: "cs"},
		domain.PipelineEnvironment{Name: "prod", AppID: "app-2", CloudSpaceID: "cs", RequiresApproval: true})
	run := awaitingRun(t, f, c.Pipeline.ID, "prod", time.Now())

	err := f.runs.Approve(context.Background(), "tenant-a", run.ID, "prod", Actor{UserID: "u1", Email: "u1@acme.io"}, "lgtm")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.exec.resumed) != 1 || f.exec.resumed[0] != run.ID+"/prod" {
		t.Fatalf("resumed = %v", f.exec.resumed)
	}
	if len(f.repo.approvals) != 1 || f.repo.approvals[0].Decision != domain.DecisionApproved || f.repo.approvals[0].ActorEmail != "u1@acme.io" {
		t.Fatalf("approvals = %+v", f.repo.approvals)
	}
}

func TestApprove_OtherTenant_NotFound(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web",
		domain.PipelineEnvironment{Name: "prod", AppID: "app-2", CloudSpaceID: "cs", RequiresApproval: true})
	run := awaitingRun(t, f, c.Pipeline.ID, "prod", time.Now())

	err := f.runs.Approve(context.Background(), "tenant-b", run.ID, "prod", Actor{UserID: "u9"}, "")
	if !errors.Is(err, ErrNotFound) || len(f.exec.resumed) != 0 {
		t.Fatalf("want ErrNotFound and no resume, got %v / %v", err, f.exec.resumed)
	}
}

func TestApprove_NotAnApprover_Forbidden(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web",
		domain.PipelineEnvironment{Name: "prod", AppID: "app-2", CloudSpaceID: "cs", RequiresApproval: true, ApproverUserIDs: []string{"lead"}})
	run := awaitingRun(t, f, c.Pipeline.ID, "prod", time.Now())

	err := f.runs.Approve(context.Background(), "tenant-a", run.ID, "prod", Actor{UserID: "dev"}, "")
	if !errors.Is(err, ErrForbidden) || len(f.exec.resumed) != 0 {
		t.Fatalf("want ErrForbidden and no resume, got %v", err)
	}
}

func TestApprove_GateNotWaiting_Conflict(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web",
		domain.PipelineEnvironment{Name: "prod", AppID: "app-2", CloudSpaceID: "cs", RequiresApproval: true})
	run := awaitingRun(t, f, c.Pipeline.ID, "prod", time.Now())
	f.repo.runs[run.ID].Stages[0].Status = domain.StatusSuccess // already approved

	err := f.runs.Approve(context.Background(), "tenant-a", run.ID, "prod", Actor{UserID: "u1"}, "")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
}

func TestReject_StopsRunWithReason(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web",
		domain.PipelineEnvironment{Name: "prod", AppID: "app-2", CloudSpaceID: "cs", RequiresApproval: true})
	run := awaitingRun(t, f, c.Pipeline.ID, "prod", time.Now())

	if err := f.runs.Reject(context.Background(), "tenant-a", run.ID, "prod", Actor{Email: "lead@acme.io"}, "not today"); err != nil {
		t.Fatal(err)
	}
	if len(f.exec.stopped) != 1 {
		t.Fatal("reject must stop the run")
	}
	if got := f.repo.runs[run.ID].StatusReason; got != "promotion to prod rejected by lead@acme.io" {
		t.Fatalf("status reason = %q", got)
	}
	if f.repo.approvals[0].Decision != domain.DecisionRejected || f.repo.approvals[0].Comment != "not today" {
		t.Fatalf("approvals = %+v", f.repo.approvals)
	}
}

func TestExpireApprovals_StopsOnlyOverdueGates(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web",
		domain.PipelineEnvironment{Name: "staging", AppID: "app-1", CloudSpaceID: "cs", RequiresApproval: true, ApprovalTimeoutHours: 1},
		domain.PipelineEnvironment{Name: "prod", AppID: "app-2", CloudSpaceID: "cs", RequiresApproval: true, ApprovalTimeoutHours: 48})
	now := time.Now()
	overdue := awaitingRun(t, f, c.Pipeline.ID, "staging", now.Add(-2*time.Hour))
	fresh := awaitingRun(t, f, c.Pipeline.ID, "prod", now.Add(-2*time.Hour))

	f.runs.ExpireApprovals(context.Background(), now)

	if len(f.exec.stopped) != 1 || f.exec.stopped[0] != overdue.ID {
		t.Fatalf("stopped = %v, want only %s (not %s)", f.exec.stopped, overdue.ID, fresh.ID)
	}
	if f.repo.approvals[0].Decision != domain.DecisionExpired {
		t.Fatalf("approvals = %+v", f.repo.approvals)
	}
}

func TestSecretBox_RoundTripAndTamper(t *testing.T) {
	box, err := NewSecretBox(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := box.Open(sealed); err != nil || got != "s3cret" {
		t.Fatalf("round trip = %q, %v", got, err)
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := box.Open(sealed); err == nil {
		t.Fatal("tampered ciphertext must not open")
	}
	var off *SecretBox
	if _, err := off.Seal("x"); !errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("nil box Seal error = %v", err)
	}
}
