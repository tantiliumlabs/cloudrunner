package postgres

import (
	"context"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

// Placement columns (migration 017) round-trip, and a cluster created without
// a purpose is stored as a platform cluster.
func TestClusterRepositoryPlacementColumns(t *testing.T) {
	db := openTestDB(t)
	repo := NewClusterRepository(db)
	ctx := context.Background()

	host := &models.Cluster{Name: "Host", Source: models.ClusterSourceSelfRegistered, IsHost: true, IsTKS: true, Status: models.ClusterStatusReady}
	if err := repo.Create(ctx, host); err != nil {
		t.Fatalf("create host: %v", err)
	}
	workload := &models.Cluster{Name: "Tenant EKS", Source: models.ClusterSourceConnectedExisting, Status: models.ClusterStatusPending,
		Purpose: models.ClusterPurposeWorkload, TenantID: "tenant-1"}
	if err := repo.Create(ctx, workload); err != nil {
		t.Fatalf("create workload: %v", err)
	}

	got, err := repo.FindByID(ctx, host.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != models.ClusterPurposePlatform || !got.IsTKS || got.TenantID != "" {
		t.Fatalf("host = purpose %q tks %v tenant %q, want platform/true/empty", got.Purpose, got.IsTKS, got.TenantID)
	}
	got, err = repo.FindByID(ctx, workload.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != models.ClusterPurposeWorkload || got.IsTKS || got.TenantID != "tenant-1" {
		t.Fatalf("workload = purpose %q tks %v tenant %q, want workload/false/tenant-1", got.Purpose, got.IsTKS, got.TenantID)
	}

	all, err := repo.FindAll(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("FindAll = %d clusters, err %v; want 2", len(all), err)
	}

	bad := &models.Cluster{Name: "Bad", Source: models.ClusterSourceConnectedExisting, Purpose: models.ClusterPurposeWorkload}
	if err := repo.Create(ctx, bad); err == nil {
		t.Fatal("workload cluster without a tenant was accepted")
	}
}
