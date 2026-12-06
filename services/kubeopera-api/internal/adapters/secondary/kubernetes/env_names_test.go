package kubernetes

import (
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

func TestIsPlatformDomainFollowsAppsDomainSuffix(t *testing.T) {
	t.Cleanup(func() { models.AppsDomainSuffix = models.DefaultAppsDomainSuffix })
	models.SetAppsDomainSuffix("apps.example.org")

	cases := map[string]bool{
		"shop-cs.apps.example.org": true,
		"apps.example.org":         true,
		"shop-cs.apps.example.com": false, // the default suffix no longer applies
		"evilapps.example.org":     false,
		"apps.example.org.evil.io": false,
	}
	for host, want := range cases {
		if got := IsPlatformDomain(host); got != want {
			t.Errorf("IsPlatformDomain(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestSetSelfHostedRegistryHost(t *testing.T) {
	t.Cleanup(func() { selfHostedRegistryHost = DefaultSelfHostedRegistryHost })

	SetSelfHostedRegistryHost("  ")
	if selfHostedRegistryHost != DefaultSelfHostedRegistryHost {
		t.Fatalf("blank must keep the default, got %q", selfHostedRegistryHost)
	}
	SetSelfHostedRegistryHost("registry.example.org:5000/")
	if selfHostedRegistryHost != "registry.example.org:5000" {
		t.Fatalf("got %q", selfHostedRegistryHost)
	}
}
