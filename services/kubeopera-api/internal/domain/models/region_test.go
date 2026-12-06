package models

import "testing"

func regionByKey(regions []Region, provider, code string) (Region, bool) {
	for _, r := range regions {
		if r.Provider == provider && r.Code == code {
			return r, true
		}
	}
	return Region{}, false
}

func host(provider, region string) *Cluster {
	return &Cluster{Provider: provider, Region: region, Status: ClusterStatusReady, Purpose: ClusterPurposePlatform, IsTKS: true}
}

func TestResolveRegionsHostWithoutRegionUsesFallback(t *testing.T) {
	clusters := []*Cluster{{Provider: "unknown", Status: ClusterStatusReady, IsHost: true}}
	regions := ResolveRegions(clusters, "eu-west-2", "")
	london, _ := regionByKey(regions, "aws", "eu-west-2")
	if !london.Available {
		t.Fatal("London should be available via the fallback region")
	}
	dublin, _ := regionByKey(regions, "aws", "eu-west-1")
	if dublin.Available || dublin.UnavailableReason != RegionUnavailableNotSetUp {
		t.Fatalf("Dublin has no host: %+v", dublin)
	}
	if p, c := PreferredRegion(regions); p != "aws" || c != "eu-west-2" {
		t.Fatalf("preferred = %s/%s", p, c)
	}
}

func TestResolveRegionsIgnoresClustersThatAreNotReady(t *testing.T) {
	c := host("aws", "eu-west-2")
	c.Status = ClusterStatusPending
	regions := ResolveRegions([]*Cluster{c}, "", "aws")
	for _, r := range regions {
		if r.Available {
			t.Fatalf("nothing should be available: %+v", r)
		}
	}
	if p, _ := PreferredRegion(regions); p != "" {
		t.Fatal("no preferred region without a host")
	}
}

func TestResolveRegionsAnyProviderWithAHostIsAvailable(t *testing.T) {
	regions := ResolveRegions([]*Cluster{host("gcp", "europe-west2"), host("azure", "uksouth")}, "", "")
	for _, key := range [][2]string{{"gcp", "europe-west2"}, {"azure", "uksouth"}} {
		r, ok := regionByKey(regions, key[0], key[1])
		if !ok || !r.Available || r.UnavailableReason != "" {
			t.Fatalf("%s/%s should be available: %+v", key[0], key[1], r)
		}
	}
	// The same code under another provider is a different place.
	if r, _ := regionByKey(regions, "gcp", "us-central1"); r.Available || r.UnavailableReason != RegionUnavailableNotSetUp {
		t.Fatalf("Iowa has no host: %+v", r)
	}
	if p, c := PreferredRegion(regions); p != "gcp" || c != "europe-west2" {
		t.Fatalf("preferred falls back to the first available region, got %s/%s", p, c)
	}
}

func TestResolveRegionsOnlyCountsPlatformHosts(t *testing.T) {
	workload := host("aws", "eu-west-1")
	workload.IsTKS = false
	workload.Purpose = ClusterPurposeWorkload
	workload.TenantID = "tenant-1"
	install := host("aws", "us-east-1")
	install.IsTKS = false // a connected cluster that only receives a platform install
	regions := ResolveRegions([]*Cluster{workload, install, nil}, "", "aws")
	for _, r := range regions {
		if r.Available {
			t.Fatalf("no region host, nothing should be available: %+v", r)
		}
	}
}

func TestResolveRegionsOffersUncataloguedHostRegion(t *testing.T) {
	regions := ResolveRegions([]*Cluster{host("aws", "ca-central-1"), host("gcp", "me-west1")}, "", "")
	for _, key := range [][2]string{{"aws", "ca-central-1"}, {"gcp", "me-west1"}} {
		r, ok := regionByKey(regions, key[0], key[1])
		if !ok || !r.Available || r.Name != key[1] {
			t.Fatalf("a host region outside the catalogue must be offered: %+v", r)
		}
	}
}

func TestResolveRegionsFiltersByProvider(t *testing.T) {
	regions := ResolveRegions([]*Cluster{host("azure", "uksouth")}, "", "azure")
	if len(regions) == 0 {
		t.Fatal("azure regions should be listed")
	}
	for _, r := range regions {
		if r.Provider != "azure" {
			t.Fatalf("filter leaked %+v", r)
		}
	}
}

func TestSummarizeProvidersCountsReadyRegionsInOrder(t *testing.T) {
	regions := ResolveRegions([]*Cluster{host("aws", "eu-west-2"), host("aws", "eu-west-1"), host("azure", "uksouth"), host("oci", "uk-london-1")}, "", "")
	got := SummarizeProviders(regions)
	want := []Provider{
		{ID: "aws", Label: "AWS", AvailableRegions: 2},
		{ID: "gcp", Label: "Google Cloud", AvailableRegions: 0},
		{ID: "azure", Label: "Azure", AvailableRegions: 1},
		{ID: "oci", Label: "oci", AvailableRegions: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("provider %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestRegionCatalogHasNoDuplicates(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range RegionCatalog {
		key := r.Provider + "/" + r.Code
		if seen[key] {
			t.Fatalf("duplicate %s", key)
		}
		seen[key] = true
	}
}
