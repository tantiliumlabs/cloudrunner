package models

import "testing"

func TestAppHost(t *testing.T) {
	app := &App{Name: "mpayer", Cluster: "Acme Prod"}
	if got := app.Host(); got != "mpayer-acme-prod.apps.example.com" {
		t.Fatalf("default host %q", got)
	}
	app.Configuration.Domain = "pay.acme.example"
	if got := app.Host(); got != "pay.acme.example" {
		t.Fatalf("custom domain %q", got)
	}
	if got := DefaultAppDomain(&App{Name: "--", Cluster: ""}); got != "app-cs.apps.example.com" {
		t.Fatalf("fallbacks %q", got)
	}
}

func TestSetAppsDomainSuffix(t *testing.T) {
	t.Cleanup(func() { AppsDomainSuffix = DefaultAppsDomainSuffix })

	SetAppsDomainSuffix("")
	if AppsDomainSuffix != DefaultAppsDomainSuffix {
		t.Fatalf("blank must keep the default, got %q", AppsDomainSuffix)
	}
	SetAppsDomainSuffix(" .Apps.Example.Org. ")
	if AppsDomainSuffix != "apps.example.org" {
		t.Fatalf("got %q, want apps.example.org", AppsDomainSuffix)
	}
	if got := DefaultAppDomain(&App{Name: "shop", Cluster: "Acme"}); got != "shop-acme.apps.example.org" {
		t.Fatalf("default domain = %q", got)
	}
}
