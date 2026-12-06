package cache_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/adapters/cache"
)

// fakeCacheService is a minimal stand-in for cache-service's real HTTP API,
// enough to exercise ServiceClient's request/response handling without a
// live cache-service instance.
func fakeCacheService(t *testing.T) *httptest.Server {
	t.Helper()
	store := map[string]string{}
	counters := map[string]int64{}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/cache", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		store[body.Key] = body.Value
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/cache/", func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path[len("/cache/"):]
		if incKey, ok := trimSuffix(key, "/increment"); ok {
			counters[incKey]++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]int64{"count": counters[incKey]})
			return
		}

		switch r.Method {
		case http.MethodGet:
			value, found := store[key]
			w.Header().Set("Content-Type", "application/json")
			if !found {
				w.WriteHeader(http.StatusNotFound)
			} else {
				w.WriteHeader(http.StatusOK)
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"value": value, "found": found})
		case http.MethodHead:
			if _, found := store[key]; found {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case http.MethodDelete:
			delete(store, key)
			w.WriteHeader(http.StatusOK)
		}
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func trimSuffix(s, suffix string) (string, bool) {
	if len(s) > len(suffix) && s[len(s)-len(suffix):] == suffix {
		return s[:len(s)-len(suffix)], true
	}
	return s, false
}

func TestServiceClient_SetThenGet(t *testing.T) {
	server := fakeCacheService(t)
	client := cache.NewServiceClient(server.URL, "test-api-key")

	if err := client.Set(context.Background(), "user:1", map[string]string{"name": "test"}, 60); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}

	var dest map[string]string
	if err := client.Get(context.Background(), "user:1", &dest); err != nil {
		t.Fatalf("Get returned error: %v", err)
	}
	if dest["name"] != "test" {
		t.Fatalf("expected name=test, got %v", dest)
	}
}

func TestServiceClient_Get_MissingKey_ReturnsError(t *testing.T) {
	server := fakeCacheService(t)
	client := cache.NewServiceClient(server.URL, "test-api-key")

	var dest string
	err := client.Get(context.Background(), "missing", &dest)
	if err == nil {
		t.Fatal("expected an error for a missing key")
	}
}

func TestServiceClient_Exists_DeleteRoundTrip(t *testing.T) {
	server := fakeCacheService(t)
	client := cache.NewServiceClient(server.URL, "test-api-key")
	ctx := context.Background()

	if err := client.Set(ctx, "k", "v", 60); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}

	exists, err := client.Exists(ctx, "k")
	if err != nil {
		t.Fatalf("Exists returned error: %v", err)
	}
	if !exists {
		t.Fatal("expected exists=true")
	}

	if err := client.Delete(ctx, "k"); err != nil {
		t.Fatalf("Delete returned error: %v", err)
	}

	exists, err = client.Exists(ctx, "k")
	if err != nil {
		t.Fatalf("Exists returned error: %v", err)
	}
	if exists {
		t.Fatal("expected exists=false after delete")
	}
}

func TestServiceClient_IncrementWithExpiry_CountsUp(t *testing.T) {
	server := fakeCacheService(t)
	client := cache.NewServiceClient(server.URL, "test-api-key")
	ctx := context.Background()

	for expected := int64(1); expected <= 3; expected++ {
		count, err := client.IncrementWithExpiry(ctx, "ratelimit:login:test@example.com", 900)
		if err != nil {
			t.Fatalf("IncrementWithExpiry returned error: %v", err)
		}
		if count != expected {
			t.Fatalf("expected count=%d, got %d", expected, count)
		}
	}
}

func TestServiceClient_SendsAPIKeyHeader(t *testing.T) {
	var receivedKey string
	mux := http.NewServeMux()
	mux.HandleFunc("/cache", func(w http.ResponseWriter, r *http.Request) {
		receivedKey = r.Header.Get("X-API-Key")
		if receivedKey != "expected-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := cache.NewServiceClient(server.URL, "expected-key")
	if err := client.Set(context.Background(), "k", "v", 60); err != nil {
		t.Fatalf("Set returned error: %v", err)
	}
	if receivedKey != "expected-key" {
		t.Fatalf("expected X-API-Key header to be sent, got %q", receivedKey)
	}
}

func TestServiceClient_Health_FailsWhenUnreachable(t *testing.T) {
	client := cache.NewServiceClient("http://127.0.0.1:1", "test-api-key")
	if err := client.Health(context.Background()); err == nil {
		t.Fatal("expected Health to fail against an unreachable address")
	}
}
