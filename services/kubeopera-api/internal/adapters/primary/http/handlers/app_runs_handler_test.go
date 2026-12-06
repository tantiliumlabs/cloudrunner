package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/services"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

type stubRuns struct{ rows []*models.AppRun }

func (s *stubRuns) Upsert(_ context.Context, r *models.AppRun) (bool, error) {
	s.rows = append(s.rows, r)
	return false, nil
}
func (s *stubRuns) Find(_ context.Context, _, _, id string) (*models.AppRun, error) {
	for _, r := range s.rows {
		if r.ID == id {
			return r, nil
		}
	}
	return nil, context.Canceled
}
func (s *stubRuns) List(_ context.Context, f ports.AppRunFilter) ([]*models.AppRun, error) {
	out := []*models.AppRun{}
	for _, r := range s.rows {
		if f.Status == "" || string(r.Status) == f.Status {
			out = append(out, r)
		}
	}
	return out, nil
}

type stubRunner struct {
	live    []*models.AppRun
	started *models.AppRun
}

func (s *stubRunner) ListRuns(context.Context, *models.App) ([]*models.AppRun, error) {
	return s.live, nil
}
func (s *stubRunner) StartRun(context.Context, *models.App, string) (*models.AppRun, error) {
	return s.started, nil
}
func (s *stubRunner) CancelRun(context.Context, *models.App, string) error { return nil }
func (s *stubRunner) RunPods(context.Context, *models.App, string) ([]string, error) {
	return nil, nil
}

func (*stubRunner) SuspendRun(context.Context, *models.App, string) error { return nil }

func runRouter(t *testing.T, runner *stubRunner, app *models.App, withRuns bool) http.Handler {
	t.Helper()
	repo := &backgroundAppRepo{app: app}
	appService := services.NewAppService(repo, nil, nil, nil, nil, nil, nil)
	h := NewAppHandler(appService, nil, nil, nil, zap.NewNop())
	if withRuns {
		h.WithRuns(services.NewRunService(appService, &stubRuns{}, runner, nil, nil, nil))
	}
	r := chi.NewRouter()
	r.Use(middleware.JWTMiddleware(auth.NewJWTAuth(testJWTSecret)))
	r.Post("/apps/{appId}/runs", h.RunNow)
	r.Get("/apps/{appId}/runs", h.ListRuns)
	r.Get("/apps/{appId}/runs/{runId}/logs", h.GetRunLogs)
	r.Post("/apps/{appId}/pause", h.PauseSchedule)
	r.Get("/schedule/preview", h.SchedulePreview)
	return r
}

func callRoute(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"tenant_id": "tenant-a", "user_type": "customer"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRunRoutes(t *testing.T) {
	job := &models.App{ID: "app-1", Name: "report", Namespace: "report", TenantID: "tenant-a", Kind: models.AppKindJob, Status: models.AppStatusPaused}
	web := &models.App{ID: "app-1", Name: "shop", TenantID: "tenant-a", Status: models.AppStatusRunning}
	going := &models.AppRun{ID: "r1", JobName: "report-1", Status: models.RunRunning}

	for _, tc := range []struct {
		name     string
		app      *models.App
		runner   *stubRunner
		noRuns   bool
		method   string
		path     string
		want     int
		wantBody string
	}{
		{name: "run now", app: job, runner: &stubRunner{started: &models.AppRun{ID: "r2", Status: models.RunRunning}}, method: http.MethodPost, path: "/apps/app-1/runs", want: http.StatusCreated, wantBody: `"id":"r2"`},
		{name: "already running is a conflict", app: job, runner: &stubRunner{live: []*models.AppRun{going}, started: going}, method: http.MethodPost, path: "/apps/app-1/runs", want: http.StatusConflict, wantBody: "already going"},
		{name: "web app has no runs", app: web, runner: &stubRunner{}, method: http.MethodPost, path: "/apps/app-1/runs", want: http.StatusBadRequest, wantBody: "Only jobs"},
		{name: "unknown app", app: nil, runner: &stubRunner{}, method: http.MethodGet, path: "/apps/app-1/runs", want: http.StatusNotFound},
		{name: "runs off", app: job, noRuns: true, method: http.MethodGet, path: "/apps/app-1/runs", want: http.StatusServiceUnavailable},
		{name: "list", app: job, runner: &stubRunner{live: []*models.AppRun{going}}, method: http.MethodGet, path: "/apps/app-1/runs?status=running", want: http.StatusOK, wantBody: `"id":"r1"`},
		{name: "unknown run's logs", app: job, runner: &stubRunner{}, method: http.MethodGet, path: "/apps/app-1/runs/nope/logs", want: http.StatusNotFound},
		{name: "pause needs a schedule", app: job, runner: &stubRunner{}, method: http.MethodPost, path: "/apps/app-1/pause", want: http.StatusBadRequest, wantBody: "Only scheduled"},
		{name: "preview", app: job, runner: &stubRunner{}, method: http.MethodGet, path: "/schedule/preview?cron=0+2+*+*+*&tz=Europe/London&n=2", want: http.StatusOK, wantBody: "next_runs"},
		{name: "bad preview", app: job, runner: &stubRunner{}, method: http.MethodGet, path: "/schedule/preview?cron=daily", want: http.StatusBadRequest, wantBody: "invalid schedule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := callRoute(t, runRouter(t, tc.runner, tc.app, !tc.noRuns), tc.method, tc.path)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestRunLogsAfterCleanupSayExpired(t *testing.T) {
	job := &models.App{ID: "app-1", Name: "report", Namespace: "report", TenantID: "tenant-a", Kind: models.AppKindJob, Status: models.AppStatusPaused}
	done := &models.AppRun{ID: "r1", Status: models.RunRunning}
	done.Finish(models.RunSucceeded, "", done.StartedAt)
	rec := callRoute(t, runRouter(t, &stubRunner{live: []*models.AppRun{done}}, job, true), http.MethodGet, "/apps/app-1/runs/r1/logs")
	// The stub repository records it on the sync that runs first.
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"expired":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
