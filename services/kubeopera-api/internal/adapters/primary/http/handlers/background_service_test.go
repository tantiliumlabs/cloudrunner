package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/entitlements"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

// backgroundAppRepo adds the single-app reads and writes UpdateWorkload
// needs to the plan-limit fake.
type backgroundAppRepo struct {
	planLimitAppRepo
	app     *models.App
	updated *models.App
}

func (f *backgroundAppRepo) FindByID(_ context.Context, id, _ string) (*models.App, error) {
	if f.app == nil || f.app.ID != id {
		return nil, fmt.Errorf("app not found")
	}
	copied := *f.app
	return &copied, nil
}

func (f *backgroundAppRepo) Update(_ context.Context, app *models.App, _ string) error {
	f.updated = app
	return nil
}

func backgroundHandler(t *testing.T, repo *backgroundAppRepo, enabled bool) *AppHandler {
	t.Helper()
	return NewAppHandler(services.NewAppService(repo, nil, nil, nil, nil, nil, nil), nil, nil, nil, zap.NewNop()).
		WithEntitlements(entitlements.NewClient(entitlementsStub(t, 10).URL, time.Minute)).
		WithBackgroundServices(enabled)
}

func serve(t *testing.T, h http.HandlerFunc, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	r.Use(middleware.JWTMiddleware(auth.NewJWTAuth(testJWTSecret)))
	r.Method(method, "/apps", h)
	r.Method(method, "/apps/{appId}/workload", h)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"tenant_id": "tenant-a", "user_type": "customer"}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCreateBackgroundService(t *testing.T) {
	tests := []struct {
		name     string
		enabled  bool
		body     string
		want     int
		wantBody string
		check    func(t *testing.T, app *models.App)
	}{
		{
			name: "web app unchanged", enabled: false,
			body: `{"name":"shop","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","deployment_strategy":"canary"}`,
			want: http.StatusCreated,
			check: func(t *testing.T, app *models.App) {
				if app.EffectiveKind() != models.AppKindWeb || app.Workload != nil || app.Configuration.Port != 80 || app.DeploymentStrategy.Type != models.StrategyCanary {
					t.Fatalf("web app: %+v", app)
				}
			},
		},
		{
			name: "no image", enabled: false,
			body: `{"name":"shop","cluster":"prod","cloud_space_id":"cs-1","source_type":"registry"}`,
			want: http.StatusBadRequest, wantBody: "image_name is required",
		},
		{
			name: "no image for a job", enabled: true,
			body: `{"name":"report","cluster":"prod","cloud_space_id":"cs-1","kind":"job"}`,
			want: http.StatusBadRequest, wantBody: "image_name is required",
		},
		{
			name: "flag off", enabled: false,
			body: `{"name":"report","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","kind":"cron","workload":{"schedule":"0 2 * * *"}}`,
			want: http.StatusBadRequest, wantBody: "aren't available yet",
		},
		{
			name: "unknown kind", enabled: true,
			body: `{"name":"report","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","kind":"daemon"}`,
			want: http.StatusBadRequest, wantBody: "Unknown kind",
		},
		{
			name: "invalid schedule", enabled: true,
			body: `{"name":"report","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","kind":"cron","workload":{"schedule":"daily"}}`,
			want: http.StatusBadRequest, wantBody: "invalid schedule",
		},
		{
			name: "cron job", enabled: true,
			body: `{"name":"report","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","kind":"cron","deployment_strategy":"canary",
				"configuration":{"domain":"report.acme.com","tls":true,"autoscaling":{"enabled":true,"min":1,"max":3}},
				"workload":{"schedule":"0 2 * * *","time_zone":"Europe/London","command":["./report"]}}`,
			want: http.StatusCreated,
			check: func(t *testing.T, app *models.App) {
				if app.Kind != models.AppKindCron || app.Workload.Schedule != "0 2 * * *" || *app.Workload.Retries != 2 {
					t.Fatalf("cron app: %+v %+v", app, app.Workload)
				}
				if app.Configuration.Port != 0 || app.Configuration.Domain != "" || app.Configuration.TLS || app.Configuration.Autoscaling.Enabled {
					t.Fatalf("cron config kept web-only settings: %+v", app.Configuration)
				}
				if app.DeploymentStrategy.Type != models.StrategyRolling {
					t.Fatalf("strategy: %s", app.DeploymentStrategy.Type)
				}
			},
		},
		{
			name: "worker keeps its port and autoscaling", enabled: true,
			body: `{"name":"consumer","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","kind":"worker",
				"configuration":{"port":9090,"autoscaling":{"enabled":true,"min":1,"max":3}}}`,
			want: http.StatusCreated,
			check: func(t *testing.T, app *models.App) {
				if app.Configuration.Port != 9090 || !app.Configuration.Autoscaling.Enabled || *app.Workload.GracefulShutdownSeconds != 30 {
					t.Fatalf("worker: %+v %+v", app.Configuration, app.Workload)
				}
			},
		},
		{
			name: "worker without a port gets none", enabled: true,
			body: `{"name":"consumer","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","kind":"worker"}`,
			want: http.StatusCreated,
			check: func(t *testing.T, app *models.App) {
				if app.Configuration.Port != 0 {
					t.Fatalf("worker port defaulted to %d", app.Configuration.Port)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &backgroundAppRepo{}
			rec := serve(t, backgroundHandler(t, repo, tc.enabled).CreateApp, http.MethodPost, "/apps", tc.body)
			if rec.Code != tc.want {
				t.Fatalf("want %d, got %d: %s", tc.want, rec.Code, rec.Body)
			}
			if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("body: %s", rec.Body)
			}
			if tc.check != nil {
				if len(repo.created) != 1 {
					t.Fatalf("created %d apps", len(repo.created))
				}
				tc.check(t, repo.created[0])
			}
		})
	}
}

func TestUpdateWorkload(t *testing.T) {
	cron := &models.App{ID: "app-1", Name: "report", Kind: models.AppKindCron, Status: models.AppStatusScheduled,
		Workload: &models.Workload{Schedule: "0 2 * * *"}}
	web := &models.App{ID: "app-2", Name: "shop", Status: models.AppStatusRunning}

	repo := &backgroundAppRepo{app: cron}
	rec := serve(t, backgroundHandler(t, repo, false).UpdateWorkload, http.MethodPut, "/apps/app-1/workload",
		`{"schedule":"*/30 * * * *","suspended":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", rec.Code, rec.Body)
	}
	if repo.updated == nil || !repo.updated.Workload.Suspended || repo.updated.Workload.Schedule != "*/30 * * * *" || repo.updated.Workload.ConcurrencyPolicy != models.ConcurrencyForbid {
		t.Fatalf("workload not stored with defaults: %+v", repo.updated)
	}

	repo = &backgroundAppRepo{app: cron}
	if rec := serve(t, backgroundHandler(t, repo, true).UpdateWorkload, http.MethodPut, "/apps/app-1/workload", `{"schedule":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty schedule: %d %s", rec.Code, rec.Body)
	}

	repo = &backgroundAppRepo{app: web}
	if rec := serve(t, backgroundHandler(t, repo, true).UpdateWorkload, http.MethodPut, "/apps/app-2/workload", `{}`); rec.Code != http.StatusBadRequest || repo.updated != nil {
		t.Fatalf("web app: %d %s", rec.Code, rec.Body)
	}
}

func TestBackgroundDeployPhase(t *testing.T) {
	cases := []struct {
		app     models.App
		phase   string
		message string
	}{
		{models.App{Kind: models.AppKindWorker, Health: models.HealthHealthy, Replicas: models.Replicas{Desired: 2, Ready: 1}}, "starting", "waiting for pods"},
		{models.App{Kind: models.AppKindWorker, Health: models.HealthHealthy, Replicas: models.Replicas{Desired: 2, Ready: 2}}, "ready", "running"},
		{models.App{Kind: models.AppKindQueueWorker, Health: models.HealthHealthy}, "ready", "idle"},
		{models.App{Kind: models.AppKindQueueWorker, Health: models.HealthDegraded, Replicas: models.Replicas{Desired: 2, Ready: 1}}, "starting", "waiting for pods"},
		{models.App{Kind: models.AppKindQueueWorker, Health: models.HealthHealthy, Replicas: models.Replicas{Desired: 2, Ready: 2}}, "ready", "running"},
		{models.App{Kind: models.AppKindManagedQueue, Health: models.HealthHealthy}, "starting", "queue to start"},
		{models.App{Kind: models.AppKindManagedQueue, Health: models.HealthHealthy, Replicas: models.Replicas{Desired: 1, Ready: 1}}, "ready", "running"},
		{models.App{Kind: models.AppKindCron, Status: models.AppStatusCreating}, "starting", "waiting for the job"},
		{models.App{Kind: models.AppKindCron, Status: models.AppStatusScheduled, Workload: &models.Workload{Schedule: "0 2 * * *", TimeZone: "Europe/London"}}, "ready", "0 2 * * * (Europe/London)"},
		{models.App{Kind: models.AppKindCron, Status: models.AppStatusPaused}, "ready", "paused"},
		{models.App{Kind: models.AppKindJob, Status: models.AppStatusPaused}, "ready", "ready to run"},
		{models.App{Kind: models.AppKindJobOnDeploy, Status: models.AppStatusRunning}, "starting", "running"},
		{models.App{Kind: models.AppKindJobOnDeploy, Status: models.AppStatusDeploying}, "starting", "new release"},
		{models.App{Kind: models.AppKindJobOnDeploy, Status: models.AppStatusCreating}, "starting", "to start"},
		{models.App{Kind: models.AppKindJobOnDeploy, Status: models.AppStatusSucceeded}, "ready", "ran successfully"},
		{models.App{Kind: models.AppKindJobOnDeploy, Status: models.AppStatusFailed}, "failed", "check its logs"},
		{models.App{Kind: models.AppKindJobOnDeploy, Status: models.AppStatusCancelled}, "failed", "cancelled"},
	}
	for _, c := range cases {
		status := DeployStatus{}
		backgroundDeployPhase(&c.app, &status)
		if status.Phase != c.phase || !strings.Contains(status.Message, c.message) || status.Domain != "" {
			t.Errorf("%s/%s: got %s %q", c.app.Kind, c.app.Status, status.Phase, status.Message)
		}
	}
}

func TestCreateServiceFromAnotherAppsImage(t *testing.T) {
	source := &models.App{ID: "app-web", Name: "web", Namespace: "web", TenantID: "tenant-a", CloudSpaceID: "cs-1", TenantCRName: "dev", Image: "ghcr.io/acme/shop:v7"}
	body := func(cloudSpace, env string) string {
		return `{"name":"orders","cluster":"prod","cloud_space_id":"` + cloudSpace + `","tenant_cr_name":"` + env + `","kind":"worker","registry":"ignored","image_name":"ignored",
			"workload":{"source_app_id":"app-web","command":["./orders"]}}`
	}

	t.Run("takes the source's image and environment", func(t *testing.T) {
		repo := &backgroundAppRepo{app: source}
		rec := serve(t, backgroundHandler(t, repo, true).CreateApp, http.MethodPost, "/apps", body("cs-1", ""))
		if rec.Code != http.StatusCreated {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		got := repo.created[0]
		if got.Image != source.Image || got.Source.Type != models.SourceTypeApp || got.TenantCRName != "dev" {
			t.Fatalf("created %+v", got)
		}
		if got.Workload.SourceAppID != "app-web" || got.Workload.KeepInStep == nil || !*got.Workload.KeepInStep {
			t.Fatalf("workload %+v", got.Workload)
		}
	})

	t.Run("refuses another environment", func(t *testing.T) {
		repo := &backgroundAppRepo{app: source}
		rec := serve(t, backgroundHandler(t, repo, true).CreateApp, http.MethodPost, "/apps", body("cs-1", "prod"))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "same environment") {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
	})

	t.Run("refuses a source it can't find", func(t *testing.T) {
		repo := &backgroundAppRepo{}
		rec := serve(t, backgroundHandler(t, repo, true).CreateApp, http.MethodPost, "/apps", body("cs-1", ""))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "wasn't found") {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
	})
}

func TestUpdateWorkloadKeepsImageLinkWhenLeftOut(t *testing.T) {
	keep := true
	repo := &backgroundAppRepo{app: &models.App{ID: "app-1", Kind: models.AppKindWorker, Status: models.AppStatusRunning, Image: "shop:v1",
		Workload: &models.Workload{SourceAppID: "app-web", KeepInStep: &keep}}}
	rec := serve(t, backgroundHandler(t, repo, true).UpdateWorkload, http.MethodPut, "/apps/app-1/workload", `{"command":["./next"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	w := repo.updated.Workload
	if w.SourceAppID != "app-web" || !*w.KeepInStep || w.Command[0] != "./next" {
		t.Fatalf("workload %+v", w)
	}
}

func TestCreateQueueWorkerNeedsItsOwnFlag(t *testing.T) {
	body := `{"name":"orders","cluster":"prod","cloud_space_id":"cs-1","image_name":"busybox","kind":"queue-worker",
		"workload":{"queue":{"type":"rabbitmq","name":"orders","connection_env_key":"AMQP_URL"}}}`
	repo := &backgroundAppRepo{}
	rec := serve(t, backgroundHandler(t, repo, true).CreateApp, http.MethodPost, "/apps", body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Queue workers aren't available") {
		t.Fatalf("flag off: %d %s", rec.Code, rec.Body)
	}
	// On, but the connection isn't one of its variables.
	rec = serve(t, backgroundHandler(t, repo, true).WithQueueWorkers(true).CreateApp, http.MethodPost, "/apps", body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "AMQP_URL") {
		t.Fatalf("no variable: %d %s", rec.Code, rec.Body)
	}
}

func TestCreateManagedQueueNeedsItsOwnFlag(t *testing.T) {
	body := `{"name":"queue","cluster":"prod","cloud_space_id":"cs-1","kind":"managed-queue"}`
	rec := serve(t, backgroundHandler(t, &backgroundAppRepo{}, true).CreateApp, http.MethodPost, "/apps", body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Managed queues aren't available") {
		t.Fatalf("flag off: %d %s", rec.Code, rec.Body)
	}
	// With no secret storage, it's refused rather than keeping a password in plain text.
	rec = serve(t, backgroundHandler(t, &backgroundAppRepo{}, true).WithManagedQueues(true).CreateApp, http.MethodPost, "/apps", body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "secret variables") {
		t.Fatalf("no sealer: %d %s", rec.Code, rec.Body)
	}
}

func TestKeepManagedQueue(t *testing.T) {
	on := func(id string) *models.Workload { return &models.Workload{Queue: &models.QueueTrigger{ManagedQueueID: id}} }
	if err := keepManagedQueue(on("a"), on("b")); err == nil {
		t.Error("moving to another queue should be refused")
	}
	if err := keepManagedQueue(on("a"), &models.Workload{}); err == nil {
		t.Error("dropping the queue should be refused")
	}
	if err := keepManagedQueue(&models.Workload{Queue: &models.QueueTrigger{Type: "redis"}}, on("a")); err == nil {
		t.Error("adding a managed queue later should be refused: its connection is set at creation")
	}
	kept := &models.Workload{Queue: &models.QueueTrigger{MaxInstances: 9}}
	if err := keepManagedQueue(on("a"), kept); err != nil || kept.Queue.ManagedQueueID != "a" {
		t.Errorf("leaving it out keeps it: %v %+v", err, kept.Queue)
	}
}
