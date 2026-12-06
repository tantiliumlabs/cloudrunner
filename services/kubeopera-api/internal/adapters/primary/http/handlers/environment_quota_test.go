package handlers

import (
	"strings"
	"testing"

	kubernetesadapter "github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/adapters/secondary/kubernetes"
)

func q(cpu, mem string) *kubernetesadapter.TenantQuota {
	return &kubernetesadapter.TenantQuota{CPU: cpu, Memory: mem}
}

func TestParseAppQuota(t *testing.T) {
	got, err := parseAppQuota("1.5", "1536Mi")
	if err != nil || got.CPU != "1500m" || got.Memory != "1536Mi" {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, c := range []struct{ cpu, mem string }{
		{"1", ""}, {"", "1Gi"}, {"lots", "1Gi"}, {"1", "much"}, {"50m", "1Gi"}, {"1", "128Mi"},
	} {
		if _, err := parseAppQuota(c.cpu, c.mem); err == nil {
			t.Errorf("%q/%q must be rejected", c.cpu, c.mem)
		}
	}
}

func TestEnvironmentFootprint(t *testing.T) {
	f, err := environmentFootprint(q("1", "2Gi"), q("2", "4Gi"), q("750m", "768Mi"))
	if err != nil || f.milliCPU != 3750 || f.memBytes != (2<<30)+(4<<30)+(768<<20) {
		t.Fatalf("got %+v, %v", f, err)
	}
	// Without an app quota only the control plane counts, reserve or not.
	f, _ = environmentFootprint(q("1", "2Gi"), nil, q("750m", "768Mi"))
	if f.milliCPU != 1000 || f.memBytes != 2<<30 {
		t.Fatalf("unbounded environment: %+v", f)
	}
}

func TestCheckCloudSpaceCapacitySumsEnvironments(t *testing.T) {
	limit := &cloudSpaceQuota{CPU: 6, Memory: 12 * 1024}
	existing := []kubernetesadapter.TenantSummary{
		{CRName: "prod", ControlPlane: q("1", "2Gi"), AppQuota: q("2", "4Gi"), SystemReserve: q("750m", "768Mi")},
		{CRName: "old", ControlPlane: q("1", "2Gi")}, // made before quotas: control plane only
	}
	// Used: 4.75 cores, 8.75 GiB. Left: 1.25 cores, 3.25 GiB.
	small, _ := environmentFootprint(q("250m", "512Mi"), nil, nil)
	if err := checkCloudSpaceCapacity(limit, existing, "", small); err != nil {
		t.Fatalf("a fitting environment was refused: %v", err)
	}
	big, _ := environmentFootprint(q("1", "2Gi"), q("1", "1Gi"), q("750m", "768Mi"))
	err := checkCloudSpaceCapacity(limit, existing, "", big)
	if err == nil || !strings.Contains(err.Error(), "needs 2.75 cores of CPU, but only 1.25 cores of this cloudspace's 6 cores are left") {
		t.Fatalf("got %v", err)
	}
}

func TestCheckCloudSpaceCapacityExcludesTheResizedEnvironment(t *testing.T) {
	limit := &cloudSpaceQuota{CPU: 4, Memory: 8 * 1024}
	existing := []kubernetesadapter.TenantSummary{
		{CRName: "prod", ControlPlane: q("1", "2Gi"), AppQuota: q("2", "4Gi"), SystemReserve: q("750m", "768Mi")},
	}
	// Growing prod to 2.25 cores of apps: 1 + 2.25 + 0.75 = 4 cores, which fits once its old size isn't counted.
	grown, _ := environmentFootprint(q("1", "2Gi"), q("2250m", "4Gi"), q("750m", "768Mi"))
	if err := checkCloudSpaceCapacity(limit, existing, "prod", grown); err != nil {
		t.Fatalf("resize within the quota was refused: %v", err)
	}
	if err := checkCloudSpaceCapacity(limit, existing, "", grown); err == nil {
		t.Fatal("counting the old size too must refuse it")
	}
	memHeavy, _ := environmentFootprint(q("1", "2Gi"), q("1", "6Gi"), q("750m", "768Mi"))
	err := checkCloudSpaceCapacity(limit, existing, "prod", memHeavy)
	if err == nil || !strings.Contains(err.Error(), "8.75 GiB of memory, but only 8 GiB") {
		t.Fatalf("got %v", err)
	}
}

func TestCheckCloudSpaceCapacityUnlimited(t *testing.T) {
	huge, _ := environmentFootprint(q("64", "256Gi"), nil, nil)
	if err := checkCloudSpaceCapacity(&cloudSpaceQuota{}, nil, "", huge); err != nil {
		t.Fatalf("a cloudspace without a quota must accept anything: %v", err)
	}
	if err := checkCloudSpaceCapacity(nil, nil, "", huge); err != nil {
		t.Fatal(err)
	}
	// Only memory capped: CPU is never the reason.
	if err := checkCloudSpaceCapacity(&cloudSpaceQuota{Memory: 512 * 1024}, nil, "", huge); err != nil {
		t.Fatal(err)
	}
}
