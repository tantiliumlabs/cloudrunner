package oauth

import (
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type OAuthProvider string

const (
	ProviderGoogle   OAuthProvider = "google"
	ProviderGithub   OAuthProvider = "github"
	ProviderKeycloak OAuthProvider = "keycloak"
)

type OAuthConnection struct {
	bun.BaseModel `bun:"table:oauth_connections,alias:oc"`
	ID            uuid.UUID     `bun:"id,pk,type:uuid,default:gen_random_uuid()"`
	UserID        uuid.UUID     `bun:"user_id,type:uuid,notnull"`
	Provider      OAuthProvider `bun:"provider,notnull"`
	ProviderID    string        `bun:"provider_id,notnull"`
	AccessToken   string        `bun:"access_token"`
	RefreshToken  string        `bun:"refresh_token"`
	ExpiresAt     *time.Time    `bun:"expires_at"`
	CreatedAt     time.Time     `bun:"created_at,nullzero,notnull,default:current_timestamp"`
	UpdatedAt     time.Time     `bun:"updated_at,nullzero,notnull,default:current_timestamp"`
}
