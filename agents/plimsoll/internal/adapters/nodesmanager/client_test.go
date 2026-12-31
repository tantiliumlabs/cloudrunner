package nodesmanager

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/servicetoken"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

func TestReadsClustersAndSnapshotsAsPlimsoll(t *testing.T) {
	var seen []jwt.MapClaims
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := jwt.MapClaims{}
		_, err := jwt.ParseWithClaims(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), claims,
			func(*jwt.Token) (any, error) { return []byte("s3cret"), nil })
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		seen = append(seen, claims)
		switch r.URL.Path {
		case "/api/v1/capacity/clusters":
			_, _ = w.Write([]byte(`{"clusters":[{"id":"host","is_host":true,"is_tks":true},{"id":"t1","tenant_id":"acme"}]}`))
		case "/api/v1/capacity/clusters/t%2F1/snapshot", "/api/v1/capacity/clusters/t/1/snapshot":
			http.NotFound(w, r)
		case "/api/v1/capacity/clusters/host/snapshot":
			_, _ = w.Write([]byte(`{"cluster":{"id":"host"},"snapshot":{"taken_at":"2026-12-14T09:00:00Z","complete":true,
				"capabilities":{"distribution":"tks","engine":"karpenter"},
				"pools":[{"name":"general","kind":"karpenter","demand":{"cpu_millis":1500,"memory_bytes":2048,"pods":3},"used":null,"boot_seconds":[90]}],
				"pending":[{"namespace":"shop","name":"web-1","request":{"cpu_millis":500}}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(srv.URL+"/", " s3cret\n")
	ctx := context.Background()
	cs, err := c.Clusters(ctx)
	if err != nil || len(cs) != 2 || !cs[0].IsTKS || cs[1].TenantID != "acme" {
		t.Fatalf("%+v %v", cs, err)
	}
	s, err := c.Snapshot(ctx, "host")
	if err != nil {
		t.Fatal(err)
	}
	p, ok := s.Pool("general")
	if !ok || p.Demand.CPUMillis != 1500 || p.Used != nil || s.Capabilities.Distribution != "tks" || s.Pending[0].Request.CPUMillis != 500 {
		t.Fatalf("%+v", s)
	}
	if _, err := c.Snapshot(ctx, "t/1"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a cluster id is one path segment: %v", err)
	}
	for _, cl := range seen {
		if cl["user_id"] != "plimsoll" || cl["user_type"] != "service" {
			t.Fatalf("claims %v", cl)
		}
	}
	if seen[0]["iat"] != seen[1]["iat"] {
		t.Error("the token should be reused while it is fresh")
	}
}

func TestNoSecretNoCall(t *testing.T) {
	if _, err := New("http://unused", "").Clusters(context.Background()); !errors.Is(err, servicetoken.ErrNoSecret) {
		t.Fatalf("got %v", err)
	}
}

func TestWritesHeadroomAndMapsARefusal(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/capacity/clusters/host/headroom":
			_, _ = w.Write([]byte(`{"headroom":[{"pool":"general","kind":"karpenter","replicas":2,"pod_cpu_millis":500,"pod_memory_bytes":1048576}]}`))
		case r.Method == http.MethodPut && r.Header.Get("Content-Type") == "application/json":
			var c domain.HeadroomChange
			_ = json.Unmarshal(body, &c)
			if c.Replicas == 1 {
				http.Error(w, `{"error":"would lower"}`, http.StatusConflict)
				return
			}
			_, _ = w.Write([]byte(`{"headroom":{"pool":"general","replicas":3}}`))
		case r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"changed":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, ctx := New(srv.URL, "s3cret"), context.Background()

	hs, err := c.Headroom(ctx, "host")
	if err != nil || len(hs) != 1 || hs[0].Total().CPUMillis != 1000 {
		t.Fatalf("%+v %v", hs, err)
	}
	h, err := c.SetHeadroom(ctx, "host", "karpenter", "general", domain.HeadroomChange{Replicas: 3, PodCPUMillis: 500, PodMemoryBytes: 1 << 20, OnlyRaise: true})
	if err != nil || h.Replicas != 3 {
		t.Fatalf("%+v %v", h, err)
	}
	if _, err := c.SetHeadroom(ctx, "host", "karpenter", "general", domain.HeadroomChange{Replicas: 1}); !errors.Is(err, ports.ErrRefused) {
		t.Errorf("409: %v", err)
	}
	if err := c.RaiseNodeGroup(ctx, "host", "dev workers", 4, "forecast"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got[1], `"only_raise":true`) || !strings.Contains(got[3], "/nodegroups/dev%20workers/raise") ||
		!strings.Contains(got[3], `"desired":4`) {
		t.Errorf("requests %q", got)
	}
}

func TestHoldsReleasesAndRemovals(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/holds/nodegroup/gke"):
			http.Error(w, `{"error":"on GKE keep the placeholders"}`, http.StatusNotImplemented)
		case r.Method == http.MethodPut:
			_, _ = w.Write([]byte(`{"method":"disruption_budget","until":"2026-12-16T12:00:00Z"}`))
		case r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"released":true}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"d1","node":"w3","status":"running"}`))
		default:
			_, _ = w.Write([]byte(`{"id":"d1","node":"w3","status":"succeeded"}`))
		}
	}))
	defer srv.Close()
	c, ctx := New(srv.URL, "s3cret"), context.Background()

	until, err := c.HoldPool(ctx, "host", "karpenter", "general", time.Hour, "ramp")
	if err != nil || until.Hour() != 12 {
		t.Errorf("hold: %v %v", until, err)
	}
	if _, err := c.HoldPool(ctx, "host", "nodegroup", "gke", time.Hour, "ramp"); !errors.Is(err, ports.ErrUnsupported) {
		t.Errorf("501: %v", err)
	}
	if err := c.ReleasePool(ctx, "host", "karpenter", "general"); err != nil {
		t.Error(err)
	}
	d, err := c.RemoveNode(ctx, "host", "dev workers", "spare")
	if err != nil || d.ID != "d1" || d.Node != "w3" {
		t.Errorf("remove: %+v %v", d, err)
	}
	if d, err := c.Drain(ctx, "d1"); err != nil || d.Status != "succeeded" {
		t.Errorf("drain: %+v %v", d, err)
	}
	want := []string{
		`PUT /api/v1/capacity/clusters/host/holds/karpenter/general {"minutes":60,"reason":"ramp"}`,
		`PUT /api/v1/capacity/clusters/host/holds/nodegroup/gke {"minutes":60,"reason":"ramp"}`,
		`DELETE /api/v1/capacity/clusters/host/holds/karpenter/general `,
		`POST /api/v1/capacity/clusters/host/nodegroups/dev%20workers/remove-node {"reason":"spare"}`,
		`GET /api/v1/capacity/drains/d1 `,
	}
	if !slices.Equal(got, want) {
		t.Errorf("requests %q", got)
	}
}
