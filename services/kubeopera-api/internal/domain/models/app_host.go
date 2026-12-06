package models

import (
	"fmt"
	"strings"
)

// DefaultAppsDomainSuffix is a placeholder. Every installation sets its own
// zone through APPS_DOMAIN_SUFFIX.
const DefaultAppsDomainSuffix = "apps.example.com"

// AppsDomainSuffix is the platform zone default app addresses live under
// (covered by the cluster's wildcard certificate issuer and external-dns).
// Each environment sets it once at startup from APPS_DOMAIN_SUFFIX
// through SetAppsDomainSuffix.
var AppsDomainSuffix = DefaultAppsDomainSuffix

// SetAppsDomainSuffix replaces AppsDomainSuffix. Blank keeps the current
// value; a leading dot or trailing dot is dropped. Call it before serving.
func SetAppsDomainSuffix(suffix string) {
	suffix = strings.Trim(strings.ToLower(strings.TrimSpace(suffix)), ".")
	if suffix != "" {
		AppsDomainSuffix = suffix
	}
}

// Slug lowercases s, turns anything but letters and digits into hyphens,
// trims hyphens, and caps it at maxLen (fallback when nothing is left).
func Slug(s string, maxLen int, fallback string) string {
	lower := strings.ToLower(s)
	var b strings.Builder
	for _, r := range lower {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = fallback
	}
	if len(slug) > maxLen {
		slug = strings.Trim(slug[:maxLen], "-")
	}
	return slug
}

// DefaultAppDomain is <app>-<cloudspace-slug>.<AppsDomainSuffix>, the
// address an app gets without a custom domain (app.Cluster carries the
// CloudSpace's display name or ID).
func DefaultAppDomain(app *App) string {
	return fmt.Sprintf("%s-%s.%s", Slug(app.Name, 40, "app"), Slug(app.Cluster, 40, "cs"), AppsDomainSuffix)
}

// Host is the address the app's Ingress serves: its custom domain, or the
// default one.
func (a *App) Host() string {
	if a.Configuration.Domain != "" {
		return a.Configuration.Domain
	}
	return DefaultAppDomain(a)
}
