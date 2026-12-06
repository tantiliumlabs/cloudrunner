package ports

import (
	"context"
	"time"
)

// CacheRepository defines the port for cache operations.
// Implementations can be swapped (Redis, Memcached, in-memory, etc.).
type CacheRepository interface {
	Get(ctx context.Context, key string) (value string, found bool, err error)
	Set(ctx context.Context, key string, value string, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
	// IncrementWithExpiry atomically increments key and returns the new
	// count, (re-)setting ttl on every call — a sliding window, not a
	// fixed one: sustained activity keeps pushing the expiry out. For rate
	// limiting / counters.
	IncrementWithExpiry(ctx context.Context, key string, ttl time.Duration) (int64, error)
	Close() error
}
