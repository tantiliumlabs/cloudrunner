package collector

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPClient_SendTrivyReport_SendsAPIKeyHeader(t *testing.T) {
	var receivedKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedKey = r.Header.Get("X-API-Key")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	client := NewHTTPClient(server.URL, "expected-key")
	if err := client.SendTrivyReport(context.Background(), "cluster-1", []byte(`{}`)); err != nil {
		t.Fatalf("SendTrivyReport returned error: %v", err)
	}
	if receivedKey != "expected-key" {
		t.Fatalf("expected X-API-Key header to be %q, got %q", "expected-key", receivedKey)
	}
}

func TestHTTPClient_SendTrivyReport_NoAPIKey_OmitsHeader(t *testing.T) {
	var sawHeader bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHeader = r.Header.Get("X-API-Key") != ""
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	client := NewHTTPClient(server.URL, "")
	if err := client.SendTrivyReport(context.Background(), "cluster-1", []byte(`{}`)); err != nil {
		t.Fatalf("SendTrivyReport returned error: %v", err)
	}
	if sawHeader {
		t.Fatal("expected no X-API-Key header when apiKey is empty")
	}
}

// TestHTTPClient_SendTrivyReport_RetryAfter5xx_SendsFullBodyEachAttempt
// guards against reusing the same *http.Request across retries: doing so
// would send an already-drained (empty) body on every attempt after the
// first, since client.Do() consumes req.Body.
func TestHTTPClient_SendTrivyReport_RetryAfter5xx_SendsFullBodyEachAttempt(t *testing.T) {
	const payload = `{"artifact_name":"nginx"}`
	var receivedBodies []string
	var attempts int

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		body, _ := io.ReadAll(r.Body)
		receivedBodies = append(receivedBodies, string(body))
		if attempts < 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	client := NewHTTPClient(server.URL, "")
	if err := client.SendTrivyReport(context.Background(), "cluster-1", []byte(payload)); err != nil {
		t.Fatalf("SendTrivyReport returned error: %v", err)
	}

	if attempts != 2 {
		t.Fatalf("expected exactly 2 attempts, got %d", attempts)
	}
	for i, body := range receivedBodies {
		if body != payload {
			t.Fatalf("attempt %d: expected full body %q, got %q", i+1, payload, body)
		}
	}
}
