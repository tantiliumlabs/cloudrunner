package handlers

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/primary/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/infrastructure/auth"
)

const testJWTSecret = "test-secret"

func token(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	claims["user_id"], claims["email"] = "u1", "u1@example.com"
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(testJWTSecret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newWorkflowProxy(t *testing.T, upstream http.HandlerFunc) http.Handler {
	t.Helper()
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	h := NewWorkflowHandler(srv.URL, "wm-key", zap.NewNop())
	return middleware.JWTMiddleware(auth.NewJWTAuth(testJWTSecret))(http.HandlerFunc(h.Proxy))
}

func TestWorkflowProxy_AssertsIdentityFromJWTOnly(t *testing.T) {
	var got http.Header
	var gotPath string
	proxy := newWorkflowProxy(t, func(w http.ResponseWriter, r *http.Request) {
		got, gotPath = r.Header.Clone(), r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"workflows":[]}`)
	})

	req := httptest.NewRequest("GET", "/api/v1/workflows?phase=Failed", nil)
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"tenant_id": "tenant-a", "user_type": "customer", "roles": []string{"Customer", "Tenant Admin"},
		"permissions": []string{"workflows:execute", "data-pipelines:write"}}))
	// Spoofing attempts from the browser must not survive.
	req.Header.Set("X-Kubeopera-Admin", "true")
	req.Header.Set("X-Kubeopera-Tenant-Id", "tenant-b")
	req.Header.Set("X-Kubeopera-Permissions", "workflows:execute,data-pipelines:delete")
	req.Header.Set("X-Api-Key", "guess")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/api/v1/workflows?phase=Failed" {
		t.Fatalf("upstream path = %s", gotPath)
	}
	if got.Get("X-Kubeopera-Tenant-Id") != "tenant-a" || got.Get("X-Kubeopera-Admin") != "" ||
		got.Get("X-Api-Key") != "wm-key" || got.Get("X-Kubeopera-Permissions") != "workflows:execute,data-pipelines:write" || got.Get("X-Kubeopera-User-Email") != "u1@example.com" {
		t.Fatalf("upstream headers = %v", got)
	}
	if got.Get("Authorization") != "" {
		t.Fatal("the caller's JWT must not be forwarded")
	}
}

func TestWorkflowProxy_CustomerWithoutTenantRefused(t *testing.T) {
	called := false
	proxy := newWorkflowProxy(t, func(http.ResponseWriter, *http.Request) { called = true })
	req := httptest.NewRequest("GET", "/api/v1/workflows", nil)
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"user_type": "customer"}))
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || called {
		t.Fatalf("status = %d, upstream called = %v", rec.Code, called)
	}
}

func TestWorkflowProxy_SuperAdminIsAdmin(t *testing.T) {
	var admin string
	proxy := newWorkflowProxy(t, func(w http.ResponseWriter, r *http.Request) { admin = r.Header.Get("X-Kubeopera-Admin") })
	req := httptest.NewRequest("GET", "/api/v1/workflow-clusters", nil)
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"user_type": "super_admin"}))
	proxy.ServeHTTP(httptest.NewRecorder(), req)
	if admin != "true" {
		t.Fatalf("admin header = %q", admin)
	}
}

func TestWorkflowProxy_StreamsEvents(t *testing.T) {
	proxy := newWorkflowProxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "event: run\ndata: {\"n\":%d}\n\n", i)
			fl.Flush()
		}
	})
	srv := httptest.NewServer(proxy)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/workflows/stream", nil)
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"tenant_id": "tenant-a", "user_type": "customer"}))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("Content-Type") != "text/event-stream" || strings.Count(string(body), "event: run") != 3 {
		t.Fatalf("content-type %q, body %q", resp.Header.Get("Content-Type"), body)
	}
}

func TestWorkflowProxy_ActingTenantOnlyForSuperAdmin(t *testing.T) {
	var acting string
	proxy := newWorkflowProxy(t, func(w http.ResponseWriter, r *http.Request) { acting = r.Header.Get("X-Kubeopera-Acting-Tenant") })

	req := httptest.NewRequest("POST", "/api/v1/ml-pipelines?acting_tenant=tenant-b", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"user_type": "super_admin"}))
	proxy.ServeHTTP(httptest.NewRecorder(), req)
	if acting != "tenant-b" {
		t.Fatalf("super_admin acting tenant = %q", acting)
	}

	acting = ""
	req = httptest.NewRequest("POST", "/api/v1/ml-pipelines?acting_tenant=tenant-b", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+token(t, jwt.MapClaims{"user_type": "customer", "tenant_id": "tenant-a"}))
	req.Header.Set("X-Kubeopera-Acting-Tenant", "tenant-b") // forged by the browser
	proxy.ServeHTTP(httptest.NewRecorder(), req)
	if acting != "" {
		t.Fatalf("a customer reached another tenant: acting = %q", acting)
	}
}
