package cache

import (
	"context"
	"fmt"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// NullCache is a no-op cache implementation (useful for testing or when cache is disabled)
type NullCache struct{}

func NewNullCache() ports.CacheService {
	return &NullCache{}
}

func (cache *NullCache) Set(ctx context.Context, key string, value interface{}, ttl int) error {
	return nil
}

func (cache *NullCache) Get(ctx context.Context, key string, dest interface{}) error {
	return fmt.Errorf("cache miss: null cache")
}

func (cache *NullCache) Delete(ctx context.Context, key string) error {
	return nil
}

func (cache *NullCache) Exists(ctx context.Context, key string) (bool, error) {
	return false, nil
}

func (cache *NullCache) IncrementWithExpiry(ctx context.Context, key string, ttl int) (int64, error) {
	return 1, nil
}
