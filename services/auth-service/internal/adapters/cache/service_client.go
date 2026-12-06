package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/ports"
)

// ServiceClient implements ports.CacheService by calling cache-service's
// HTTP API instead of talking to Redis directly, so auth-service (and every
// other consumer) shares one cache backend through one abstraction rather
// than each embedding its own Redis client.
type ServiceClient struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func NewServiceClient(baseURL, apiKey string) *ServiceClient {
	return &ServiceClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  strings.TrimSpace(apiKey),
		client:  &http.Client{Timeout: 5 * time.Second},
	}
}

func (serviceClient *ServiceClient) setAuth(req *http.Request) {
	if serviceClient.apiKey != "" {
		req.Header.Set("X-API-Key", serviceClient.apiKey)
	}
}

// Health checks that cache-service is actually reachable, so callers can
// fall back to a local cache instead of silently using a dead client.
func (serviceClient *ServiceClient) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serviceClient.baseURL+"/health", nil)
	if err != nil {
		return err
	}
	serviceClient.setAuth(req)
	resp, err := serviceClient.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cache-service health check returned %d", resp.StatusCode)
	}
	return nil
}

type cacheSetRequest struct {
	Key        string `json:"key"`
	Value      string `json:"value"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

type cacheGetResponse struct {
	Value string `json:"value"`
	Found bool   `json:"found"`
}

type cacheIncrementRequest struct {
	TTLSeconds int64 `json:"ttl_seconds"`
}

type cacheIncrementResponse struct {
	Count int64 `json:"count"`
}

func (serviceClient *ServiceClient) Set(ctx context.Context, key string, value interface{}, ttl int) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("failed to marshal value: %w", err)
	}

	body, err := json.Marshal(cacheSetRequest{Key: key, Value: string(data), TTLSeconds: int64(ttl)})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serviceClient.baseURL+"/cache", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	serviceClient.setAuth(req)
	resp, err := serviceClient.client.Do(req)
	if err != nil {
		return fmt.Errorf("cache-service set failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("cache-service set returned %d", resp.StatusCode)
	}
	return nil
}

func (serviceClient *ServiceClient) Get(ctx context.Context, key string, dest interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serviceClient.baseURL+"/cache/"+key, nil)
	if err != nil {
		return err
	}

	serviceClient.setAuth(req)
	resp, err := serviceClient.client.Do(req)
	if err != nil {
		return fmt.Errorf("cache-service get failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("cache-service get returned %d", resp.StatusCode)
	}

	var result cacheGetResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("failed to decode cache-service response: %w", err)
	}
	if !result.Found {
		return fmt.Errorf("cache miss: key not found")
	}

	return json.Unmarshal([]byte(result.Value), dest)
}

func (serviceClient *ServiceClient) Delete(ctx context.Context, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, serviceClient.baseURL+"/cache/"+key, nil)
	if err != nil {
		return err
	}

	serviceClient.setAuth(req)
	resp, err := serviceClient.client.Do(req)
	if err != nil {
		return fmt.Errorf("cache-service delete failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cache-service delete returned %d", resp.StatusCode)
	}
	return nil
}

func (serviceClient *ServiceClient) Exists(ctx context.Context, key string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, serviceClient.baseURL+"/cache/"+key, nil)
	if err != nil {
		return false, err
	}

	serviceClient.setAuth(req)
	resp, err := serviceClient.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("cache-service exists check failed: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("cache-service exists check returned %d", resp.StatusCode)
	}
}

func (serviceClient *ServiceClient) IncrementWithExpiry(ctx context.Context, key string, ttl int) (int64, error) {
	body, err := json.Marshal(cacheIncrementRequest{TTLSeconds: int64(ttl)})
	if err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serviceClient.baseURL+"/cache/"+key+"/increment", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	serviceClient.setAuth(req)
	resp, err := serviceClient.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("cache-service increment failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("cache-service increment returned %d", resp.StatusCode)
	}

	var result cacheIncrementResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return 0, fmt.Errorf("failed to decode cache-service response: %w", err)
	}
	return result.Count, nil
}

var _ ports.CacheService = (*ServiceClient)(nil)
