package apikey

import (
	"time"

	"github.com/google/uuid"
)

type APIKey struct {
	ID         uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()"`
	UserID     uuid.UUID  `bun:"user_id,type:uuid,notnull"`
	Name       string     `bun:"name,notnull"`
	KeyHash    string     `bun:"key_hash,notnull,unique"`
	Prefix     string     `bun:"prefix,notnull,unique"`
	Scopes     []string   `bun:"scopes,array"`
	ExpiresAt  *time.Time `bun:"expires_at,notnull"`
	LastUsedAt *time.Time `bun:"last_used_at"`
	CreatedAt  time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp"`
	RevokedAt  *time.Time `bun:"revoked_at"`
}

func (*APIKey) TableName() string {
	return "api_keys"
}

func (apiKeyEntity *APIKey) IsExpired() bool {
	if apiKeyEntity.ExpiresAt == nil {
		return false
	}
	return time.Now().After(*apiKeyEntity.ExpiresAt)
}

func (apiKeyEntity *APIKey) IsRevoked() bool {
	return apiKeyEntity.RevokedAt != nil
}
