package config

import (
	"os"
	"strconv"
)

type Config struct {
	HTTPPort  string
	GRPCPort  string
	CacheType string // "redis" or "memory"

	RedisAddress  string
	RedisPassword string
	RedisDatabase int
}

func Load() Config {
	return Config{
		HTTPPort:  getEnv("HTTP_PORT", "8080"),
		GRPCPort:  getEnv("GRPC_PORT", "9090"),
		CacheType: getEnv("CACHE_TYPE", "memory"),

		RedisAddress:  getEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword: getEnv("REDIS_PASS", ""),
		RedisDatabase: getEnvInt("REDIS_DB", 0),
	}
}

func getEnv(key string, fallbackValue string) string {
	value := os.Getenv(key)
	if value == "" {
		return fallbackValue
	}
	return value
}

func getEnvInt(key string, fallbackValue int) int {
	value := os.Getenv(key)
	if value == "" {
		return fallbackValue
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallbackValue
	}
	return parsed
}
