package domain

import "strings"

// Scope is who a request acts for, as asserted by kubeopera-api (the only
// API-key holder) from the caller's JWT.
//
// Unlike cicd-gateway, there is no "empty tenant means every tenant" mode:
// cross-tenant visibility is an explicit Admin flag, and a non-admin scope
// without a tenant can't be built at all (NewScope returns ErrForbidden).
type Scope struct {
	TenantID string
	Admin    bool
	// Permissions are the "resource:action" grants of the caller's roles,
	// as the super admin set them in Settings -> Permissions (auth-service
	// puts them in the JWT's permissions claim).
	Permissions []string
	UserID      string
	Email       string

	// Grants are the (cluster, namespace) pairs outside its own data
	// namespace this tenant was given access to (workflow_access_grants).
	// Loaded per request by the services that need them.
	Grants []AccessGrant
}

// Permission resources and actions this service checks. Reading needs no
// permission (tenant membership is enough); every change needs one.
// auth-service seeds them for "Tenant Admin" (migration 029); a super
// admin can grant or revoke them per role in Settings -> Permissions.
const (
	ResourceWorkflows     = "workflows"
	ResourceDataPipelines = "data-pipelines"
	ResourceMLPipelines   = "ml-pipelines"
	// ResourceModels guards the model registry's state changes: promoting,
	// rolling back and archiving model versions, approving a waiting
	// deployment. auth-service migration 030 seeds them.
	ResourceModels = "models"

	ActionWrite   = "write"
	ActionDelete  = "delete"
	ActionExecute = "execute"
	ActionPromote = "promote"
)

func NewScope(tenantID string, admin bool, permissions []string, userID, email string) (Scope, error) {
	tenantID = strings.TrimSpace(tenantID)
	if !admin && tenantID == "" {
		return Scope{}, ErrForbidden
	}
	return Scope{TenantID: tenantID, Admin: admin, Permissions: permissions, UserID: userID, Email: email}, nil
}

// ActingFor is a super_admin's scope narrowed to one tenant: pipelines,
// secrets and models it creates belong to that tenant (its namespace, its
// quota), while the admin keeps every permission and the audit trail keeps
// the admin's identity. Anyone else's scope is returned unchanged -- a
// tenant can't act for another tenant.
func (s Scope) ActingFor(tenantID string) Scope {
	tenantID = strings.TrimSpace(tenantID)
	if !s.Admin || tenantID == "" {
		return s
	}
	s.TenantID = tenantID
	return s
}

// Can reports whether the scope holds resource:action. super_admins can do
// everything. Matching is case-insensitive.
func (s Scope) Can(resource, action string) bool {
	if s.Admin {
		return true
	}
	want := resource + ":" + action
	for _, p := range s.Permissions {
		if strings.EqualFold(strings.TrimSpace(p), want) {
			return true
		}
	}
	return false
}

// CanActOnRuns: retry, stop, terminate and submit workflow runs.
func (s Scope) CanActOnRuns() bool { return s.Can(ResourceWorkflows, ActionExecute) }

func (s Scope) WithGrants(g []AccessGrant) Scope {
	s.Grants = g
	return s
}

// Granted reports whether (clusterID, namespace) is in the scope's grants.
func (s Scope) Granted(clusterID, namespace string) bool {
	for _, g := range s.Grants {
		if g.ClusterID == clusterID && g.Namespace == namespace {
			return true
		}
	}
	return false
}

// Sees reports whether a run belongs to this scope: admins see everything,
// a tenant sees its own runs plus runs in namespaces granted to it.
func (s Scope) Sees(tenantID *string, clusterID, namespace string) bool {
	if s.Admin {
		return true
	}
	if tenantID != nil && *tenantID != "" && *tenantID == s.TenantID {
		return true
	}
	return s.Granted(clusterID, namespace)
}
