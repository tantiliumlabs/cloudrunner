package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/services"
)

type nopRepo struct{}

func (nopRepo) Save(context.Context, *domain.ActionRequest) error   { return nil }
func (nopRepo) Update(context.Context, *domain.ActionRequest) error { return nil }
func (nopRepo) List(context.Context, string, int) ([]*domain.ActionRequest, error) {
	return nil, nil
}
func (nopRepo) Get(context.Context, string) (*domain.ActionRequest, error) { return nil, nil }

// nopExecutor succeeds at everything, so a request that gets past the
// middleware answers 200 (or 400 for a missing action).
type nopExecutor struct{}

func (nopExecutor) ScaleDeployment(context.Context, string, string, int32) error { return nil }
func (nopExecutor) RestartPod(context.Context, string, string) error             { return nil }
func (nopExecutor) CordonNode(context.Context, string) error                     { return nil }
func (nopExecutor) UncordonNode(context.Context, string) error                   { return nil }
func (nopExecutor) DrainNode(context.Context, string) error                      { return nil }
func (nopExecutor) RollbackDeployment(context.Context, string, string) error     { return nil }

func token(t *testing.T, userType string) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1", "email": "u1@example.com", "user_type": userType, "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestTenantTokensCannotApproveOrChangeNodes(t *testing.T) {
	r := chi.NewRouter()
	RegisterRoutes(r, services.NewActionService(nopRepo{}, nopExecutor{}, nil), nopExecutor{}, authMiddleware.NewJWTAuth("test-secret"))

	cases := []struct {
		path, body string
		customer   int // status for a tenant (customer) token
	}{
		{"/api/v1/actions/a1/approve", "", http.StatusForbidden},
		{"/api/v1/actions/a1/reject", "", http.StatusForbidden},
		{"/api/v1/actions/drain", `{"node_name":"n1"}`, http.StatusForbidden},
		{"/api/v1/actions/uncordon", `{"node_name":"n1"}`, http.StatusForbidden},
		// agent-runtime calls rollback for tenant runs, after its gate.
		{"/api/v1/actions/rollback", `{"namespace":"shop","deployment_name":"web"}`, http.StatusOK},
	}
	for _, c := range cases {
		for _, userType := range []string{"customer", "super_admin"} {
			req := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(c.body))
			req.Header.Set("Authorization", "Bearer "+token(t, userType))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if userType == "customer" && rec.Code != c.customer {
				t.Errorf("%s as customer: want %d, got %d", c.path, c.customer, rec.Code)
			}
			if userType == "super_admin" && rec.Code == http.StatusForbidden {
				t.Errorf("%s as staff: got 403", c.path)
			}
		}
	}
}
