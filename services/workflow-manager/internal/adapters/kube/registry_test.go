package kube

import (
	"context"
	"io"
	"log/slog"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/adapters/argo"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

type staticSource struct{ clusters []domain.RegisteredCluster }

func (s *staticSource) ListClusters(context.Context) ([]domain.RegisteredCluster, error) {
	return s.clusters, nil
}

func newTestRegistry(src *staticSource) *Registry {
	core := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID("8f1c2d3e-aaaa-bbbb-cccc-000000000001")}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Spec: corev1.NodeSpec{ProviderID: "aws:///eu-north-1b/i-0abc"}},
	)
	return &Registry{source: src, hostCfg: &rest.Config{Host: "https://127.0.0.1:6443"}, hostCore: core,
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), clusters: map[string]*argo.Cluster{}, prints: map[string]string{}}
}

func TestRegistry_HostBeforeAndAfterRegistration(t *testing.T) {
	src := &staticSource{}
	r := newTestRegistry(src)
	ctx := context.Background()
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if r.HostID() != "host-8f1c2d3e" {
		t.Fatalf("provisional host id = %q", r.HostID())
	}
	c, _ := r.Get(r.HostID())
	if info := c.Info(); !info.IsHost || info.Provider != "aws" || info.Region != "eu-north-1" {
		t.Fatalf("self-inspected host = %+v", info)
	}

	// "Register this cluster" in the UI: same fingerprint, real id.
	src.clusters = []domain.RegisteredCluster{
		{ID: "c-123", Name: "Host Cluster", Provider: "aws", Region: "eu-north-1", IsHost: true,
			ClusterUID: "8f1c2d3e-aaaa-bbbb-cccc-000000000001"},
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if r.HostID() != "c-123" {
		t.Fatalf("host id after registration = %q", r.HostID())
	}
	if len(r.List()) != 1 {
		t.Fatalf("the registered host must not be watched twice: %d clusters", len(r.List()))
	}
}
