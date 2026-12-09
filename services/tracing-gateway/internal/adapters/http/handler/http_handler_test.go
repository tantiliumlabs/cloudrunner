package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	resource "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	authmw "github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/jaeger"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/keys"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/traces"
)

const secret = "test-secret"

type fakeKeys struct{}

func (fakeKeys) Check(_ context.Context, k string) (*keys.Key, error) {
	switch k {
	case "tti_good":
		return &keys.Key{TenantID: "t1", Signals: []string{"traces"}}, nil
	case "tti_logs":
		return &keys.Key{TenantID: "t1", Signals: []string{"logs"}}, nil
	}
	return nil, keys.ErrInvalidKey
}

type fakeForward struct {
	got *coltrace.ExportTraceServiceRequest
}

func (f *fakeForward) Send(_ context.Context, r *coltrace.ExportTraceServiceRequest) error {
	f.got = r
	return nil
}

type emptyStore struct{ searched []jaeger.FindParams }

func (s *emptyStore) Services(context.Context) ([]string, error) {
	return []string{"t1/web", "t2/web", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"}, nil
}
func (s *emptyStore) Operations(context.Context, string) ([]string, error) { return nil, nil }
func (s *emptyStore) Find(_ context.Context, p jaeger.FindParams) ([]jaeger.RawTrace, error) {
	s.searched = append(s.searched, p)
	return nil, nil
}
func (s *emptyStore) Trace(context.Context, string) (*jaeger.RawTrace, error) {
	return nil, jaeger.ErrNotFound
}

func token(t *testing.T, claims jwt.MapClaims) string {
	claims["user_id"] = "u1"
	claims["email"] = "u@example.com"
	claims["exp"] = time.Now().Add(time.Hour).Unix()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func router(st *emptyStore, fw *fakeForward) http.Handler {
	return NewRouter(Deps{Traces: traces.New(st), JWT: authmw.NewJWTAuth(secret), Keys: fakeKeys{}, Forward: fw})
}

func TestIngestNeedsAKeyAndStampsTheTenant(t *testing.T) {
	fw := &fakeForward{}
	h := router(&emptyStore{}, fw)
	body, _ := proto.Marshal(&coltrace.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resource.Resource{Attributes: []*common.KeyValue{{Key: "service.name", Value: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: "web"}}}}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{Name: "GET /"}}}},
	}}})
	send := func(key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/traces", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/x-protobuf")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := send(""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no key: %d", w.Code)
	}
	if w := send("tti_logs"); w.Code != http.StatusForbidden {
		t.Fatalf("logs-only key: %d", w.Code)
	}
	if w := send("tti_good"); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-protobuf" {
		t.Fatalf("good key: %d", w.Code)
	}
	attrs := fw.got.ResourceSpans[0].Resource.Attributes
	found := map[string]string{}
	for _, kv := range attrs {
		found[kv.Key] = kv.Value.GetStringValue()
	}
	if found["service.name"] != "t1/web" || found["tantilium.tenant_id"] != "t1" {
		t.Fatalf("forwarded: %v", found)
	}
}

func TestQueriesAreScopedByToken(t *testing.T) {
	st := &emptyStore{}
	h := router(st, &fakeForward{})
	get := func(path, tok string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := get("/api/v1/services", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", w.Code)
	}
	if w := get("/api/v1/services", token(t, jwt.MapClaims{"user_type": "customer"})); w.Code != http.StatusForbidden {
		t.Fatalf("customer without tenant: %d", w.Code)
	}
	tenant := token(t, jwt.MapClaims{"user_type": "customer", "tenant_id": "t1"})
	w := get("/api/v1/services", tenant)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"services":["web"]}` {
		t.Fatalf("tenant services: %d %s", w.Code, w.Body)
	}
	// A tenant can't widen its scope with ?tenant_id=.
	_ = get("/api/v1/traces?service=web&tenant_id=t2", tenant)
	if p := st.searched[len(st.searched)-1]; p.Service != "t1/web" || p.Tags["tantilium.tenant_id"] != "t1" {
		t.Fatalf("tenant search params: %+v", p)
	}
	staff := token(t, jwt.MapClaims{"user_type": "super_admin"})
	if w := get("/api/v1/services", staff); !strings.Contains(w.Body.String(), "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime") {
		t.Fatalf("staff services: %s", w.Body)
	}
	if w := get("/api/v1/services?tenant_id=t2", staff); strings.TrimSpace(w.Body.String()) != `{"services":["web"]}` {
		t.Fatalf("staff as t2: %s", w.Body)
	}
	if w := get("/api/v1/traces/abc", tenant); w.Code != http.StatusNotFound {
		t.Fatalf("missing trace: %d", w.Code)
	}
}
