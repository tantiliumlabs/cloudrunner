package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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
