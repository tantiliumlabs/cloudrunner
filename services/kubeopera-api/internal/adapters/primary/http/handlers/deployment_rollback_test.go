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

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
)

type rbFinder struct{ repo *remAppRepo }

func (f rbFinder) FindAll(_ context.Context, filter ports.AppFilter) ([]*models.App, int, error) {
	if filter.TenantCRName == "broken" {
		return nil, 0, errors.New("pq: connection refused")
	}
	var out []*models.App
	for _, a := range f.repo.apps {
		if a.TenantCRName == filter.TenantCRName {
			out = append(out, a)
		}
	}
	return out, len(out), nil
}

func newRollbackFixture() (*DeploymentRollbackHandler, *remAppRepo, *remEvents) {
	keep := true
	repo := &remAppRepo{apps: map[string]*models.App{
		"app-1": {ID: "app-1", Name: "mpayer", TenantID: "tenant-a", TenantCRName: "cs-a-sandbox", Image: "mpayer:v2"},
		// Same name in another tenant's vCluster.
		"app-2": {ID: "app-2", Name: "mpayer", TenantID: "tenant-b", TenantCRName: "cs-b-sandbox", Image: "mpayer:v2"},
		"app-3": {ID: "app-3", Name: "worker", TenantID: "tenant-a", TenantCRName: "cs-a-sandbox", Image: "mpayer:v2",
			Workload: &models.Workload{SourceAppID: "app-1", KeepInStep: &keep}},
	}}
	mem := func(m string) models.Resources { return models.Resources{Limits: models.ResourceSpec{Memory: m}} }
	k8s := &remK8s{revisions: []ports.DeploymentRevision{
		// A stuck rollout: 5 is wanted, 3 still has the running pods.
		{Revision: 5, Image: "mpayer:v2", Port: 80, Resources: mem("512Mi"), EnvVars: []models.EnvVar{{Key: "DB_PASSWORD", Value: "hunter2"}}},
		{Revision: 4, Image: "mpayer:v2", Port: 80, Resources: mem("512Mi"), EnvVars: []models.EnvVar{{Key: "DB_PASSWORD", Value: "hunter2"}}},
		{Revision: 3, Image: "mpayer:v1", Port: 80, Resources: mem("256Mi"), IsCurrent: true, EnvVars: []models.EnvVar{{Key: "DB_PASSWORD", Value: "hunter1"}},
			CreatedAt: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)},
	}}
	events := &remEvents{}
	apps := services.NewAppService(repo, k8s, nil, nil, nil, nil, nil).WithDeployEvents(events)
	return NewDeploymentRollbackHandler(rbFinder{repo}, apps, services.NewDeploymentService(k8s), zap.NewNop()), repo, events
}

func postRollback(h *DeploymentRollbackHandler, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.Rollback(rec, httptest.NewRequest(http.MethodPost, "/deployments/rollback", strings.NewReader(body)))
	return rec
}

func TestAgentRollbackGoesBackToTheNamedVersion(t *testing.T) {
	h, repo, events := newRollbackFixture()
	rec := postRollback(h, `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"mpayer","revision":3,"reason":"v2 crashes"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	a := repo.apps["app-1"]
	if a.Image != "mpayer:v1" || a.Configuration.Resources.Limits.Memory != "256Mi" || a.Configuration.EnvVars[0].Value != "hunter1" {
		t.Fatalf("app %+v", a)
	}
	if repo.apps["app-2"].Image != "mpayer:v2" {
		t.Fatal("another tenant's app was changed")
	}
	if len(events.recorded) != 1 {
		t.Fatalf("%d events", len(events.recorded))
	}
	if e := events.recorded[0]; e.Kind != models.DeployKindRollback || e.ActorKind != models.ActorSystem || e.Detail["to_revision"] != 3 || e.Detail["reason"] != "v2 crashes" {
		t.Fatalf("event %+v", e)
	}
}

func TestAgentRollbackDryRunChangesNothing(t *testing.T) {
	h, repo, events := newRollbackFixture()
	rec := postRollback(h, `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"mpayer","revision":3,"dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var out rollbackResult
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	for _, want := range []string{"revision 5 to revision 3", "mpayer:v2 becomes mpayer:v1", "512Mi becomes 256Mi", "DB_PASSWORD", "1 Nov 2026"} {
		if !strings.Contains(out.Plan, want) {
			t.Errorf("plan lacks %q: %s", want, out.Plan)
		}
	}
	if strings.Contains(rec.Body.String(), "hunter") {
		t.Fatalf("a secret value leaked: %s", rec.Body)
	}
	if repo.apps["app-1"].Image != "mpayer:v2" || len(events.recorded) != 0 {
		t.Fatal("the dry run changed something")
	}
}

func TestAgentRollbackRefusals(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
		code             int
	}{
		{"no revision", `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"mpayer"}`, "revision", http.StatusBadRequest},
		{"already running", `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"mpayer","revision":5}`, "already runs", http.StatusConflict},
		{"only a restart apart", `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"mpayer","revision":4}`, "already runs", http.StatusConflict},
		{"unknown revision", `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"mpayer","revision":9}`, "no revision 9", http.StatusNotFound},
		{"unknown app", `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"nope","revision":3}`, "no app", http.StatusNotFound},
		{"platform service", `{"namespace":"kubeopera-core","deployment_name":"kubeopera-backend","revision":3}`, "gitops", http.StatusConflict},
		{"follows another app", `{"namespace":"vcluster-cs-a-sandbox","deployment_name":"worker","revision":3}`, "keeps in step", http.StatusConflict},
		{"failure", `{"namespace":"vcluster-broken","deployment_name":"mpayer","revision":3}`, "rollback failed", http.StatusBadGateway},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, repo, events := newRollbackFixture()
			rec := postRollback(h, c.body)
			if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
				t.Fatalf("status %d %s", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "pq:") {
				t.Fatal("an internal error leaked")
			}
			if repo.apps["app-1"].Image != "mpayer:v2" || len(events.recorded) != 0 {
				t.Fatal("something changed")
			}
		})
	}
}

func TestAgentRevisions(t *testing.T) {
	h, _, _ := newRollbackFixture()
	rec := httptest.NewRecorder()
	h.Revisions(rec, httptest.NewRequest(http.MethodGet, "/deployments/revisions?namespace=vcluster-cs-a-sandbox&deployment_name=mpayer", nil))
	var out struct{ Revisions []rollbackRevision }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || len(out.Revisions) != 3 {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if r := out.Revisions; !r[0].Current || r[0].SameAsCurrent || !r[1].SameAsCurrent || r[2].Current || r[2].SameAsCurrent || r[2].Image != "mpayer:v1" {
		t.Fatalf("revisions %+v", r)
	}
	if strings.Contains(rec.Body.String(), "hunter") || strings.Contains(rec.Body.String(), "DB_PASSWORD") {
		t.Fatalf("env vars leaked: %s", rec.Body)
	}
}

type fakeTrender struct{ app *models.App }

func (f *fakeTrender) Trend(_ context.Context, app *models.App) (*services.AppMemoryTrend, error) {
	f.app = app
	return &services.AppMemoryTrend{App: app.Name, WindowMinutes: 30, Copies: []services.MemoryTrend{}}, nil
}

func TestAgentMemoryTrend(t *testing.T) {
	get := func(h *DeploymentRollbackHandler, q string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.MemoryTrend(rec, httptest.NewRequest(http.MethodGet, "/deployments/memory-trend?"+q, nil))
		return rec
	}
	h, _, _ := newRollbackFixture()
	if rec := get(h, "namespace=vcluster-cs-b-sandbox&deployment_name=mpayer"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without metrics: %d", rec.Code)
	}
	f := &fakeTrender{}
	h.WithMemoryTrend(f)
	if rec := get(h, "namespace=vcluster-cs-b-sandbox&deployment_name=mpayer"); rec.Code != http.StatusOK || f.app.ID != "app-2" {
		t.Fatalf("%d %s app %+v", rec.Code, rec.Body, f.app)
	}
	if rec := get(h, "namespace=vcluster-cs-b-sandbox"); rec.Code != http.StatusBadRequest {
		t.Fatalf("no name: %d", rec.Code)
	}
	if rec := get(h, "namespace=kubeopera-core&deployment_name=x"); rec.Code != http.StatusConflict {
		t.Fatalf("platform service: %d", rec.Code)
	}
}
