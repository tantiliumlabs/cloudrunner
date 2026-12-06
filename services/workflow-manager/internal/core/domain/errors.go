package domain

import "errors"

// Sentinel errors every service returns and the HTTP layer maps to status
// codes (handler.writeError).
var (
	ErrNotFound      = errors.New("not found")
	ErrForbidden     = errors.New("forbidden")
	ErrInvalid       = errors.New("invalid request")
	ErrConflict      = errors.New("conflict")
	ErrNotConfigured = errors.New("not configured")
	ErrUnavailable   = errors.New("upstream unavailable")
)
