package registry

import (
	"time"

	"github.com/google/uuid"
)

// RegistryCredential holds one tenant's push and pull Basic-auth
// credentials for KubeOpera's self-hosted OCI registry. Only sha256
// hashes are ever persisted -- the plaintext is generated once by
// application/registry.Service.ProvisionCredentials and handed directly
// into Kubernetes Secrets by the caller, never stored here in reusable
// form and never re-read back out. Explicit json:"-" on both hash fields
// per this codebase's own established lesson (see domain/user/user.go) --
// a handler that ever serializes this struct directly must not leak them.
type RegistryCredential struct {
	TenantID         uuid.UUID `bun:"tenant_id,pk,type:uuid" json:"tenant_id"`
	PushUsername     string    `bun:"push_username,notnull" json:"push_username"`
	PushPasswordHash string    `bun:"push_password_hash,notnull" json:"-"`
	PullUsername     string    `bun:"pull_username,notnull" json:"pull_username"`
	PullPasswordHash string    `bun:"pull_password_hash,notnull" json:"-"`
	CreatedAt        time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
}

func (*RegistryCredential) TableName() string {
	return "registry_credentials"
}

// RepoPrefix is the one repository-name prefix this tenant's credentials
// may ever be granted access to, e.g. "tenant-<id>" -- image paths look
// like "tenant-<id>/<appID>:<timestamp>".
func (c *RegistryCredential) RepoPrefix() string {
	return "tenant-" + c.TenantID.String()
}
