package app

import (
	"time"

	"github.com/google/uuid"
)

type App struct {
	ID        uuid.UUID  `bun:"id,pk,type:uuid,default:gen_random_uuid()" json:"app_id"`
	SpaceID   uuid.UUID  `bun:"space_id,notnull,type:uuid" json:"space_id"`
	AppName   string     `bun:"app_name,notnull" json:"app_name"`
	AppDesc   string     `bun:"app_desc" json:"app_desc"`
	APIKey    string     `bun:"api_key,notnull" json:"api_key"`
	CreatedAt time.Time  `bun:"created_at,nullzero,notnull,default:current_timestamp" json:"created_at"`
	UpdatedAt time.Time  `bun:"updated_at,nullzero,notnull,default:current_timestamp" json:"updated_at"`
	DeletedAt *time.Time `bun:"deleted_at,soft_delete" json:"deleted_at,omitempty"`
}

func (*App) TableName() string {
	return "apps"
}
