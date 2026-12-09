package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
)

type fakeAnomalies struct {
	got *domain.AnomalyEvent
	res services.AnomalyResult
}

func (f *fakeAnomalies) Handle(_ context.Context, ev *domain.AnomalyEvent) (services.AnomalyResult, error) {
	f.got = ev
	return f.res, nil
}

func TestReceiveAnomaly(t *testing.T) {
	f := &fakeAnomalies{res: services.AnomalyResult{Status: services.AnomalyStarted, RunID: "r1"}}
	h := &Handler{internalKey: "k"}
	h.SetAnomalies(f)
	r := chi.NewRouter()
	h.registerInternalUsage(r)

	post := func(key, body string) int {
		req := httptest.NewRequest(http.MethodPost, "/internal/v1/anomalies", strings.NewReader(body))
		if key != "" {
			req.Header.Set("X-Internal-Key", key)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	good := `{"anomaly_id":"a1","cluster_id":"host","namespace":"vcluster-acme","metric":"crash_loop_count","severity":"critical"}`
	if c := post("", good); c != http.StatusUnauthorized {
		t.Fatalf("no key: %d", c)
	}
	if c := post("k", `{"metric":"m"}`); c != http.StatusBadRequest {
		t.Fatalf("missing fields: %d", c)
	}
	if c := post("k", good); c != http.StatusAccepted || f.got.Namespace != "vcluster-acme" {
		t.Fatalf("started: %d %+v", c, f.got)
	}
	f.res = services.AnomalyResult{Status: services.AnomalyIgnored}
	if c := post("k", good); c != http.StatusOK {
		t.Fatalf("ignored: %d", c)
	}
}
