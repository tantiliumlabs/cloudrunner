package repository

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

type RedisCacheRepository struct {
	client *redis.Client
}

func NewRedisCacheRepository(address, password string, database int) (*RedisCacheRepository, error) {
	client := redis.NewClient(&redis.Options{
		Addr:     address,
		Password: password,
		DB:       database,
	})

	startupContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Ping(startupContext).Err(); err != nil {
		_ = client.Close()
		return nil, err
	}

	return &RedisCacheRepository{client: client}, nil
}

func (repository *RedisCacheRepository) Get(ctx context.Context, key string) (string, bool, error) {
	value, err := repository.client.Get(ctx, key).Result()
	if err == redis.Nil {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (repository *RedisCacheRepository) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	return repository.client.Set(ctx, key, value, ttl).Err()
}

func (repository *RedisCacheRepository) Delete(ctx context.Context, key string) error {
	return repository.client.Del(ctx, key).Err()
}

func (repository *RedisCacheRepository) Exists(ctx context.Context, key string) (bool, error) {
	count, err := repository.client.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (repository *RedisCacheRepository) IncrementWithExpiry(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	pipe := repository.client.Pipeline()
	incr := pipe.Incr(ctx, key)
	if ttl > 0 {
		pipe.Expire(ctx, key, ttl)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	return incr.Val(), nil
}

func (repository *RedisCacheRepository) Close() error {
	return repository.client.Close()
}
