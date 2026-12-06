package postgres

import (
	"database/sql"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

// Config holds database configuration
type Config struct {
	DSN             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime int // in minutes
}

// NewDB creates a new database connection
func NewDB(config Config) (*bun.DB, error) {
	// Create connector with DSN
	connector := pgdriver.NewConnector(
		pgdriver.WithDSN(config.DSN),
		// pgdriver.WithApplicationName("auth-service"),
	)

	// Create SQL DB
	sqldb := sql.OpenDB(connector)

	// Configure connection pool
	if config.MaxOpenConns > 0 {
		sqldb.SetMaxOpenConns(config.MaxOpenConns)
	}
	if config.MaxIdleConns > 0 {
		sqldb.SetMaxIdleConns(config.MaxIdleConns)
	}

	// Create Bun DB
	db := bun.NewDB(sqldb, pgdialect.New())

	// Test connection
	if err := db.Ping(); err != nil {
		return nil, err
	}

	return db, nil
}

// RegisterModels registers all models with Bun for reflection
func RegisterModels(db *bun.DB) {
	// Register all domain models
	// This is useful for migrations and queries
	db.RegisterModel(
		(*UserRole)(nil),
	)
}

// UserRole is the join table for users and roles
type UserRole struct {
	UserID uuid.UUID `bun:"user_id,pk,type:uuid"`
	RoleID uuid.UUID `bun:"role_id,pk,type:uuid"`
}

func (*UserRole) TableName() string {
	return "user_roles"
}
