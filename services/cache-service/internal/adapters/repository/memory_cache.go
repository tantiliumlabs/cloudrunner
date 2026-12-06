package repository

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/core/domain"
)

type InMemoryCacheRepository struct {
	items map[string]domain.CacheItem
	lock  sync.RWMutex
}

func NewInMemoryCacheRepository() *InMemoryCacheRepository {
	repository := &InMemoryCacheRepository{
		items: make(map[string]domain.CacheItem),
	}
	go repository.cleanupExpiredItems()
	return repository
}

func (repository *InMemoryCacheRepository) Get(ctx context.Context, key string) (string, bool, error) {
	repository.lock.RLock()
	item, exists := repository.items[key]
	repository.lock.RUnlock()

	if !exists {
		return "", false, nil
	}

	if !item.ExpiresAt.IsZero() && time.Now().After(item.ExpiresAt) {
		_ = repository.Delete(ctx, key)
		return "", false, nil
	}

	return item.Value, true, nil
}

func (repository *InMemoryCacheRepository) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	repository.lock.Lock()
	defer repository.lock.Unlock()

	cacheItem := domain.CacheItem{Value: value}
	if ttl > 0 {
		cacheItem.ExpiresAt = time.Now().Add(ttl)
	}

	repository.items[key] = cacheItem
	return nil
}

func (repository *InMemoryCacheRepository) Delete(ctx context.Context, key string) error {
	repository.lock.Lock()
	defer repository.lock.Unlock()

	delete(repository.items, key)
	return nil
}

func (repository *InMemoryCacheRepository) Exists(ctx context.Context, key string) (bool, error) {
	repository.lock.RLock()
	item, exists := repository.items[key]
	repository.lock.RUnlock()

	if !exists {
		return false, nil
	}

	if !item.ExpiresAt.IsZero() && time.Now().After(item.ExpiresAt) {
		_ = repository.Delete(ctx, key)
		return false, nil
	}

	return true, nil
}

// IncrementWithExpiry matches RedisCacheRepository's sliding-window
// semantics: the TTL is (re-)set on every call, not just on creation.
func (repository *InMemoryCacheRepository) IncrementWithExpiry(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	repository.lock.Lock()
	defer repository.lock.Unlock()

	item, exists := repository.items[key]
	if exists && !item.ExpiresAt.IsZero() && time.Now().After(item.ExpiresAt) {
		exists = false
	}

	var count int64
	if exists {
		count, _ = strconv.ParseInt(item.Value, 10, 64)
	}
	count++

	newItem := domain.CacheItem{Value: strconv.FormatInt(count, 10)}
	if ttl > 0 {
		newItem.ExpiresAt = time.Now().Add(ttl)
	}
	repository.items[key] = newItem

	return count, nil
}

func (repository *InMemoryCacheRepository) Close() error {
	repository.lock.Lock()
	defer repository.lock.Unlock()

	repository.items = make(map[string]domain.CacheItem)
	return nil
}

func (repository *InMemoryCacheRepository) cleanupExpiredItems() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		now := time.Now()
		repository.lock.Lock()
		for key, item := range repository.items {
			if !item.ExpiresAt.IsZero() && now.After(item.ExpiresAt) {
				delete(repository.items, key)
			}
		}
		repository.lock.Unlock()
	}
}
