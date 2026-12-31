package agentruntime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

func TestInvestigate(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/anomalies" || r.Header.Get("X-Internal-Key") != "k1" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"started","run_id":"run-1"}`))
	}))
	defer srv.Close()
	in := ports.Investigation{ID: "sig-1", Namespace: "vcluster-a", AppName: "shop", Metric: "memory_forecast", Severity: "high", Message: "soon"}
	res, err := New(srv.URL+"/", "k1").Investigate(context.Background(), in)
	if err != nil || res.Status != "started" || res.RunID != "run-1" {
		t.Fatalf("%+v %v", res, err)
	}
	if got["anomaly_id"] != "sig-1" || got["namespace"] != "vcluster-a" || got["resource"] != "shop" || got["severity"] != "high" {
		t.Fatalf("sent %v", got)
	}
	if _, err := New(srv.URL, "wrong").Investigate(context.Background(), in); err == nil {
		t.Fatal("a refusal wasn't an error")
	}
	if New("", "k") != nil || New("http://x", "") != nil {
		t.Fatal("half a configuration made a client")
	}
}
