package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/headroom"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/usecase"
)

func headroomServer(t *testing.T) (http.Handler, *fake.Clientset) {
	t.Helper()
	kube := fake.NewClientset(&corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "a1", Labels: map[string]string{"kubernetes.azure.com/agentpool": "pool1"}},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
	})
	reg := clusters.NewStatic(&clusters.Cluster{Info: clusters.Info{ID: "c1", Name: "dev", Provider: "azure", IsHost: true}, Kube: kube})
	h := NewHandler(nil, nil, nil, zap.NewNop()).WithNodeManagement(&NodeManagement{
		Clusters: reg,
		Groups:   usecase.NewNodeGroupService(nil, 10, nil, zap.NewNop()),
	})
	r := chi.NewRouter()
	h.RegisterRoutes(r, authMiddleware.NewJWTAuth(secret))
	return r, kube
}

func asPlimsoll(t *testing.T, srv http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "plimsoll", "email": "plimsoll@system.internal", "user_type": "service", "role": "service",
		"exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	return w
}

func TestPlimsollSetsHeadroom(t *testing.T) {
	srv, kube := headroomServer(t)
	const path = "/api/v1/capacity/clusters/c1/headroom/nodegroup/pool1"
	w := asPlimsoll(t, srv, http.MethodPut, path, `{"replicas":2,"pod_cpu_millis":500,"pod_memory_bytes":1073741824,"reason":"p90 at lead time"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("set: %d %s", w.Code, w.Body.String())
	}
	d, err := kube.AppsV1().Deployments(headroom.Namespace).Get(t.Context(), headroom.Name(entity.PoolNodeGroup, "pool1"), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if *d.Spec.Replicas != 2 || d.Spec.Template.Spec.NodeSelector["kubernetes.azure.com/agentpool"] != "pool1" {
		t.Errorf("deployment = %+v", d.Spec)
	}

	w = asPlimsoll(t, srv, http.MethodGet, "/api/v1/capacity/clusters/c1/headroom", "")
	var body struct {
		Headroom []entity.HeadroomSet `json:"headroom"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Headroom) != 1 || body.Headroom[0].Replicas != 2 {
		t.Errorf("list: %d %s", w.Code, w.Body.String())
	}

	if w := asPlimsoll(t, srv, http.MethodPut, path, `{"replicas":1,"pod_cpu_millis":500,"pod_memory_bytes":1073741824,"only_raise":true}`); w.Code != http.StatusConflict {
		t.Errorf("lowering with only_raise: %d %s", w.Code, w.Body.String())
	}
	for name, c := range map[string]struct {
		path, body string
		want       int
	}{
		"unknown field": {path, `{"replicas":1,"pods":3}`, http.StatusBadRequest},
		"too many":      {path, `{"replicas":999,"pod_cpu_millis":1,"pod_memory_bytes":1048576}`, http.StatusBadRequest},
		"other pool":    {"/api/v1/capacity/clusters/c1/headroom/other/other", `{"replicas":1,"pod_cpu_millis":1,"pod_memory_bytes":1048576}`, http.StatusBadRequest},
		"no karpenter":  {"/api/v1/capacity/clusters/c1/headroom/karpenter/general", `{"replicas":1,"pod_cpu_millis":1,"pod_memory_bytes":1048576}`, http.StatusNotImplemented},
		"no cluster":    {"/api/v1/capacity/clusters/nope/headroom/nodegroup/pool1", `{"replicas":1,"pod_cpu_millis":1,"pod_memory_bytes":1048576}`, http.StatusNotFound},
	} {
		if w := asPlimsoll(t, srv, http.MethodPut, c.path, c.body); w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", name, w.Code, c.want, w.Body.String())
		}
	}
}

type groupProvider struct {
	groups map[string]*entity.NodeGroup
	sets   []int
}

func (p *groupProvider) Provider() string { return "aws" }
func (p *groupProvider) List(context.Context, port.ClusterScope) ([]entity.NodeGroup, error) {
	var out []entity.NodeGroup
	for _, g := range p.groups {
		out = append(out, *g)
	}
	return out, nil
}
func (p *groupProvider) Get(_ context.Context, _ port.ClusterScope, id string) (*entity.NodeGroup, error) {
	if g, ok := p.groups[id]; ok {
		c := *g
		return &c, nil
	}
	return nil, port.ErrNodeGroupNotFound
}
func (p *groupProvider) SetSize(_ context.Context, _ port.ClusterScope, id string, c entity.SizeChange) error {
	p.sets = append(p.sets, *c.Desired)
	p.groups[id].Desired = *c.Desired
	return nil
}
func (p *groupProvider) RemoveInstance(context.Context, port.ClusterScope, string, string) error {
	return nil
}
func (p *groupProvider) ReplaceInstance(context.Context, port.ClusterScope, string, string) error {
	return nil
}

func TestPlimsollRaisesANodeGroupButNeverLowersIt(t *testing.T) {
	gp := &groupProvider{groups: map[string]*entity.NodeGroup{
		"workers": {ID: "workers", Name: "workers", Min: 1, Max: 6, Desired: 2, Current: 2},
		"scaled":  {ID: "scaled", Name: "scaled", Min: 1, Max: 6, Desired: 2, AutoscalerManaged: true},
		"db":      {ID: "db", Name: "db", Min: 1, Max: 1, Desired: 1, Protected: true, ProtectedReason: "Postgres"},
	}}
	kube := fake.NewClientset()
	tenant := fake.NewClientset()
	reg := clusters.NewStatic(
		&clusters.Cluster{Info: clusters.Info{ID: "c1", Name: "dev", Provider: "aws", IsHost: true}, Kube: kube},
		&clusters.Cluster{Info: clusters.Info{ID: "t1", Name: "acme", Provider: "aws", TenantID: "acme"}, Kube: tenant},
	)
	h := NewHandler(nil, nil, nil, zap.NewNop()).WithNodeManagement(&NodeManagement{
		Clusters: reg, Groups: usecase.NewNodeGroupService([]port.NodeGroupProvider{gp}, 10, nil, zap.NewNop()),
	})
	r := chi.NewRouter()
	h.RegisterRoutes(r, authMiddleware.NewJWTAuth(secret))

	raise := func(cluster, group, body string) int {
		return asPlimsoll(t, r, http.MethodPost, "/api/v1/capacity/clusters/"+cluster+"/nodegroups/"+group+"/raise", body).Code
	}
	// In order: each case sees the group as the ones before left it.
	for _, c := range []struct {
		name, cluster, group, body string
		want                       int
	}{
		{"raise", "c1", "workers", `{"desired":4,"reason":"forecast"}`, 200},
		{"same again", "c1", "workers", `{"desired":4,"reason":"forecast"}`, 200},
		{"lower", "c1", "workers", `{"desired":3,"reason":"x"}`, 409},
		{"over max", "c1", "workers", `{"desired":7,"reason":"x"}`, 400},
		{"no reason", "c1", "workers", `{"desired":5}`, 400},
		{"autoscaled", "c1", "scaled", `{"desired":3,"reason":"x"}`, 409},
		{"protected", "c1", "db", `{"desired":2,"reason":"x"}`, 403},
		{"missing", "c1", "nope", `{"desired":2,"reason":"x"}`, 404},
		{"tenant's", "t1", "workers", `{"desired":5,"reason":"x"}`, 501},
		{"unknown field", "c1", "workers", `{"desired":5,"min":0,"reason":"x"}`, 400},
	} {
		if got := raise(c.cluster, c.group, c.body); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	if len(gp.sets) != 1 || gp.sets[0] != 4 {
		t.Errorf("SetSize calls = %v, want one to 4", gp.sets)
	}
}
