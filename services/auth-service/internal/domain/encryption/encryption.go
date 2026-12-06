package encryption

import (
	"time"

	"github.com/google/uuid"
)

type EncryptionKey struct {
	ID        uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()"`
	Name      string     `bun:"name,notnull,unique"`
	KeyHash   string     `bun:"key_hash,notnull"`
	Algorithm string     `bun:"algorithm,notnull"` // AES256, RSA2048, etc
	Purpose   string     `bun:"purpose"`
	IsActive  bool       `bun:"is_active,default:true"`
	RotatedAt *time.Time `bun:"rotated_at"`
	ExpiresAt *time.Time `bun:"expires_at"`
	CreatedAt time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp"`
}

func (*EncryptionKey) TableName() string {
	return "encryption_keys"
}
