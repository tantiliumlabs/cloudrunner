package cache

import (
	"fmt"

	"github.com/google/uuid"
)

// Cache key builders for consistency
const (
	prefixUser      = "user"
	prefixSession   = "session"
	prefixAPIKey    = "apikey"
	prefixOTP       = "otp"
	prefixRateLimit = "ratelimit"
)

// UserKey generates a cache key for user data
func UserKey(userID uuid.UUID) string {
	return fmt.Sprintf("%s:%s", prefixUser, userID.String())
}

// UserEmailKey generates a cache key for user lookup by email
func UserEmailKey(email string) string {
	return fmt.Sprintf("%s:email:%s", prefixUser, email)
}

// SessionKey generates a cache key for session data
func SessionKey(token string) string {
	return fmt.Sprintf("%s:%s", prefixSession, token)
}

// APIKeyKey generates a cache key for API key validation
func APIKeyKey(keyHash string) string {
	return fmt.Sprintf("%s:%s", prefixAPIKey, keyHash)
}

// OTPKey generates a cache key for OTP validation
func OTPKey(userID uuid.UUID, code string) string {
	return fmt.Sprintf("%s:%s:%s", prefixOTP, userID.String(), code)
}

// RateLimitKey generates a cache key for rate limiting
func RateLimitKey(identifier string) string {
	return fmt.Sprintf("%s:%s", prefixRateLimit, identifier)
}
