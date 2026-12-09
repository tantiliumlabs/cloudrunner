// Package tenancy holds the rules that keep one tenant's traces away from
// another's. Ingest stamps every span with its tenant and puts the tenant in
// front of every service name; queries for a tenant only ever ask Jaeger for
// that tenant's services and keep only spans stamped with it.
package tenancy

import "strings"

// Attribute is the span and resource attribute that names a span's tenant.
// tracing-gateway sets it on ingest and overwrites whatever the sender put
// there.
const Attribute = "tantilium.tenant_id"

// Scope is whose traces a caller may see.
type Scope struct {
	// TenantID limits the caller to one tenant. Empty means every trace in
	// Jaeger, platform services included; only staff get that.
	TenantID string
}

// All reports whether the scope covers every tenant.
func (s Scope) All() bool { return s.TenantID == "" }

// Qualify is the service name Jaeger stores for a tenant's service.
func Qualify(tenantID, service string) string {
	if service == "" {
		service = "unknown_service"
	}
	return tenantID + "/" + service
}

// Unqualify returns the tenant's own name for a stored service name, and
// whether the name belongs to tenantID at all.
func Unqualify(tenantID, stored string) (string, bool) {
	prefix := tenantID + "/"
	if tenantID == "" || !strings.HasPrefix(stored, prefix) {
		return "", false
	}
	return strings.TrimPrefix(stored, prefix), true
}

// StoredName maps the name a caller asks for to the name in Jaeger.
func (s Scope) StoredName(service string) string {
	if s.All() || service == "" {
		return service
	}
	return Qualify(s.TenantID, service)
}

// VisibleName maps a stored name to what the caller sees, and whether they
// may see it.
func (s Scope) VisibleName(stored string) (string, bool) {
	if s.All() {
		return stored, true
	}
	return Unqualify(s.TenantID, stored)
}
