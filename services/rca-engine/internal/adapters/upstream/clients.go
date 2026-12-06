package upstream

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

var httpClient = &http.Client{Timeout: 15 * time.Second}

type ServiceURLs struct {
	AnomalyDetector string
	LogGateway      string
	TracingGateway  string
	IncidentManager string
}

func NewServiceURLs() *ServiceURLs {
	return &ServiceURLs{
		AnomalyDetector: envOrDefault("ANOMALY_DETECTOR_BASE_URL", "http://localhost:8088"),
		LogGateway:      envOrDefault("LOG_GATEWAY_BASE_URL", "http://localhost:8099"),
		TracingGateway:  envOrDefault("TRACING_GATEWAY_BASE_URL", "http://localhost:8102"),
		IncidentManager: envOrDefault("INCIDENT_MANAGER_BASE_URL", "http://localhost:8090"),
	}
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func FetchJSON(ctx context.Context, url string) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// StatusError is a non-2xx answer from an upstream.
type StatusError struct {
	URL    string
	Status int
}

func (e *StatusError) Error() string { return fmt.Sprintf("GET %s: status %d", e.URL, e.Status) }

// FetchAs is FetchJSON acting as the caller: it forwards their
// Authorization header, so the upstream applies its own tenant checks, and
// treats any non-2xx answer as an error instead of returning its body.
func FetchAs(ctx context.Context, url, authorization string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &StatusError{URL: url, Status: resp.StatusCode}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}
