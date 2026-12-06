package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/http/authmiddleware"
	promclient "github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/prometheus"
	"github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/core/domain"
)

const secret = "test-secret"

func token(t *testing.T, userType string) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1", "user_type": userType, "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type promFake struct {
	mu      sync.Mutex
	queries []string
}

func (p *promFake) QueryInstant(_ context.Context, q string) ([]promclient.Sample, error) {
	p.mu.Lock()
	p.queries = append(p.queries, q)
	p.mu.Unlock()
	l := map[string]string{"exported_namespace": "kubeopera-core", "ingress": "kubeopera-backend", "path": "/api", "method": "GET"}
	switch {
	case strings.Contains(q, "histogram_quantile(0.5,"):
		return []promclient.Sample{{Labels: l, Value: 40}}, nil
	case strings.Contains(q, "histogram_quantile(0.99,"):
		return []promclient.Sample{{Labels: l, Value: 900}}, nil
	case strings.Contains(q, `status=~"5.."`):
		return []promclient.Sample{{Labels: l, Value: 0.5}}, nil
	}
	return []promclient.Sample{{Labels: l, Value: 10}}, nil
}

func call(t *testing.T, router http.Handler, path, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestOnlyPlatformStaff(t *testing.T) {
	router := NewRouter(&promFake{}, authmiddleware.NewJWTConfig(secret), nil)
	for _, path := range []string{"/api/v1/services/metrics", "/api/v1/endpoints/slowest", "/api/v1/endpoints/erroring"} {
		if rec := call(t, router, path, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s anonymous: %d", path, rec.Code)
		}
		if rec := call(t, router, path, token(t, "customer")); rec.Code != http.StatusForbidden {
			t.Errorf("%s customer: %d", path, rec.Code)
		}
	}
}

func TestServiceMetricsFromIngress(t *testing.T) {
	prom := &promFake{}
	router := NewRouter(prom, authmiddleware.NewJWTConfig(secret), nil)
	rec := call(t, router, "/api/v1/services/metrics?namespace=kubeopera-core&window=1h", token(t, "super_admin"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body struct {
		Services []domain.ServiceMetrics `json:"services"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if len(body.Services) != 1 {
		t.Fatalf("services: %+v", body.Services)
	}
	s := body.Services[0]
	if s.Service != "kubeopera-backend" || s.RequestRate != 10 || s.ErrorRate != 5 || s.Availability != 95 || *s.P50LatencyMs != 40 || *s.P99LatencyMs != 900 {
		t.Fatalf("figures: %+v", s)
	}
	for _, q := range prom.queries {
		if !strings.Contains(q, `exported_namespace="kubeopera-core"`) || !strings.Contains(q, "[1h]") || !strings.Contains(q, "nginx_ingress_controller_") {
			t.Errorf("query: %s", q)
		}
	}
}

func TestBadParams(t *testing.T) {
	router := NewRouter(&promFake{}, authmiddleware.NewJWTConfig(secret), nil)
	for _, path := range []string{`/api/v1/services/metrics?namespace=a"}`, "/api/v1/services/metrics?window=7d"} {
		if rec := call(t, router, path, token(t, "super_admin")); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func TestEndpoints(t *testing.T) {
	router := NewRouter(&promFake{}, authmiddleware.NewJWTConfig(secret), nil)
	rec := call(t, router, "/api/v1/endpoints/slowest", token(t, "super_admin"))
	var body struct {
		Endpoints []domain.EndpointMetrics `json:"endpoints"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusOK || len(body.Endpoints) != 1 || body.Endpoints[0].Endpoint != "/api" || body.Endpoints[0].P99Ms != 900 {
		t.Fatalf("slowest: %d %+v", rec.Code, body)
	}
}
