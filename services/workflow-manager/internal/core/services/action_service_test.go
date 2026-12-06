package services

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// ---- fakes -------------------------------------------------------------------

type memRuns struct {
	runs map[string]*domain.WorkflowRecord
}

func key(c, ns, n string) string { return c + "/" + ns + "/" + n }

func (m *memRuns) UpsertRun(_ context.Context, r *domain.WorkflowRecord) error {
	m.runs[key(r.ClusterID, r.Namespace, r.Name)] = r
	return nil
}
func (m *memRuns) MarkRunDeleted(context.Context, string, string, string, string, time.Time) error {
	return nil
}
func (m *memRuns) GetRun(_ context.Context, c, ns, n string) (*domain.WorkflowRecord, error) {
	return m.runs[key(c, ns, n)], nil
}
func (m *memRuns) ListRuns(context.Context, domain.Scope, domain.RunFilter) ([]domain.WorkflowRecord, int, error) {
	return nil, 0, nil
}
func (m *memRuns) Summary(context.Context, domain.Scope, domain.RunFilter) (domain.RunSummary, error) {
	return domain.RunSummary{}, nil
}
func (m *memRuns) PruneRuns(context.Context, time.Time) (int, error) { return 0, nil }

type memGrants struct{ grants []domain.AccessGrant }

func (m *memGrants) ListGrants(_ context.Context, tenant string) ([]domain.AccessGrant, error) {
	var out []domain.AccessGrant
	for _, g := range m.grants {
		if g.TenantID == tenant {
			out = append(out, g)
		}
	}
	return out, nil
}
func (m *memGrants) CreateGrant(context.Context, *domain.AccessGrant) error { return nil }
func (m *memGrants) DeleteGrant(context.Context, string) error              { return nil }

type memActions struct{ actions []domain.WorkflowAction }

func (m *memActions) CreateAction(_ context.Context, a *domain.WorkflowAction) error {
	m.actions = append(m.actions, *a)
	return nil
}
func (m *memActions) ListActions(context.Context, string, string, string, int) ([]domain.WorkflowAction, error) {
	return m.actions, nil
}

type fakeCluster struct {
	info      ports.ClusterInfo
	retryErr  error
	retried   []string
	resubmits []string
	shutdowns []string
	submitted []map[string]string
	// completed records CompleteSuspendedNode calls: template -> outcome.
	completed map[string]completedNode
}

type completedNode struct {
	Succeeded bool
	Message   string
	Outputs   map[string]string
}

func (f *fakeCluster) CompleteSuspendedNode(_ context.Context, _, _, template string, ok bool, msg string, out map[string]string) error {
	if f.completed == nil {
		f.completed = map[string]completedNode{}
	}
	f.completed[template] = completedNode{Succeeded: ok, Message: msg, Outputs: out}
	return nil
}

func (f *fakeCluster) Info() ports.ClusterInfo { return f.info }
func (f *fakeCluster) Discover(context.Context) (domain.ArgoDiscovery, error) {
	return domain.ArgoDiscovery{Detected: true}, nil
}
func (f *fakeCluster) Watch(context.Context, ports.WatchHandler) error { return nil }
func (f *fakeCluster) Shutdown(_ context.Context, _, name, strategy string) error {
	f.shutdowns = append(f.shutdowns, name+":"+strategy)
	return nil
}
func (f *fakeCluster) Retry(_ context.Context, _, name string) error {
	f.retried = append(f.retried, name)
	return f.retryErr
}
func (f *fakeCluster) Resubmit(_ context.Context, _, name, _ string, _, labels map[string]string) (string, error) {
	f.resubmits = append(f.resubmits, name)
	f.submitted = append(f.submitted, labels)
	return name + "-r1", nil
}
func (f *fakeCluster) SubmitFromTemplate(_ context.Context, _, template string, _, labels map[string]string) (string, error) {
	f.submitted = append(f.submitted, labels)
	return template + "-s1", nil
}
func (f *fakeCluster) NodeLogs(context.Context, string, string, string, int) (string, error) {
	return "", nil
}
func (f *fakeCluster) FollowNodeLogs(context.Context, string, string, string, func(string) error) error {
	return nil
}

type fakeRegistry struct{ clusters map[string]*fakeCluster }

func (r *fakeRegistry) Refresh(context.Context) error { return nil }
func (r *fakeRegistry) Get(id string) (ports.ArgoCluster, bool) {
	c, ok := r.clusters[id]
	if !ok {
		return nil, false
	}
	return c, true
}
func (r *fakeRegistry) List() []ports.ArgoCluster { return nil }
func (r *fakeRegistry) HostID() string            { return "host" }

type actionFixture struct {
	svc     *ActionService
	runs    *memRuns
	host    *fakeCluster
	other   *fakeCluster
	actions *memActions
	grants  *memGrants
}

func newActionFixture() *actionFixture {
	f := &actionFixture{
		runs:    &memRuns{runs: map[string]*domain.WorkflowRecord{}},
		host:    &fakeCluster{info: ports.ClusterInfo{ID: "host", IsHost: true}},
		other:   &fakeCluster{info: ports.ClusterInfo{ID: "gke"}},
		actions: &memActions{},
		grants:  &memGrants{},
	}
	reg := &fakeRegistry{clusters: map[string]*fakeCluster{"host": f.host, "gke": f.other}}
	q := NewQueryService(f.runs, f.grants, f.actions, nil)
	f.svc = NewActionService(reg, q, f.actions, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return f
}

func (f *actionFixture) addRun(cluster, ns, name, phase string, source domain.Source, tenant string) {
	rec := &domain.WorkflowRecord{ClusterID: cluster, Namespace: ns, Name: name, Phase: phase, Source: source,
		Labels: map[string]string{LabelPipelineID: "p1", LabelInstanceID: ControllerInstanceID}}
	if tenant != "" {
		rec.TenantID = &tenant
	}
	_ = f.runs.UpsertRun(context.Background(), rec)
}

// tenantAdminPermissions is what auth-service seeds for "Tenant Admin".
var tenantAdminPermissions = []string{"workflows:execute", "data-pipelines:write", "data-pipelines:execute", "data-pipelines:delete",
	"ml-pipelines:write", "ml-pipelines:execute", "ml-pipelines:delete", "models:promote"}

// scope builds a test scope. perms "" means the tenant-admin set, "none"
// no permissions at all, anything else a comma-separated list.
func scope(t *testing.T, tenant string, admin bool, perms string) domain.Scope {
	t.Helper()
	list := tenantAdminPermissions
	switch perms {
	case "":
	case "none":
		list = nil
	default:
		list = strings.Split(perms, ",")
	}
	s, err := domain.NewScope(tenant, admin, list, "u1", "u1@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// ---- tests -------------------------------------------------------------------

func TestNewScope_TenantRequiredUnlessAdmin(t *testing.T) {
	if _, err := domain.NewScope("  ", false, nil, "", ""); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("a non-admin scope without a tenant must be refused, got %v", err)
	}
	if _, err := domain.NewScope("", true, nil, "", ""); err != nil {
		t.Fatalf("admin scope: %v", err)
	}
}

func TestRetry_OtherTenantsRunIsNotFound(t *testing.T) {
	f := newActionFixture()
	f.addRun("host", "kubeopera-data-a", "wf", domain.PhaseFailed, domain.SourceDataPipeline, "tenant-a")
	_, err := f.svc.Retry(context.Background(), scope(t, "tenant-b", false, ""), "host", "kubeopera-data-a", "wf")
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("got %v, want not found (existence not leaked)", err)
	}
	if len(f.host.retried) != 0 {
		t.Fatal("retried another tenant's run")
	}
}

func TestRetry_NeedsWorkflowsExecute(t *testing.T) {
	f := newActionFixture()
	f.addRun("host", "kubeopera-data-a", "wf", domain.PhaseFailed, domain.SourceDataPipeline, "tenant-a")
	_, err := f.svc.Retry(context.Background(), scope(t, "tenant-a", false, "none"), "host", "kubeopera-data-a", "wf")
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("no permissions: got %v, want forbidden", err)
	}
	// data-pipelines permissions don't extend to workflow runs.
	if _, err := f.svc.Retry(context.Background(), scope(t, "tenant-a", false, "data-pipelines:write,data-pipelines:execute"), "host", "kubeopera-data-a", "wf"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("wrong resource: got %v, want forbidden", err)
	}
	if len(f.host.retried) != 0 {
		t.Fatal("an unpermitted retry reached the cluster")
	}
	if _, err := f.svc.Retry(context.Background(), scope(t, "tenant-a", false, "Workflows:Execute"), "host", "kubeopera-data-a", "wf"); err != nil {
		t.Fatalf("permissions match case-insensitively: %v", err)
	}
}

func TestRetry_CIRunsAreLeftToCicdGateway(t *testing.T) {
	f := newActionFixture()
	f.addRun("host", domain.CINamespace, "ci-x", domain.PhaseFailed, domain.SourceCI, "tenant-a")
	_, err := f.svc.Retry(context.Background(), scope(t, "tenant-a", false, ""), "host", domain.CINamespace, "ci-x")
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("got %v, want conflict", err)
	}
}

func TestRetry_OnlyFailedRuns(t *testing.T) {
	f := newActionFixture()
	f.addRun("host", "kubeopera-data-a", "wf", domain.PhaseRunning, domain.SourceDataPipeline, "tenant-a")
	if _, err := f.svc.Retry(context.Background(), scope(t, "tenant-a", false, ""), "host", "kubeopera-data-a", "wf"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("got %v, want conflict", err)
	}
}

func TestRetry_FallsBackToResubmitWithoutArgoServer(t *testing.T) {
	f := newActionFixture()
	f.addRun("gke", "etl", "wf", domain.PhaseError, domain.SourceExternal, "")
	f.other.retryErr = domain.ErrUnavailable
	res, err := f.svc.Retry(context.Background(), scope(t, "", true, ""), "gke", "etl", "wf")
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != domain.ActionResubmit || res.Workflow != "wf-r1" || len(f.other.resubmits) != 1 {
		t.Fatalf("result = %+v", res)
	}
	if f.other.submitted[0][LabelInstanceID] != ControllerInstanceID || f.other.submitted[0]["kubeopera.io/resubmitted-from"] != "wf" {
		t.Fatalf("resubmit labels = %v", f.other.submitted[0])
	}
	if len(f.actions.actions) != 1 || f.actions.actions[0].Action != domain.ActionResubmit || f.actions.actions[0].Result != "ok" {
		t.Fatalf("audit = %+v", f.actions.actions)
	}
}

func TestTerminate_GrantedNamespaceOnAnotherCluster(t *testing.T) {
	f := newActionFixture()
	f.addRun("gke", "etl", "wf", domain.PhaseRunning, domain.SourceExternal, "")
	s := scope(t, "tenant-a", false, "")
	if _, err := f.svc.Terminate(context.Background(), s, "gke", "etl", "wf"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("without a grant: got %v, want not found", err)
	}
	f.grants.grants = []domain.AccessGrant{{TenantID: "tenant-a", ClusterID: "gke", Namespace: "etl"}}
	if _, err := f.svc.Terminate(context.Background(), s, "gke", "etl", "wf"); err != nil {
		t.Fatalf("with a grant: %v", err)
	}
	if len(f.other.shutdowns) != 1 || f.other.shutdowns[0] != "wf:Terminate" {
		t.Fatalf("shutdowns = %v", f.other.shutdowns)
	}
}

func TestSubmit_TenantOnlyIntoOwnDataNamespace(t *testing.T) {
	f := newActionFixture()
	s := scope(t, "tenant-a", false, "")
	if _, err := f.svc.Submit(context.Background(), s, "host", domain.TenantNamespace("tenant-b"), "dp-x-v1", nil); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other tenant's namespace: got %v, want not found", err)
	}
	if _, err := f.svc.Submit(context.Background(), scope(t, "", true, ""), "host", domain.CINamespace, "kubeopera-ci-pipeline", nil); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("CI namespace: got %v, want conflict", err)
	}
	res, err := f.svc.Submit(context.Background(), s, "host", domain.TenantNamespace("tenant-a"), "dp-x-v1", map[string]string{"day": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Workflow != "dp-x-v1-s1" || f.host.submitted[0][LabelInstanceID] != ControllerInstanceID {
		t.Fatalf("result = %+v, labels = %v", res, f.host.submitted)
	}
}

func TestEventFilter_ScopesStream(t *testing.T) {
	a := "tenant-a"
	own := domain.RunEvent{ClusterID: "host", Namespace: "kubeopera-data-a", Name: "wf", TenantID: &a}
	foreign := domain.RunEvent{ClusterID: "gke", Namespace: "etl", Name: "wf"}
	s := scope(t, "tenant-a", false, "")
	f := EventFilter(s, StreamFilter{})
	if !f(own) || f(foreign) {
		t.Fatal("tenant stream filter wrong")
	}
	if !EventFilter(scope(t, "", true, ""), StreamFilter{ClusterID: "gke"})(foreign) {
		t.Fatal("admin stream narrowed to gke should pass gke events")
	}
	if EventFilter(s, StreamFilter{Name: "other"})(own) {
		t.Fatal("name narrowing ignored")
	}
}
