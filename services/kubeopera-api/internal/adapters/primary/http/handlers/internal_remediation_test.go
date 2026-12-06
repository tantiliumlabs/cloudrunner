package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type remAppRepo struct {
	ports.AppRepository
	apps map[string]*models.App
}

func (f *remAppRepo) FindByID(_ context.Context, id, tenantID string) (*models.App, error) {
	a, ok := f.apps[id]
	if !ok || a.TenantID != tenantID {
		return nil, errors.New("not found")
	}
	cp := *a
	return &cp, nil
}

func (f *remAppRepo) Update(_ context.Context, app *models.App, _ string) error {
	cp := *app
	f.apps[app.ID] = &cp
	return nil
}

type remK8s struct {
	ports.KubernetesService
	revisions []ports.DeploymentRevision
}

func (f *remK8s) ListDeploymentRevisions(context.Context, string, string, string, string) ([]ports.DeploymentRevision, error) {
	return f.revisions, nil
}
func (f *remK8s) GetDeployment(context.Context, string, string, string, string) (*models.App, error) {
	return nil, errors.New("no live deployment in this test")
}
func (f *remK8s) UpdateDeployment(context.Context, *models.App) error { return nil }

type remEvents struct {
	ports.DeployEventRepository
	recorded []*models.DeployEvent
}

func (f *remEvents) Record(_ context.Context, e *models.DeployEvent) error {
	f.recorded = append(f.recorded, e)
	return nil
}

type remPods struct{ snap *ports.AppPodSnapshot }

func (f *remPods) AppPods(context.Context, *models.App) (*ports.AppPodSnapshot, error) {
	return f.snap, nil
}

type remFixture struct {
	router http.Handler
	repo   *remAppRepo
	events *remEvents
	pods   *remPods
}

func newRemFixture(enabled bool) *remFixture {
	repo := &remAppRepo{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "mpayer", TenantID: "tenant-a", Image: "mpayer:v2",
			Configuration: models.Configuration{Resources: models.Resources{
				Requests: models.ResourceSpec{Memory: "256Mi"}, Limits: models.ResourceSpec{Memory: "512Mi"}}}},
	}}
	k8s := &remK8s{revisions: []ports.DeploymentRevision{
		{Revision: 4, Image: "mpayer:v2", IsCurrent: true, EnvVars: []models.EnvVar{{Key: "DB_PASSWORD", Value: "hunter2"}}},
		{Revision: 3, Image: "mpayer:v1", CreatedAt: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)},
	}}
	events := &remEvents{}
	appSvc := services.NewAppService(repo, k8s, nil, nil, nil, nil, nil).WithDeployEvents(events)
	pods := &remPods{}
	h := NewInternalCIHandler(appSvc, zap.NewNop())
	if enabled {
		h.WithRemediation(services.NewDeploymentService(k8s), pods)
	}
	r := chi.NewRouter()
	r.Get("/tenants/{tenantId}/apps/{appId}/revisions", h.ListRevisions)
	r.Post("/tenants/{tenantId}/apps/{appId}/rollback", h.Rollback)
	r.Put("/tenants/{tenantId}/apps/{appId}/memory", h.SetMemory)
	r.Get("/tenants/{tenantId}/apps/{appId}/health", h.Health)
	return &remFixture{router: r, repo: repo, events: events, pods: pods}
}

func (f *remFixture) do(method, url, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
	return rec
}

func TestRemediationRoutesAreOffByDefault(t *testing.T) {
	f := newRemFixture(false)
	if rec := f.do(http.MethodGet, "/tenants/tenant-a/apps/app-1/revisions", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestRevisionsAreTenantScopedAndCarryNoEnvVars(t *testing.T) {
	f := newRemFixture(true)
	if rec := f.do(http.MethodGet, "/tenants/tenant-b/apps/app-1/revisions", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("other tenant: status = %d", rec.Code)
	}
	rec := f.do(http.MethodGet, "/tenants/tenant-a/apps/app-1/revisions", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "env_vars") {
		t.Fatalf("env vars leaked: %s", rec.Body)
	}
}

func TestRollbackIsMadeAsTheApprover(t *testing.T) {
	f := newRemFixture(true)
	rec := f.do(http.MethodPost, "/tenants/tenant-a/apps/app-1/rollback",
		`{"revision":3,"actor_id":"u1","actor_email":"maya@acme.test","incident_id":"inc-1","remediation_id":"rem-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if f.repo.apps["app-1"].Image != "mpayer:v1" {
		t.Fatalf("image = %s", f.repo.apps["app-1"].Image)
	}
	if len(f.events.recorded) != 1 {
		t.Fatalf("events = %d", len(f.events.recorded))
	}
	e := f.events.recorded[0]
	if e.Kind != models.DeployKindRollback || e.ActorEmail != "maya@acme.test" || e.ActorKind != models.ActorUser ||
		e.Detail["incident_id"] != "inc-1" || e.Detail["to_revision"] != 3 {
		t.Fatalf("event = %+v", e)
	}
	if rec := f.do(http.MethodPost, "/tenants/tenant-a/apps/app-1/rollback", `{"revision":9}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown revision: status = %d", rec.Code)
	}
}

func TestSetMemoryReturnsThePreviousValues(t *testing.T) {
	f := newRemFixture(true)
	rec := f.do(http.MethodPut, "/tenants/tenant-a/apps/app-1/memory", `{"limit":"1Gi","actor_email":"maya@acme.test"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	var got map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["previous_limit"] != "512Mi" || got["limit"] != "1Gi" || got["request"] != "256Mi" {
		t.Fatalf("body = %v", got)
	}
	if r := f.repo.apps["app-1"].Configuration.Resources; r.Limits.Memory != "1Gi" || r.Requests.Memory != "256Mi" {
		t.Fatalf("resources = %+v", r)
	}
	if f.events.recorded[0].Kind != models.DeployKindScale {
		t.Fatalf("kind = %s", f.events.recorded[0].Kind)
	}
}

func TestHealthDiagnosesAndListsReadyImages(t *testing.T) {
	f := newRemFixture(true)
	f.pods.snap = &ports.AppPodSnapshot{Desired: 2, Pods: []models.PodState{
		{Name: "a", Ready: true, Containers: []models.ContainerState{{Image: "mpayer:v1", RestartCount: 1}}},
		{Name: "b", Containers: []models.ContainerState{{Image: "mpayer:v2", RestartCount: 6, WaitingReason: "CrashLoopBackOff"}}},
	}}
	rec := f.do(http.MethodGet, "/tenants/tenant-a/apps/app-1/health", "")
	var got appHealthView
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Healthy || got.Kind != models.SignalCrashLoop || got.Ready != 1 || got.MaxRestarts != 6 ||
		len(got.Images) != 1 || got.Images[0] != "mpayer:v1" {
		t.Fatalf("health = %+v", got)
	}
}
