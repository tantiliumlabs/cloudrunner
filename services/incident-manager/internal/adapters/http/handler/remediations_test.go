package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

// noFixes has no recorded fixes or changes, so nothing is ever proposed.
type noFixes struct {
	ports.RemediationRepository
	ports.AppIncidentRepository
	ports.AppPlatform
}

func (noFixes) ListRemediations(context.Context, string) ([]domain.Remediation, error) {
	return nil, nil
}
func (noFixes) GetRemediation(context.Context, string) (*domain.Remediation, error) {
	return nil, errors.New("not found")
}
func (noFixes) ListAppChanges(context.Context, string, time.Time, time.Time) ([]domain.AppChange, error) {
	return nil, nil
}
func (noFixes) ListRevisions(context.Context, string, string) (*ports.AppRevisions, error) {
	return &ports.AppRevisions{}, nil
}

func TestFixRoutesNeedTheIncidentToBeTheTenants(t *testing.T) {
	repo := &incidentsByID{byID: map[string]*domain.Incident{
		"app-inc":    {ID: "app-inc", TenantID: "tenant-a", AppID: "app-1"},
		"legacy-inc": {ID: "legacy-inc"},
	}}
	var nf noFixes
	newRouter := func(enabled bool) http.Handler {
		h := New(services.NewIncidentService(repo, nil), nil, repo, authmiddleware.NewJWTConfig(testSecret))
		if enabled {
			h.WithRemediations(services.NewRemediationService(repo, nf, nf, nf, time.Minute))
		}
		return h.Router()
	}
	enabled := newRouter(true)

	cases := []struct {
		name, method, path, userType, tenant string
		router                               http.Handler
		want                                 int
	}{
		{"own incident", http.MethodGet, "/api/v1/incidents/app-inc/remediations", "customer", "tenant-a", enabled, http.StatusOK},
		{"another tenant's incident", http.MethodGet, "/api/v1/incidents/app-inc/remediations", "customer", "tenant-b", enabled, http.StatusNotFound},
		// Readable as before, but nobody's to act on for a customer.
		{"incident without a tenant", http.MethodGet, "/api/v1/incidents/legacy-inc/remediations", "customer", "tenant-b", enabled, http.StatusNotFound},
		{"approve on another tenant's incident", http.MethodPost, "/api/v1/incidents/app-inc/remediations/rm-1/approve", "customer", "tenant-b", enabled, http.StatusNotFound},
		{"unknown fix", http.MethodPost, "/api/v1/incidents/app-inc/remediations/rm-1/approve", "customer", "tenant-a", enabled, http.StatusNotFound},
		{"staff", http.MethodGet, "/api/v1/incidents/app-inc/remediations", "super_admin", "", enabled, http.StatusOK},
		{"flag off", http.MethodGet, "/api/v1/incidents/app-inc/remediations", "customer", "tenant-a", newRouter(false), http.StatusNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			req.Header.Set("Authorization", "Bearer "+token(t, c.userType, c.tenant))
			rec := httptest.NewRecorder()
			c.router.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("got %d, want %d: %s", rec.Code, c.want, rec.Body.String())
			}
		})
	}
}
