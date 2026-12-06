package ports

import "context"

// NamespaceResolver says which host-cluster namespaces a tenant user owns:
// the namespaces of the Ready environments in their cloudspaces. It is
// asked with the user's own bearer token, so the owning services (auth-service
// for cloudspaces, kubeopera-api for environments) apply their own checks.
type NamespaceResolver interface {
	AllowedNamespaces(ctx context.Context, bearerToken string) ([]string, error)
}
