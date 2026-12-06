package services_test

import (
	"context"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/adapters/repository"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/core/services"
)

func TestCacheService_SetThenGet_ReturnsValue(t *testing.T) {
	cacheRepository := repository.NewInMemoryCacheRepository()
	defer func() { _ = cacheRepository.Close() }()

	cacheService := services.NewCacheService(cacheRepository)
	requestContext := context.Background()

	if err := cacheService.Set(requestContext, "user:123", "payload", 0); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}

	value, found, err := cacheService.Get(requestContext, "user:123")
	if err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if !found {
		t.Fatalf("expected found=true")
	}
	if value != "payload" {
		t.Fatalf("expected value=payload, got %q", value)
	}
}

func TestCacheService_Exists_Delete(t *testing.T) {
	cacheRepository := repository.NewInMemoryCacheRepository()
	defer func() { _ = cacheRepository.Close() }()

	cacheService := services.NewCacheService(cacheRepository)
	requestContext := context.Background()

	exists, err := cacheService.Exists(requestContext, "missing")
	if err != nil {
		t.Fatalf("Exists returned error: %v", err)
	}
	if exists {
		t.Fatalf("expected exists=false for missing key")
	}

	if err := cacheService.Set(requestContext, "key", "value", 0); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}

	exists, err = cacheService.Exists(requestContext, "key")
	if err != nil {
		t.Fatalf("Exists returned error: %v", err)
	}
	if !exists {
		t.Fatalf("expected exists=true")
	}

	if err := cacheService.Delete(requestContext, "key"); err != nil {
		t.Fatalf("Delete returned error: %v", err)
	}

	exists, err = cacheService.Exists(requestContext, "key")
	if err != nil {
		t.Fatalf("Exists returned error: %v", err)
	}
	if exists {
		t.Fatalf("expected exists=false after delete")
	}
}

func TestCacheService_IncrementWithExpiry_CountsUp(t *testing.T) {
	cacheRepository := repository.NewInMemoryCacheRepository()
	defer func() { _ = cacheRepository.Close() }()

	cacheService := services.NewCacheService(cacheRepository)
	requestContext := context.Background()

	for expectedCount := int64(1); expectedCount <= 3; expectedCount++ {
		count, err := cacheService.IncrementWithExpiry(requestContext, "ratelimit:test", time.Minute)
		if err != nil {
			t.Fatalf("IncrementWithExpiry returned error: %v", err)
		}
		if count != expectedCount {
			t.Fatalf("expected count=%d, got %d", expectedCount, count)
		}
	}
}

func TestCacheService_IncrementWithExpiry_ExpiresAndResets(t *testing.T) {
	cacheRepository := repository.NewInMemoryCacheRepository()
	defer func() { _ = cacheRepository.Close() }()

	cacheService := services.NewCacheService(cacheRepository)
	requestContext := context.Background()

	count, err := cacheService.IncrementWithExpiry(requestContext, "ratelimit:expiring", 40*time.Millisecond)
	if err != nil {
		t.Fatalf("IncrementWithExpiry returned error: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected count=1, got %d", count)
	}

	time.Sleep(70 * time.Millisecond)

	count, err = cacheService.IncrementWithExpiry(requestContext, "ratelimit:expiring", time.Minute)
	if err != nil {
		t.Fatalf("IncrementWithExpiry returned error: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected count to reset to 1 after expiry, got %d", count)
	}
}

func TestCacheService_TTL_Expires(t *testing.T) {
	cacheRepository := repository.NewInMemoryCacheRepository()
	defer func() { _ = cacheRepository.Close() }()

	cacheService := services.NewCacheService(cacheRepository)
	requestContext := context.Background()

	if err := cacheService.Set(requestContext, "ttl:key", "value", 40*time.Millisecond); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}

	_, foundBefore, err := cacheService.Get(requestContext, "ttl:key")
	if err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if !foundBefore {
		t.Fatalf("expected found=true before ttl expiry")
	}

	time.Sleep(70 * time.Millisecond)

	_, foundAfter, err := cacheService.Get(requestContext, "ttl:key")
	if err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if foundAfter {
		t.Fatalf("expected found=false after ttl expiry")
	}
}
