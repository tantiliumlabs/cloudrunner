package models

import "sort"

// Region is one place a cloudspace can run, as offered to tenants in the
// setup flow and the new-app wizard. Available is true only when the
// platform has a ready host cluster for that provider and region; every
// other catalogue region is listed so the UI can say it isn't set up yet.
type Region struct {
	Provider          string `json:"provider"`
	Code              string `json:"code"`
	Name              string `json:"name"`
	Location          string `json:"location"`
	Available         bool   `json:"available"`
	UnavailableReason string `json:"unavailable_reason,omitempty"`
}

// Provider is one cloud a cloudspace can run on, with how many of its
// regions are ready. The UI lists every provider and never hard-codes which
// one is live.
type Provider struct {
	ID               string `json:"id"`
	Label            string `json:"label"`
	AvailableRegions int    `json:"available_regions"`
}

const (
	// RegionUnavailableNotSetUp: the platform has no ready host cluster for
	// this provider and region yet.
	RegionUnavailableNotSetUp = "not_set_up"

	RegionProviderAWS   = "aws"
	RegionProviderGCP   = "gcp"
	RegionProviderAzure = "azure"

	defaultPreferredRegion = "eu-west-2"
)

// Providers is the fixed order the UI shows clouds in.
var Providers = []Provider{
	{ID: RegionProviderAWS, Label: "AWS"},
	{ID: RegionProviderGCP, Label: "Google Cloud"},
	{ID: RegionProviderAzure, Label: "Azure"},
}

// RegionCatalog names each provider's regions in the cloud's own codes.
// Listing a region here does not make it available: a ready host cluster
// for that provider and region does. A host in a region missing from this
// list is still offered, by its code.
var RegionCatalog = []Region{
	{Provider: RegionProviderAWS, Code: "eu-west-2", Name: "London", Location: "United Kingdom"},
	{Provider: RegionProviderAWS, Code: "eu-west-1", Name: "Dublin", Location: "Ireland"},
	{Provider: RegionProviderAWS, Code: "eu-central-1", Name: "Frankfurt", Location: "Germany"},
	{Provider: RegionProviderAWS, Code: "eu-north-1", Name: "Stockholm", Location: "Sweden"},
	{Provider: RegionProviderAWS, Code: "us-east-1", Name: "N. Virginia", Location: "United States"},
	{Provider: RegionProviderAWS, Code: "us-west-2", Name: "Oregon", Location: "United States"},
	{Provider: RegionProviderAWS, Code: "af-south-1", Name: "Cape Town", Location: "South Africa"},
	{Provider: RegionProviderAWS, Code: "ap-southeast-1", Name: "Singapore", Location: "Singapore"},

	{Provider: RegionProviderGCP, Code: "europe-west2", Name: "London", Location: "United Kingdom"},
	{Provider: RegionProviderGCP, Code: "europe-west1", Name: "St. Ghislain", Location: "Belgium"},
	{Provider: RegionProviderGCP, Code: "europe-west3", Name: "Frankfurt", Location: "Germany"},
	{Provider: RegionProviderGCP, Code: "us-central1", Name: "Iowa", Location: "United States"},
	{Provider: RegionProviderGCP, Code: "us-east1", Name: "South Carolina", Location: "United States"},
	{Provider: RegionProviderGCP, Code: "africa-south1", Name: "Johannesburg", Location: "South Africa"},
	{Provider: RegionProviderGCP, Code: "asia-southeast1", Name: "Singapore", Location: "Singapore"},

	{Provider: RegionProviderAzure, Code: "uksouth", Name: "London", Location: "United Kingdom"},
	{Provider: RegionProviderAzure, Code: "northeurope", Name: "Dublin", Location: "Ireland"},
	{Provider: RegionProviderAzure, Code: "westeurope", Name: "Amsterdam", Location: "Netherlands"},
	{Provider: RegionProviderAzure, Code: "germanywestcentral", Name: "Frankfurt", Location: "Germany"},
	{Provider: RegionProviderAzure, Code: "eastus", Name: "Virginia", Location: "United States"},
	{Provider: RegionProviderAzure, Code: "southafricanorth", Name: "Johannesburg", Location: "South Africa"},
	{Provider: RegionProviderAzure, Code: "southeastasia", Name: "Singapore", Location: "Singapore"},
}

// IsRegionHost reports whether a cluster can host tenants' environments
// for its provider and region: a ready platform cluster that is the TKS
// host. Tenant-owned workload clusters and clusters that only receive a
// platform install are never offered as regions.
func IsRegionHost(c *Cluster) bool {
	if c == nil || c.Status != ClusterStatusReady || c.TenantID != "" {
		return false
	}
	if c.Purpose != "" && c.Purpose != ClusterPurposePlatform {
		return false
	}
	return c.IsTKS || c.IsHost
}

// hostKey is the provider and region a host cluster serves. A cluster
// without a provider is the self-registered host, which runs on AWS; one
// without a region uses fallbackRegion (HOST_CLUSTER_REGION).
func hostKey(c *Cluster, fallbackRegion string) (provider, code string) {
	provider = c.Provider
	if provider == "" || provider == "unknown" {
		provider = RegionProviderAWS
	}
	code = c.Region
	if code == "" {
		code = fallbackRegion
	}
	return provider, code
}

// ResolveRegions marks each catalogue region available when a region host
// cluster (IsRegionHost) serves its provider and region, for any provider.
// provider filters the result when non-empty.
func ResolveRegions(clusters []*Cluster, fallbackRegion, provider string) []Region {
	ready := map[string]bool{}
	for _, c := range clusters {
		if !IsRegionHost(c) {
			continue
		}
		p, code := hostKey(c, fallbackRegion)
		if code != "" {
			ready[p+"/"+code] = true
		}
	}

	out := make([]Region, 0, len(RegionCatalog))
	seen := map[string]bool{}
	for _, r := range RegionCatalog {
		key := r.Provider + "/" + r.Code
		seen[key] = true
		if ready[key] {
			r.Available = true
		} else {
			r.UnavailableReason = RegionUnavailableNotSetUp
		}
		out = append(out, r)
	}
	extra := make([]string, 0)
	for key := range ready {
		if !seen[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	for _, key := range extra {
		p, code := splitKey(key)
		out = append(out, Region{Provider: p, Code: code, Name: code, Available: true})
	}

	if provider == "" {
		return out
	}
	filtered := out[:0]
	for _, r := range out {
		if r.Provider == provider {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

func splitKey(key string) (provider, code string) {
	for i := 0; i < len(key); i++ {
		if key[i] == '/' {
			return key[:i], key[i+1:]
		}
	}
	return "", key
}

// SummarizeProviders counts the available regions of each provider, in
// the Providers order. A provider seen only on a host cluster (not in
// Providers) is appended by its id.
func SummarizeProviders(regions []Region) []Provider {
	counts := map[string]int{}
	for _, r := range regions {
		if _, ok := counts[r.Provider]; !ok {
			counts[r.Provider] = 0
		}
		if r.Available {
			counts[r.Provider]++
		}
	}
	out := make([]Provider, 0, len(Providers))
	known := map[string]bool{}
	for _, p := range Providers {
		known[p.ID] = true
		p.AvailableRegions = counts[p.ID]
		out = append(out, p)
	}
	other := make([]string, 0)
	for id := range counts {
		if !known[id] {
			other = append(other, id)
		}
	}
	sort.Strings(other)
	for _, id := range other {
		out = append(out, Provider{ID: id, Label: id, AvailableRegions: counts[id]})
	}
	return out
}

// PreferredRegion is the region the UI preselects: AWS London when it is
// available, otherwise the first available region, otherwise nothing.
func PreferredRegion(regions []Region) (provider, code string) {
	for _, r := range regions {
		if r.Available && r.Provider == RegionProviderAWS && r.Code == defaultPreferredRegion {
			return r.Provider, r.Code
		}
	}
	for _, r := range regions {
		if r.Available {
			return r.Provider, r.Code
		}
	}
	return "", ""
}
