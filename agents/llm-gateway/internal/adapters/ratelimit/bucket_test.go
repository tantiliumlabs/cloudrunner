package ratelimit

import (
	"context"
	"testing"
	"time"
)

func TestMemoryBucket(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(0, 0)
	s := NewMemory()
	s.now = func() time.Time { return now }
	// A full bucket of 600 a minute (10 a second).
	if ok, _, _ := s.Take(ctx, "k", 600, 500); !ok {
		t.Fatal("full bucket refused")
	}
	ok, wait, _ := s.Take(ctx, "k", 600, 200)
	if ok || wait != 10*time.Second {
		t.Fatalf("100 left, need 200: ok %v wait %v", ok, wait)
	}
	// The call used less than estimated: tokens come back.
	_ = s.Settle(ctx, "k", 600, -300)
	if ok, _, _ := s.Take(ctx, "k", 600, 400); !ok {
		t.Fatal("settled tokens not returned")
	}
	// An estimate above the bucket passes only when the bucket is full, and
	// leaves it in debt.
	now = now.Add(time.Minute)
	if ok, _, _ := s.Take(ctx, "big", 600, 5000); !ok {
		t.Fatal("oversized estimate refused on a full bucket")
	}
	now = now.Add(time.Minute)
	if ok, _, _ := s.Take(ctx, "big", 600, 1); ok {
		t.Fatal("debt not paid back")
	}
	// Refill never exceeds the bucket.
	now = now.Add(time.Hour)
	_ = s.Settle(ctx, "k", 600, -10000)
	if ok, _, _ := s.Take(ctx, "k", 600, 600); !ok {
		t.Fatal("refill")
	}
	if ok, _, _ := s.Take(ctx, "k", 600, 1); ok {
		t.Fatal("bucket exceeded its size")
	}
}
