// Package aicredential holds the AI-provider (Anthropic today) credential
// configuration model: either the single platform-scope row every service
// falls back to, or one row per tenant that opted to bring their own key.
// See auth-service/internal/application/aicredential for the resolution
// policy and migrations/026_create_ai_credentials.sql for the schema
// rationale.
package aicredential

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

const (
	ScopePlatform = "platform"
	ScopeTenant   = "tenant"

	ProviderAnthropic = "anthropic"
)

// Credential holds one AI-provider key configuration row. EncryptedKey is
// never serialized (json:"-") -- a handler that needs to expose whether a
// credential is configured must build its own response DTO from KeyLast4,
// never marshal this struct directly. The plaintext key only ever exists
// in memory for the duration of a Resolve call or a Set/Rotate write.
type Credential struct {
	bun.BaseModel       `bun:"table:ai_credentials,alias:ai_credential"`
	ID                  uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	Scope               string     `bun:"scope,notnull" json:"scope"`
	TenantID            *uuid.UUID `bun:"tenant_id,type:uuid" json:"tenant_id,omitempty"`
	Provider            string     `bun:"provider,notnull" json:"provider"`
	EncryptedKey        []byte     `bun:"encrypted_key,notnull" json:"-"`
	KeyLast4            string     `bun:"key_last4,notnull" json:"key_last4"`
	SharingEnabled      bool       `bun:"sharing_enabled,notnull" json:"sharing_enabled"`
	QuotaRequestsPerDay *int       `bun:"quota_requests_per_day" json:"quota_requests_per_day,omitempty"`
	QuotaTokensPerMonth *int64     `bun:"quota_tokens_per_month" json:"quota_tokens_per_month,omitempty"`
	CreatedAt           time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt           time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
}

// UsageEvent records token usage for one AI call served by the platform's
// shared (host) key -- never written for a call served by a tenant's own
// key, since that usage isn't the platform's business to meter.
type UsageEvent struct {
	bun.BaseModel `bun:"table:ai_usage_events,alias:ai_usage_event"`
	ID            uuid.UUID `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID      uuid.UUID `bun:"tenant_id,type:uuid,notnull" json:"tenant_id"`
	Provider      string    `bun:"provider,notnull" json:"provider"`
	InputTokens   int       `bun:"input_tokens,notnull,default:0" json:"input_tokens"`
	OutputTokens  int       `bun:"output_tokens,notnull,default:0" json:"output_tokens"`
	CreatedAt     time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
}

// KeyLast4 returns the last 4 characters of a plaintext key for display,
// or "" if the key is shorter than that (defensive -- real Anthropic keys
// are always much longer).
func KeyLast4(plaintext string) string {
	if len(plaintext) < 4 {
		return ""
	}
	return plaintext[len(plaintext)-4:]
}
