package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
)

// listRepo records the filter of the last listing.
type listRepo struct {
	ports.RunRepository
	got ports.RunFilter
}

func (r *listRepo) ListRuns(_ context.Context, f ports.RunFilter) ([]*domain.AgentRun, error) {
	r.got = f
	return nil, nil
}

func TestListRunsPaging(t *testing.T) {
	for query, want := range map[string]struct{ code, limit, offset int }{
		"":                     {200, 0, 0},
		"?limit=200&offset=50": {200, 200, 50},
		"?limit=-1":            {400, 0, 0},
		"?limit=ten":           {400, 0, 0},
		"?offset=-5":           {400, 0, 0},
	} {
		repo := &listRepo{}
		h := &Handler{svc: services.NewRunService(repo, nil, nil)}
		w := httptest.NewRecorder()
		h.listRuns(w, httptest.NewRequest(http.MethodGet, "/api/v1/runs"+query, nil))
		if w.Code != want.code || repo.got.Limit != want.limit || repo.got.Offset != want.offset {
			t.Errorf("%q: code %d, filter %+v, want %+v", query, w.Code, repo.got, want)
		}
	}
}

// keepQueue keeps the run instead of running it.
type keepQueue struct {
	ports.RunQueue
	run *domain.AgentRun
}

func (q *keepQueue) Enqueue(_ context.Context, r *domain.AgentRun) error {
	q.run = r
	return nil
}

func TestStaffAndServicesMayNarrowARunToOneTarget(t *testing.T) {
	for _, c := range []struct{ userType, body, cluster, target string }{
		{"super_admin", `{"agent_type":"capacity-reviewer","prompt":"p","cluster_id":"host"}`, "host", ""},
		{"super_admin", `{"agent_type":"capacity-reviewer","prompt":"p","cluster_id":"host","target_namespace":"t1"}`, "t1", "t1"},
		{"service", `{"agent_type":"capacity-reviewer","prompt":"p","cluster_id":"t1","target_namespace":"t1"}`, "t1", "t1"},
	} {
		q := &keepQueue{}
		svc := services.NewRunService(nil, nil, nil)
		svc.SetQueue(q)
		h := &Handler{svc: svc}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs", strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer "+token(t, c.userType, ""))
		w := httptest.NewRecorder()
		authMiddleware.RequireAuth(authMiddleware.NewJWTAuth(testSecret))(http.HandlerFunc(h.createRun)).ServeHTTP(w, req)
		if w.Code != http.StatusCreated || q.run.ClusterID != c.cluster || q.run.TargetNamespace != c.target || q.run.TenantID != "" {
			t.Errorf("%s %s: %d %+v", c.userType, c.body, w.Code, q.run)
		}
	}
}
