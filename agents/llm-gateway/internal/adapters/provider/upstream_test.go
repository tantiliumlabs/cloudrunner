package provider

import (
	"context"
	"testing"
	"time"
)

func TestNewDefaultsDialTimeout(t *testing.T) {
	u := New(Config{}, nil)
	if u.cfg.DialTimeout != DefaultDialTimeout {
		t.Fatalf("DialTimeout = %v, want %v", u.cfg.DialTimeout, DefaultDialTimeout)
	}
}

// A provider whose address drops connection attempts must fail within the
// dial timeout on every attempt, not wait for the kernel to give up.
// 192.0.2.1 is TEST-NET-1: never routed, so the connect either hangs or is
// refused at once; both must come back quickly.
func TestPostDialTimeout(t *testing.T) {
	u := New(Config{AnthropicBaseURL: "http://192.0.2.1:9", DialTimeout: 200 * time.Millisecond}, nil)
	u.sleep = func(context.Context, time.Duration) error { return nil }

	start := time.Now()
	resp, err := u.Post(context.Background(), "anthropic", "/v1/messages", "key", nil, []byte(`{}`))
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("Post to an unreachable provider returned no error")
	}
	// Three attempts (Retries defaults to 2) of at most 200ms each.
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Post took %v; the dial timeout did not apply", d)
	}
}
