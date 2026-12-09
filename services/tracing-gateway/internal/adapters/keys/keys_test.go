package keys

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCheckerCachesAndForgets(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-Api-Key") != "internal" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["key"] != "tti_good" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"tenant_id":"t1","key_id":"k1","signals":["traces"]}`))
	}))
	defer srv.Close()

	now := time.Unix(1000, 0)
	c := NewChecker(srv.URL, "internal")
	c.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		k, err := c.Check(context.Background(), "tti_good")
		if err != nil || k.TenantID != "t1" || !k.Allows("traces") {
			t.Fatalf("good: %v %v", k, err)
		}
	}
	if calls != 1 {
		t.Fatalf("good key checked %d times, want 1 (cached)", calls)
	}
	if _, err := c.Check(context.Background(), "tti_bad"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("bad: %v", err)
	}
	if _, err := c.Check(context.Background(), "tti_bad"); !errors.Is(err, ErrInvalidKey) || calls != 2 {
		t.Fatalf("bad key not cached: calls %d", calls)
	}
	now = now.Add(3 * time.Minute) // past GoodTTL: a revoked key stops working
	_, _ = c.Check(context.Background(), "tti_good")
	if calls != 3 {
		t.Fatalf("expired entry not rechecked: calls %d", calls)
	}
}

func TestCheckerAuthServiceDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	_, err := NewChecker(srv.URL, "internal").Check(context.Background(), "tti_x")
	if err == nil || errors.Is(err, ErrInvalidKey) {
		t.Fatalf("want an availability error, got %v", err)
	}
}
