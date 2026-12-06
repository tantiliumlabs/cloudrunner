package handler

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
)

const testSecret = "test-secret"

// incidentsByID answers GetIncident/ListEvents; nothing else is called.
type incidentsByID struct {
	ports.Repository
	byID map[string]*domain.Incident
}

func (r *incidentsByID) GetIncident(_ context.Context, id string) (*domain.Incident, error) {
	if inc, ok := r.byID[id]; ok {
		return inc, nil
	}
	return nil, sql.ErrNoRows
}

func (r *incidentsByID) ListEvents(context.Context, string) ([]domain.IncidentEvent, error) {
	return nil, nil
}

func token(t *testing.T, userType, tenantID string) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u-1", "user_type": userType, "tenant_id": tenantID,
	}).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestIncidentOwnership(t *testing.T) {
	repo := &incidentsByID{byID: map[string]*domain.Incident{
		"app-inc":    {ID: "app-inc", TenantID: "tenant-a", AppID: "app-1"},
		"legacy-inc": {ID: "legacy-inc"},
	}}
	h := New(services.NewIncidentService(repo, nil), nil, repo, authmiddleware.NewJWTConfig(testSecret))
	router := h.Router()

	cases := []struct {
		name, path, userType, tenant string
		want                         int
	}{
		{"own app incident", "/api/v1/incidents/app-inc", "customer", "tenant-a", http.StatusOK},
		{"own app incident timeline", "/api/v1/incidents/app-inc/timeline", "customer", "tenant-a", http.StatusOK},
		{"another tenant's app incident", "/api/v1/incidents/app-inc", "customer", "tenant-b", http.StatusNotFound},
		{"another tenant's timeline", "/api/v1/incidents/app-inc/timeline", "customer", "tenant-b", http.StatusNotFound},
		{"incident without a tenant, as before", "/api/v1/incidents/legacy-inc", "customer", "tenant-b", http.StatusOK},
		{"staff see everything", "/api/v1/incidents/app-inc", "super_admin", "", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, c.path, nil)
			req.Header.Set("Authorization", "Bearer "+token(t, c.userType, c.tenant))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("got %d, want %d: %s", rec.Code, c.want, rec.Body.String())
			}
		})
	}
}
