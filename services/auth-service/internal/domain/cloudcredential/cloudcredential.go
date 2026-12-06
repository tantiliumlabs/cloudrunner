// Package cloudcredential holds the cloud-provider credential model used by
// cluster-provisioner to run Terraform against a real cloud account (Phase
// 15, Tier 2). Platform credentials are super_admin-only (host cluster
// provisioning). Tenant credentials (migration 033) are cross-account IAM
// roles, one per tenant account, used to connect or provision the tenant's
// own EKS for workload placement; they carry a server-generated external ID.
// See migrations/027_create_cloud_credentials.sql for the schema rationale.
package cloudcredential

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

const (
	ScopePlatform = "platform"
	ScopeTenant   = "tenant"

	CredentialTypeAccessKey  = "access_key"
	CredentialTypeAssumeRole = "assume_role"
)

// Credential holds one cloud-provider credential row. EncryptedPayload is
// never serialized (json:"-") -- a handler that needs to expose whether a
// credential is configured must build its own response DTO from KeyLast4,
// never marshal this struct directly. The plaintext payload only ever
// exists in memory for the duration of a Resolve call or a Set/Rotate
// write.
type Credential struct {
	bun.BaseModel    `bun:"table:cloud_credentials,alias:cloud_credential"`
	ID               uuid.UUID `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	Scope            string    `bun:"scope,notnull" json:"scope"`
	Provider         string    `bun:"provider,notnull" json:"provider"`
	CredentialType   string    `bun:"credential_type,notnull" json:"credential_type"`
	EncryptedPayload []byte    `bun:"encrypted_payload,notnull" json:"-"`
	KeyLast4         string    `bun:"key_last4,notnull" json:"key_last4"`
	Label            string    `bun:"label,notnull" json:"label"`
	CreatedAt        time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt        time.Time `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`

	// TenantID and ExternalID are set only for ScopeTenant (assume_role).
	TenantID   *uuid.UUID `bun:"tenant_id,type:uuid" json:"tenant_id,omitempty"`
	ExternalID string     `bun:"external_id,notnull" json:"external_id,omitempty"`
}

// KeyLast4 returns the last 4 characters of a plaintext secret for
// display, or "" if it's shorter than that (defensive -- real cloud
// credentials are always much longer).
func KeyLast4(plaintext string) string {
	if len(plaintext) < 4 {
		return ""
	}
	return plaintext[len(plaintext)-4:]
}
