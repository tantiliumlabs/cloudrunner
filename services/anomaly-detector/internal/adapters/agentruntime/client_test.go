package agentruntime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
)

func TestInvestigate(t *testing.T) {
	var got anomalyRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/anomalies" || r.Header.Get("X-Internal-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"started","run_id":"r1","tenant_id":"t1"}`))
	}))
	defer srv.Close()

	if New("", "k") != nil || New(srv.URL, "") != nil {
		t.Fatal("unconfigured client must be nil")
	}
	c := New(srv.URL+"/", "k")
	res, err := c.Investigate(context.Background(), &domain.AnomalyEvent{ID: "a1", ClusterID: "host", Namespace: "vcluster-acme", Metric: "m", Severity: domain.SeverityHigh}, domain.ActionScaleDeployment)
	if err != nil || res.RunID != "r1" || res.TenantID != "t1" {
		t.Fatalf("res %+v %v", res, err)
	}
	if got.AnomalyID != "a1" || got.Namespace != "vcluster-acme" || got.SuggestedAction != "scale_deployment" || got.Severity != "high" {
		t.Fatalf("sent %+v", got)
	}
	if _, err := New(srv.URL, "wrong").Investigate(context.Background(), &domain.AnomalyEvent{ID: "a1"}, ""); err == nil {
		t.Fatal("expected an error on 401")
	}
}
