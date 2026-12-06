package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

// The request and response shapes here mirror kubeopera-api's
// internal_remediation.go; keep the two in step.
func TestClientSpeaksKubeoperaAPIsInternalRoutes(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "k" {
			http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, r.Method+" "+r.URL.Path+" "+toJSON(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/revisions"):
			_, _ = w.Write([]byte(`{"revisions":[{"revision":4,"image":"mpayer:v2","resources":{"limits":{"memory":"512Mi","cpu":"500m"}},"is_current":true}],
				"resources":{"requests":{"memory":"256Mi"},"limits":{"memory":"512Mi"}},"replicas":2}`))
		case strings.HasSuffix(r.URL.Path, "/memory"):
			_, _ = w.Write([]byte(`{"previous_limit":"512Mi","previous_request":"256Mi","limit":"1Gi","request":"256Mi"}`))
		case strings.HasSuffix(r.URL.Path, "/health"):
			_, _ = w.Write([]byte(`{"healthy":false,"kind":"crash_loop","summary":"mpayer keeps crashing","ready":1,"desired":2,"images":["mpayer:v1"],"max_restarts":6}`))
		case strings.HasSuffix(r.URL.Path, "/rollback"):
			http.Error(w, `{"error":"Not Found","message":"revision not found"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := New(srv.URL+"/", "k")
	ctx := context.Background()
	maya := ports.Actor{ID: "u-1", Email: "maya@acme.test"}

	revs, err := c.ListRevisions(ctx, "tenant-a", "app-1")
	if err != nil || len(revs.Revisions) != 1 || revs.Revisions[0].MemoryLimit != "512Mi" || revs.Revisions[0].CPULimit != "500m" ||
		!revs.Revisions[0].IsCurrent || revs.MemoryRequest != "256Mi" || revs.Replicas != 2 {
		t.Fatalf("revisions = %+v, %v", revs, err)
	}
	prevLimit, prevReq, err := c.SetMemory(ctx, "tenant-a", "app-1", "1Gi", "", maya, "inc-1", "rm-1")
	if err != nil || prevLimit != "512Mi" || prevReq != "256Mi" {
		t.Fatalf("memory = %s %s %v", prevLimit, prevReq, err)
	}
	h, err := c.Health(ctx, "tenant-a", "app-1")
	if err != nil || h.Healthy || h.Ready != 1 || h.Summary != "mpayer keeps crashing" || h.Images[0] != "mpayer:v1" {
		t.Fatalf("health = %+v %v", h, err)
	}
	err = c.Rollback(ctx, "tenant-a", "app-1", 3, maya, "inc-1", "rm-1")
	if err == nil || !strings.Contains(err.Error(), "status 404 revision not found") {
		t.Fatalf("rollback err = %v", err)
	}

	want := []string{
		`GET /internal/v1/tenants/tenant-a/apps/app-1/revisions null`,
		`PUT /internal/v1/tenants/tenant-a/apps/app-1/memory {"actor_email":"maya@acme.test","actor_id":"u-1","incident_id":"inc-1","limit":"1Gi","remediation_id":"rm-1"}`,
		`GET /internal/v1/tenants/tenant-a/apps/app-1/health null`,
		`POST /internal/v1/tenants/tenant-a/apps/app-1/rollback {"actor_email":"maya@acme.test","actor_id":"u-1","incident_id":"inc-1","remediation_id":"rm-1","revision":3}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
