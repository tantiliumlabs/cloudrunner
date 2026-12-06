package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type regionClusterRepo struct {
	ports.ClusterRepository
	clusters []*models.Cluster
	err      error
}

func (f *regionClusterRepo) FindAll(context.Context) ([]*models.Cluster, error) {
	return f.clusters, f.err
}

func TestRegionListPrefersLondonAndHidesClusterDetails(t *testing.T) {
	repo := &regionClusterRepo{clusters: []*models.Cluster{
		{ID: "host-1", Name: "secret-host-name", Provider: "unknown", Status: models.ClusterStatusReady, IsHost: true},
	}}
	h := NewRegionHandler(repo, "eu-west-2", zap.NewNop())
	rec := httptest.NewRecorder()
	h.List(rec, httptest.NewRequest(http.MethodGet, "/api/v1/regions?provider=aws", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret-host-name") || strings.Contains(rec.Body.String(), "host-1") {
		t.Fatal("cluster identities must not leak to tenants")
	}
	var body regionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.PreferredRegion != "eu-west-2" {
		t.Fatalf("preferred = %q", body.PreferredRegion)
	}
	for _, r := range body.Regions {
		if r.Provider != "aws" {
			t.Fatalf("provider filter not applied: %+v", r)
		}
	}
}

func TestRegionListRepoError(t *testing.T) {
	h := NewRegionHandler(&regionClusterRepo{err: errors.New("db down")}, "eu-west-2", zap.NewNop())
	rec := httptest.NewRecorder()
	h.List(rec, httptest.NewRequest(http.MethodGet, "/api/v1/regions", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
}
