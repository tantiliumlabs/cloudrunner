package domain

import "time"

type CacheEntry struct {
	Key   string
	Value string
	TTL   time.Duration
}

type CacheItem struct {
	Value     string
	ExpiresAt time.Time
}
