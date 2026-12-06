package session

import (
	"time"

	"github.com/google/uuid"
)

type Session struct {
	ID           uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()"`
	UserID       uuid.UUID  `bun:"user_id,type:uuid,notnull"`
	Token        string     `bun:"token,notnull,unique"`
	RefreshToken string     `bun:"refresh_token,notnull,unique"`
	IPAddress    string     `bun:"ip_address"`
	UserAgent    string     `bun:"user_agent"`
	ExpiresAt    time.Time  `bun:"expires_at,notnull"`
	CreatedAt    time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp"`
	RevokedAt    *time.Time `bun:"revoked_at"`
}

func (*Session) TableName() string {
	return "sessions"
}

func (sessionEntity *Session) IsExpired() bool {
	return time.Now().After(sessionEntity.ExpiresAt)
}

func (sessionEntity *Session) IsRevoked() bool {
	return sessionEntity.RevokedAt != nil
}
