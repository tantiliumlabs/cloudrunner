package postgres

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/lib/pq"
	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// PostgreSQL Error Codes
// See: https://www.postgresql.org/docs/current/errcodes-appendix.html
const (
	PQCodeUniqueViolation           = "23505"
	PQCodeForeignKeyViolation       = "23503"
	PQCodeCheckViolation            = "23514"
	PQCodeNotNullViolation          = "23502"
	PQCodeInvalidTextRepresentation = "22P02"
)

// isUniqueViolation checks if error is a unique constraint violation
// Returns true for PostgreSQL error code 23505
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}

	// Check for PostgreSQL unique violation using lib/pq
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == PQCodeUniqueViolation
	}

	// Fallback to string checking for compatibility with other drivers
	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "duplicate key") ||
		strings.Contains(errStr, "unique constraint") ||
		strings.Contains(errStr, "violates unique") ||
		strings.Contains(errStr, "unique_violation")
}

// isForeignKeyViolation checks if error is a foreign key violation
// Returns true for PostgreSQL error code 23503
func isForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}

	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == PQCodeForeignKeyViolation
	}

	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "foreign key constraint") ||
		strings.Contains(errStr, "violates foreign key") ||
		strings.Contains(errStr, "foreign_key_violation")
}

// isNotFound checks if error is a not found error
// Returns true for sql.ErrNoRows
//
//nolint:unused // reserved for future use in mapDBError / error mapping
func isNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// isCheckViolation checks if error is a check constraint violation
// Returns true for PostgreSQL error code 23514
//
//nolint:unused // reserved for future use in error mapping
func isCheckViolation(err error) bool {
	if err == nil {
		return false
	}

	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == PQCodeCheckViolation
	}

	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "check constraint") ||
		strings.Contains(errStr, "check_violation")
}

// isNotNullViolation checks if error is a not null constraint violation
// Returns true for PostgreSQL error code 23502
func isNotNullViolation(err error) bool {
	if err == nil {
		return false
	}

	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == PQCodeNotNullViolation
	}

	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "not null") ||
		strings.Contains(errStr, "null value") ||
		strings.Contains(errStr, "not_null_violation")
}

// isInvalidTextRepresentation checks if error is an invalid text representation
// Returns true for PostgreSQL error code 22P02 (e.g., invalid UUID format)
//
//nolint:unused // reserved for future use in mapDBError
func isInvalidTextRepresentation(err error) bool {
	if err == nil {
		return false
	}

	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == PQCodeInvalidTextRepresentation
	}

	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "invalid input syntax") ||
		strings.Contains(errStr, "invalid text representation")
}

// mapDBError maps database errors to domain errors
// This provides a centralized way to convert DB errors to domain errors
//
//nolint:unused // reserved for future use in repositories
func mapDBError(err error, resource string) error {
	if err == nil {
		return nil
	}

	// Check for specific error types
	if isNotFound(err) {
		switch resource {
		case "user":
			return ports.ErrUserNotFound
		case "session":
			return ports.ErrSessionNotFound
		case "apikey":
			return ports.ErrAPIKeyNotFound
		case "role":
			return ports.ErrRoleNotFound
		case "otp":
			return ports.ErrOTPNotFound
		default:
			return ports.ErrNotFound
		}
	}

	if isUniqueViolation(err) {
		return ports.ErrAlreadyExists
	}

	if isForeignKeyViolation(err) {
		return errors.New("invalid reference: " + resource)
	}

	if isNotNullViolation(err) {
		return errors.New("required field missing for " + resource)
	}

	if isInvalidTextRepresentation(err) {
		return errors.New("invalid format for " + resource)
	}

	// Return original error if not mapped
	return err
}

// getConstraintName extracts the constraint name from a PostgreSQL error
// Useful for providing more specific error messages
//
//nolint:unused // reserved for future use in error messages
func getConstraintName(err error) string {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Constraint
	}
	return ""
}

// getColumnName extracts the column name from a PostgreSQL error
// Useful for validation error messages
//
//nolint:unused // reserved for future use in error messages
func getColumnName(err error) string {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Column
	}
	return ""
}

// getTableName extracts the table name from a PostgreSQL error
//
//nolint:unused // reserved for future use in error messages
func getTableName(err error) string {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Table
	}
	return ""
}

// Example usage in repositories:
/*
func (repository *UserRepository) Create(ctx context.Context, userEntity *user.User) error {
	_, err := repository.db.NewInsert().Model(userEntity).Exec(ctx)
    if err != nil {
        // Option 1: Use specific check
        if isUniqueViolation(err) {
            return ports.ErrAlreadyExists
        }

        // Option 2: Use mapper
        return mapDBError(err, "user")

        // Option 3: Get detailed info
        if isUniqueViolation(err) {
            constraint := getConstraintName(err)
            if constraint == "users_email_key" {
                return errors.New("email already exists")
            }
        }
    }
    return nil
}
*/

// ErrorDetails provides detailed information about a database error
type ErrorDetails struct {
	Code         string
	Message      string
	Constraint   string
	Column       string
	Table        string
	IsUnique     bool
	IsForeignKey bool
	IsNotNull    bool
}

// GetErrorDetails extracts detailed information from a database error
func GetErrorDetails(err error) *ErrorDetails {
	if err == nil {
		return nil
	}

	details := &ErrorDetails{
		Message: err.Error(),
	}

	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		details.Code = string(pqErr.Code)
		details.Message = pqErr.Message
		details.Constraint = pqErr.Constraint
		details.Column = pqErr.Column
		details.Table = pqErr.Table
	}

	details.IsUnique = isUniqueViolation(err)
	details.IsForeignKey = isForeignKeyViolation(err)
	details.IsNotNull = isNotNullViolation(err)

	return details
}
