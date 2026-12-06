package app

import (
	"time"

	"github.com/google/uuid"
)

// AppUser is the join table for apps and users.
type AppUser struct {
	AppID     uuid.UUID `bun:"app_id,pk,type:uuid" json:"app_id"`
	UserID    uuid.UUID `bun:"user_id,pk,type:uuid" json:"user_id"`
	CreatedAt time.Time `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
}

func (*AppUser) TableName() string {
	return "app_users"
}
