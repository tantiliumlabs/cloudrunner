// Package telemetrykey holds tenant-owned keys for sending telemetry (OTLP
// traces) to tracing-gateway. A key authenticates telemetry ingest only.
package telemetrykey

import (
	"time"

	"github.com/google/uuid"
)

// SignalTraces is the only signal keys carry today.
const SignalTraces = "traces"

// KeyPrefix starts every key, so secret scanners and people can tell what a
// leaked string is.
const KeyPrefix = "tti_"

// Key is one ingest key. KeyHash never leaves the service.
type Key struct {
	ID         uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"id"`
	TenantID   uuid.UUID  `bun:"tenant_id,type:uuid,notnull" json:"tenant_id"`
	Name       string     `bun:"name,notnull" json:"name"`
	Prefix     string     `bun:"prefix,notnull" json:"prefix"`
	KeyHash    string     `bun:"key_hash,notnull,unique" json:"-"`
	Signals    []string   `bun:"signals,array" json:"signals"`
	CreatedBy  *uuid.UUID `bun:"created_by,type:uuid" json:"created_by,omitempty"`
	CreatedAt  time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	LastUsedAt *time.Time `bun:"last_used_at" json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `bun:"revoked_at" json:"revoked_at,omitempty"`
}

func (*Key) TableName() string { return "telemetry_ingest_keys" }

// Active reports whether the key may still be used.
func (k *Key) Active() bool { return k.RevokedAt == nil }
