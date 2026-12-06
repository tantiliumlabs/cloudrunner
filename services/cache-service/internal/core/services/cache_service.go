package services

import (
	"context"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/core/ports"
)

type CacheService struct {
	repository ports.CacheRepository
}

func NewCacheService(repository ports.CacheRepository) *CacheService {
	return &CacheService{repository: repository}
}

func (service *CacheService) Get(ctx context.Context, key string) (string, bool, error) {
	return service.repository.Get(ctx, key)
}

func (service *CacheService) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	return service.repository.Set(ctx, key, value, ttl)
}

func (service *CacheService) Delete(ctx context.Context, key string) error {
	return service.repository.Delete(ctx, key)
}

func (service *CacheService) Exists(ctx context.Context, key string) (bool, error) {
	return service.repository.Exists(ctx, key)
}

func (service *CacheService) IncrementWithExpiry(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	return service.repository.IncrementWithExpiry(ctx, key, ttl)
}
