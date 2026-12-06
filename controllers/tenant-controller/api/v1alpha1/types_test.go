package v1alpha1

import "testing"

func TestEffectivePlacementDefaultsToTKS(t *testing.T) {
	for _, spec := range []TenantSpec{{}, {Placement: &Placement{}}} {
		if got := spec.EffectivePlacement(); got.Type != PlacementTKS || got.ClusterID != "" {
			t.Fatalf("EffectivePlacement() = %+v, want tks", got)
		}
	}
	spec := TenantSpec{Placement: &Placement{Type: PlacementCluster, ClusterID: "c-1"}}
	if got := spec.EffectivePlacement(); got.Type != PlacementCluster || got.ClusterID != "c-1" {
		t.Fatalf("EffectivePlacement() = %+v, want cluster c-1", got)
	}
}

func TestDeepCopyDoesNotSharePlacement(t *testing.T) {
	orig := &Tenant{Spec: TenantSpec{Placement: &Placement{Type: PlacementCluster, ClusterID: "c-1"}}}
	cp := orig.DeepCopy()
	cp.Spec.Placement.ClusterID = "c-2"
	if orig.Spec.Placement.ClusterID != "c-1" {
		t.Fatal("DeepCopy shares the Placement pointer with the original")
	}
}
