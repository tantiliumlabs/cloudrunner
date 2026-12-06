package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/services"
)

type memControl struct{ c *domain.ScannerControl }

func (m *memControl) GetScannerControl(context.Context) (*domain.ScannerControl, error) {
	if m.c == nil {
		return &domain.ScannerControl{Schedule: domain.DefaultScannerSchedule()}, nil
	}
	c := *m.c
	return &c, nil
}

func (m *memControl) SaveScannerControl(_ context.Context, c *domain.ScannerControl) error {
	cp := *c
	m.c = &cp
	return nil
}

type fakeRuntime struct{ applied []bool }

func (f *fakeRuntime) Apply(_ context.Context, run bool) error {
	f.applied = append(f.applied, run)
	return nil
}

func (f *fakeRuntime) States(context.Context) []domain.ScannerState {
	return []domain.ScannerState{{Name: "Trivy", Kind: "deployment"}}
}

func scannerRouter(t *testing.T, withScanners bool) (http.Handler, *memControl, *fakeRuntime) {
	t.Helper()
	cfg := &handler.AuthConfig{
		JWTSecrets: handler.JWTSecrets(testSecret), ServiceAPIKey: testKey,
		Namespaces: &fakeResolver{}, TenantClusterID: "default",
	}
	repo, rt := &memControl{}, &fakeRuntime{}
	router := chi.NewRouter()
	var opts []handler.RouteOption
	if withScanners {
		opts = append(opts, handler.WithScanners(services.NewScannerService(repo, rt)))
	}
	handler.RegisterRoutes(router, services.NewSecurityService(&fakeRepo{}), cfg, opts...)
	return router, repo, rt
}

func call(router http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestScanners_OnlySuperAdminChanges(t *testing.T) {
	router, _, rt := scannerRouter(t, true)
	admin := bearer(token(t, "super_admin", testSecret, time.Now().Add(time.Hour)))
	service := bearer(token(t, "service", testSecret, time.Now().Add(time.Hour)))
	tenant := bearer(token(t, "customer", testSecret, time.Now().Add(time.Hour)))
	key := map[string]string{"X-API-Key": testKey}

	if rec := call(router, http.MethodGet, "/api/v1/scanners", "", tenant); rec.Code != http.StatusForbidden {
		t.Fatalf("tenant read: %d", rec.Code)
	}
	if rec := call(router, http.MethodGet, "/api/v1/scanners", "", service); rec.Code != http.StatusOK {
		t.Fatalf("service read: %d %s", rec.Code, rec.Body)
	}
	for _, h := range []map[string]string{tenant, service, key} {
		if rec := call(router, http.MethodPost, "/api/v1/scanners/start", "", h); rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin start should be 403, got %d", rec.Code)
		}
	}
	if len(rt.applied) != 0 {
		t.Fatalf("nothing should have been applied: %v", rt.applied)
	}

	rec := call(router, http.MethodPost, "/api/v1/scanners/start", `{"duration_minutes":60}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin start: %d %s", rec.Code, rec.Body)
	}
	var st struct {
		Run      bool   `json:"run"`
		Reason   string `json:"reason"`
		Override struct {
			Mode string `json:"mode"`
		} `json:"override"`
		Scanners []domain.ScannerState `json:"scanners"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Run || st.Reason != domain.ScannerReasonManualStart || st.Override.Mode != "run" || len(st.Scanners) != 1 {
		t.Fatalf("status after start: %s", rec.Body)
	}
	if len(rt.applied) != 1 || !rt.applied[0] {
		t.Fatalf("start should apply run=true at once: %v", rt.applied)
	}

	if rec := call(router, http.MethodPost, "/api/v1/scanners/stop", "", admin); rec.Code != http.StatusOK {
		t.Fatalf("admin stop: %d", rec.Code)
	}
	if rt.applied[len(rt.applied)-1] {
		t.Fatalf("stop should apply run=false")
	}
}

func TestScanners_ScheduleValidation(t *testing.T) {
	router, repo, _ := scannerRouter(t, true)
	admin := bearer(token(t, "super_admin", testSecret, time.Now().Add(time.Hour)))

	bad := `{"enabled":true,"days":[1],"start_time":"25:00","duration_minutes":60,"timezone":"UTC"}`
	if rec := call(router, http.MethodPut, "/api/v1/scanners/schedule", bad, admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad schedule: %d", rec.Code)
	}
	if rec := call(router, http.MethodPut, "/api/v1/scanners/schedule", `{"nope":1}`, admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	good := `{"enabled":true,"days":[1,3,5],"start_time":"08:30","duration_minutes":120,"timezone":"Europe/London"}`
	if rec := call(router, http.MethodPut, "/api/v1/scanners/schedule", good, admin); rec.Code != http.StatusOK {
		t.Fatalf("good schedule: %d %s", rec.Code, rec.Body)
	}
	if repo.c == nil || repo.c.Schedule.StartTime != "08:30" || repo.c.Schedule.Timezone != "Europe/London" || len(repo.c.Schedule.Days) != 3 {
		t.Fatalf("schedule not saved: %+v", repo.c)
	}
}

func TestScanners_NotEnabled(t *testing.T) {
	router, _, _ := scannerRouter(t, false)
	admin := bearer(token(t, "super_admin", testSecret, time.Now().Add(time.Hour)))
	if rec := call(router, http.MethodGet, "/api/v1/scanners", "", admin); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 without scanner control, got %d", rec.Code)
	}
}
