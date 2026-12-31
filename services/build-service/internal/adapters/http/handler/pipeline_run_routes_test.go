package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/services"
)

type emptyExecRepo struct{}

func (emptyExecRepo) CreateExecution(context.Context, *domain.PipelineExecution) error { return nil }
func (emptyExecRepo) GetExecution(context.Context, string) (*domain.PipelineExecution, error) {
	return nil, nil
}
func (emptyExecRepo) UpdateExecution(context.Context, *domain.PipelineExecution) error { return nil }
func (emptyExecRepo) ListActiveExecutions(context.Context, string) ([]*domain.PipelineExecution, error) {
	return nil, nil
}

// The pipeline-run routes live on the root router next to the existing
// /api/v1 subrouter -- check chi routes each request to the right one and
// that both fail closed.
func TestPipelineRunRoutes_AuthAndRouting(t *testing.T) {
	t.Setenv("API_KEY", "k")
	runs := services.NewPipelineRunService(emptyExecRepo{}, nil, nil, nil, nil, "")
	router := chi.NewRouter()
	RegisterRoutes(router, services.NewBuildService(nil, nil, nil, nil), services.NewWebhookService("", "", nil), runs)

	cases := []struct {
		method, path, apiKey, bearer string
		want                         int
	}{
		{"POST", "/api/v1/pipeline-runs", "", "", http.StatusUnauthorized},
		{"POST", "/api/v1/pipeline-runs", "wrong", "", http.StatusUnauthorized},
		// Authorized, but no Argo engine configured in this test.
		{"POST", "/api/v1/pipeline-runs", "k", "", http.StatusServiceUnavailable},
		{"PUT", "/api/v1/pipelines/p1/git-credentials", "", "", http.StatusUnauthorized},
		{"POST", "/internal/ci/runs/r1/environments/0/deploy", "", "", http.StatusUnauthorized},
		// The platform API key is not a run token.
		{"POST", "/internal/ci/runs/r1/environments/0/deploy", "k", "k", http.StatusUnauthorized},
		// Existing routes still reach the /api/v1 subrouter.
		{"GET", "/api/v1/builds/x/logs", "", "", http.StatusUnauthorized},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, nil)
		if c.apiKey != "" {
			req.Header.Set("X-Api-Key", c.apiKey)
		}
		if c.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+c.bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s %s (key=%q bearer=%q) = %d, want %d: %s", c.method, c.path, c.apiKey, c.bearer, rec.Code, c.want, rec.Body.String())
		}
	}
}
