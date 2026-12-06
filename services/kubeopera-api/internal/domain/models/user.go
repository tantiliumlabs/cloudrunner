package models

import "time"

type User struct {
	ID        string
	Email     string
	Password  string
	Name      string
	Role      UserRole
	CreatedAt time.Time
	UpdatedAt time.Time
}

type UserRole string

const (
	RoleAdmin     UserRole = "admin"
	RoleDeveloper UserRole = "developer"
	RoleViewer    UserRole = "viewer"
)
