package cache

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

var (
	ErrKeyNotFound = errors.New("key not found")
	ErrInvalidType = errors.New("invalid type for deserialization")
)

type cacheItem struct {
	value      interface{}
	expiration time.Time
}

// MemoryCache is a simple in-memory cache implementation
type MemoryCache struct {
	mu    sync.RWMutex
	items map[string]*cacheItem
}

// NewMemoryCache creates a new in-memory cache instance
func NewMemoryCache() ports.CacheService {
	cache := &MemoryCache{
		items: make(map[string]*cacheItem),
	}

	// Start cleanup goroutine
	go cache.cleanup()

	return cache
}

// Set stores a value in the cache with a TTL in seconds
func (cache *MemoryCache) Set(ctx context.Context, key string, value interface{}, ttl int) error {
	cache.mu.Lock()
	defer cache.mu.Unlock()

	var expiration time.Time
	if ttl > 0 {
		expiration = time.Now().Add(time.Duration(ttl) * time.Second)
	}

	cache.items[key] = &cacheItem{
		value:      value,
		expiration: expiration,
	}

	return nil
}

// Get retrieves a value from the cache
func (cache *MemoryCache) Get(ctx context.Context, key string, dest interface{}) error {
	cache.mu.RLock()
	item, exists := cache.items[key]
	cache.mu.RUnlock()

	if !exists {
		return ErrKeyNotFound
	}

	// Check expiration
	if !item.expiration.IsZero() && time.Now().After(item.expiration) {
		_ = cache.Delete(ctx, key)
		return ErrKeyNotFound
	}

	// Try to convert the value to the destination type
	// This is a simple implementation - for production you might want to use encoding/gob
	data, err := json.Marshal(item.value)
	if err != nil {
		return err
	}

	return json.Unmarshal(data, dest)
}

// Delete removes a key from the cache
func (cache *MemoryCache) Delete(ctx context.Context, key string) error {
	cache.mu.Lock()
	defer cache.mu.Unlock()

	delete(cache.items, key)
	return nil
}

// Exists checks if a key exists in the cache
func (cache *MemoryCache) Exists(ctx context.Context, key string) (bool, error) {
	cache.mu.RLock()
	item, exists := cache.items[key]
	cache.mu.RUnlock()

	if !exists {
		return false, nil
	}

	// Check expiration
	if !item.expiration.IsZero() && time.Now().After(item.expiration) {
		_ = cache.Delete(ctx, key)
		return false, nil
	}

	return true, nil
}

// IncrementWithExpiry atomically increments key (creating it with ttl if
// absent) and returns the new count. ttl is only applied when the key is
// first created, matching Redis's INCR+EXPIRE-if-new behavior.
func (cache *MemoryCache) IncrementWithExpiry(ctx context.Context, key string, ttl int) (int64, error) {
	cache.mu.Lock()
	defer cache.mu.Unlock()

	item, exists := cache.items[key]
	if exists && !item.expiration.IsZero() && time.Now().After(item.expiration) {
		exists = false
	}

	if !exists {
		var expiration time.Time
		if ttl > 0 {
			expiration = time.Now().Add(time.Duration(ttl) * time.Second)
		}
		cache.items[key] = &cacheItem{value: int64(1), expiration: expiration}
		return 1, nil
	}

	count, ok := item.value.(int64)
	if !ok {
		count = 0
	}
	count++
	item.value = count
	return count, nil
}

// cleanup periodically removes expired items
func (cache *MemoryCache) cleanup() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		cache.mu.Lock()
		for key, item := range cache.items {
			if !item.expiration.IsZero() && time.Now().After(item.expiration) {
				delete(cache.items, key)
			}
		}
		cache.mu.Unlock()
	}
}
