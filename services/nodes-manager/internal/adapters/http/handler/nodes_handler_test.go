package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	authMiddleware "github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/clusters"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/usecase"
)

const secret = "test-secret"

func token(t *testing.T, userType string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "u1", "sub": "u1", "email": "admin@example.com", "user_type": userType, "role": "admin",
		"exp": time.Now().Add(time.Hour).Unix(), "type": "access",
	})
	s, err := tok.SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func server(t *testing.T) http.Handler {
	t.Helper()
	kube := fake.NewClientset(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "w1"},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	})
	reg := clusters.NewStatic(&clusters.Cluster{Info: clusters.Info{ID: "c1", Name: "dev", Provider: "azure", IsHost: true}, Kube: kube})
	h := NewHandler(nil, nil, nil, zap.NewNop()).WithNodeManagement(&NodeManagement{
		Clusters: reg,
		Groups:   usecase.NewNodeGroupService(nil, 10, nil, zap.NewNop()),
		Drains:   usecase.NewDrainService(usecase.DefaultDrainSettings(), nil, nil, zap.NewNop()),
	})
	r := chi.NewRouter()
	h.RegisterRoutes(r, authMiddleware.NewJWTAuth(secret))
	return r
}

func do(t *testing.T, srv http.Handler, method, path, userType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if userType != "" {
		req.Header.Set("Authorization", "Bearer "+token(t, userType))
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	return w
}

func TestNodeRoutesAreSuperAdminOnly(t *testing.T) {
	srv := server(t)
	if w := do(t, srv, http.MethodGet, "/api/v1/clusters/c1/nodes", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", w.Code)
	}
	for _, ut := range []string{"customer", "admin"} {
		if w := do(t, srv, http.MethodGet, "/api/v1/clusters/c1/nodes", ut); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", ut, w.Code)
		}
		if w := do(t, srv, http.MethodPost, "/api/v1/clusters/c1/nodes/w1/cordon", ut); w.Code != http.StatusForbidden {
			t.Errorf("%s cordon: %d, want 403", ut, w.Code)
		}
	}
	w := do(t, srv, http.MethodGet, "/api/v1/clusters/c1/nodes", "super_admin")
	if w.Code != http.StatusOK {
		t.Fatalf("super_admin: %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Nodes []struct{ Name string } `json:"nodes"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if len(body.Nodes) != 1 || body.Nodes[0].Name != "w1" {
		t.Errorf("nodes = %s", w.Body.String())
	}
	// "host" resolves to the host cluster.
	if w := do(t, srv, http.MethodGet, "/api/v1/clusters/host/nodes/w1", "super_admin"); w.Code != http.StatusOK {
		t.Errorf("host alias: %d", w.Code)
	}
}

func TestNodeErrorsMapToStatuses(t *testing.T) {
	srv := server(t)
	if w := do(t, srv, http.MethodGet, "/api/v1/clusters/nope/nodes", "super_admin"); w.Code != http.StatusNotFound {
		t.Errorf("unknown cluster: %d", w.Code)
	}
	if w := do(t, srv, http.MethodGet, "/api/v1/clusters/c1/nodes/missing", "super_admin"); w.Code != http.StatusNotFound {
		t.Errorf("unknown node: %d", w.Code)
	}
	// The cluster is on Azure, which has no node group provider here.
	if w := do(t, srv, http.MethodGet, "/api/v1/clusters/c1/nodegroups", "super_admin"); w.Code != http.StatusNotImplemented {
		t.Errorf("unsupported cloud: %d %s", w.Code, w.Body.String())
	}
	if w := do(t, srv, http.MethodPost, "/api/v1/clusters/c1/nodes/w1/drain", "super_admin"); w.Code != http.StatusBadRequest {
		t.Errorf("drain without a body: %d", w.Code)
	}

	h := NewHandler(nil, nil, nil, zap.NewNop())
	for err, want := range map[error]int{
		&usecase.ValidationError{Msg: "x"}:             http.StatusBadRequest,
		fmt.Errorf("w: %w", port.ErrForbidden):         http.StatusForbidden,
		fmt.Errorf("w: %w", port.ErrConflict):          http.StatusConflict,
		fmt.Errorf("w: %w", port.ErrNotConfigured):     http.StatusServiceUnavailable,
		fmt.Errorf("w: %w", port.ErrNodeGroupNotFound): http.StatusNotFound,
		errors.New("boom"):                             http.StatusInternalServerError,
	} {
		w := httptest.NewRecorder()
		h.nodeError(w, err, "op")
		if w.Code != want {
			t.Errorf("%v -> %d, want %d", err, w.Code, want)
		}
	}

}

// agent-runtime's service token may preview and start drains (its
// drain_node_action tool), and nothing else.
func TestAgentRuntimeMayOnlyDrain(t *testing.T) {
	srv := server(t)
	send := func(method, path, userID string) int {
		tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"user_id": userID, "sub": userID, "email": userID + "@system.internal", "user_type": "service", "role": "service",
			"exp": time.Now().Add(time.Hour).Unix(),
		})
		s, err := tok.SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+s)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w.Code
	}
	if c := send(http.MethodGet, "/api/v1/clusters/host/nodes/w1/drain/preview", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"); c != http.StatusOK {
		t.Errorf("drain preview: %d, want 200", c)
	}
	// No body: past the auth check, refused by the handler.
	if c := send(http.MethodPost, "/api/v1/clusters/host/nodes/w1/drain", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"); c != http.StatusBadRequest {
		t.Errorf("drain: %d, want 400", c)
	}
	for _, p := range [][2]string{
		{http.MethodGet, "/api/v1/clusters"},
		{http.MethodGet, "/api/v1/clusters/c1/nodes"},
		{http.MethodPost, "/api/v1/clusters/c1/nodes/w1/cordon"},
		{http.MethodPatch, "/api/v1/clusters/c1/nodegroups/g1"},
	} {
		if c := send(p[0], p[1], "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime"); c != http.StatusForbidden {
			t.Errorf("%s %s: %d, want 403", p[0], p[1], c)
		}
	}
	if c := send(http.MethodGet, "/api/v1/clusters/c1/nodes/w1/drain/preview", "some-other-service"); c != http.StatusForbidden {
		t.Errorf("another service's token: %d, want 403", c)
	}
}

// Plimsoll's service token reads capacity, and can do nothing else here.
func TestPlimsollMayOnlyUseCapacity(t *testing.T) {
	srv := server(t)
	send := func(method, path, userID, userType string) int {
		s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"user_id": userID, "email": userID + "@system.internal", "user_type": userType, "role": "service",
			"exp": time.Now().Add(time.Hour).Unix(),
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+s)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w.Code
	}
	const snap = "/api/v1/capacity/clusters/c1/snapshot"
	for _, c := range []struct {
		method, path, user, kind string
		want                     int
	}{
		{"GET", "/api/v1/capacity/clusters", "plimsoll", "service", 200},
		{"GET", snap, "plimsoll", "service", 200},
		{"GET", snap, "u1", "super_admin", 200},
		{"GET", "/api/v1/capacity/clusters/nope/snapshot", "plimsoll", "service", 404},
		{"GET", "/api/v1/capacity/clusters/c1/headroom", "plimsoll", "service", 200},
		{"GET", "/api/v1/capacity/clusters/c1/headroom", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime", "service", 403},
		{"PUT", "/api/v1/capacity/clusters/c1/headroom/nodegroup/x", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime", "service", 403},
		{"PUT", "/api/v1/capacity/clusters/c1/headroom/nodegroup/x", "u1", "customer", 403},
		{"PUT", "/api/v1/capacity/clusters/c1/holds/nodegroup/x", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime", "service", 403},
		{"DELETE", "/api/v1/capacity/clusters/c1/holds/nodegroup/x", "plimsoll", "service", 200},
		{"POST", "/api/v1/capacity/clusters/c1/nodegroups/x/remove-node", "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime", "service", 403},
		{"POST", "/api/v1/capacity/clusters/c1/nodegroups/x/remove-node", "u1", "customer", 403},
		{"GET", "/api/v1/capacity/drains/nope", "plimsoll", "service", 404},
		{"GET", snap, "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime", "service", 403},
		{"GET", snap, "plimsoll", "customer", 403}, // a person can't claim its name
		{"GET", "/api/v1/clusters/c1/nodes", "plimsoll", "service", 403},
		{"POST", "/api/v1/clusters/c1/nodes/w1/drain", "plimsoll", "service", 403},
		{"DELETE", "/api/v1/karpenter/clusters/c1/nodepools/x", "plimsoll", "service", 403},
	} {
		if got := send(c.method, c.path, c.user, c.kind); got != c.want {
			t.Errorf("%s %s as %s/%s: %d, want %d", c.method, c.path, c.user, c.kind, got, c.want)
		}
	}
}
