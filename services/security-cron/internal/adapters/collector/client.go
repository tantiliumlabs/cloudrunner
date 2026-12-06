package collector

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-cron/internal/core/ports"
)

type HTTPClient struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

func NewHTTPClient(baseURL, apiKey string) ports.CollectorClient {
	return &HTTPClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  strings.TrimSpace(apiKey),
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

func (c *HTTPClient) SendKubeBenchReport(ctx context.Context, clusterID string, report []byte) error {
	return c.postJSON(ctx, c.baseURL+"/api/v1/ingest/kubebench", clusterID, report)
}

func (c *HTTPClient) SendTrivyReport(ctx context.Context, clusterID string, report []byte) error {
	return c.postJSON(ctx, c.baseURL+"/api/v1/ingest/trivy", clusterID, report)
}

func (c *HTTPClient) SendKyvernoReport(ctx context.Context, clusterID string, report []byte) error {
	return c.postJSON(ctx, c.baseURL+"/api/v1/ingest/kyverno", clusterID, report)
}

func (c *HTTPClient) SendFalcoEvent(ctx context.Context, clusterID string, event []byte) error {
	return c.postJSON(ctx, c.baseURL+"/api/v1/ingest/falco", clusterID, event)
}

func (c *HTTPClient) SendGenericReport(ctx context.Context, clusterID, reportType string, report []byte) error {
	return c.postJSON(ctx, fmt.Sprintf("%s/api/v1/ingest/%s", c.baseURL, reportType), clusterID, report)
}

func (c *HTTPClient) postJSON(ctx context.Context, url, clusterID string, body []byte) error {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		// A fresh *http.Request is required on every attempt: the previous
		// attempt's client.Do() drains req.Body, so reusing the same request
		// object here would send an empty body on any retry after the first.
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(body))
		if err != nil {
			return err
		}
		if clusterID != "" {
			req.Header.Set("X-Cluster-ID", clusterID)
		}
		if c.apiKey != "" {
			req.Header.Set("X-API-Key", c.apiKey)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		lastErr = fmt.Errorf("collector returned status %d: %s", resp.StatusCode, string(respBody))
		if resp.StatusCode < 500 {
			break
		}
		time.Sleep(time.Duration(attempt) * time.Second)
	}
	return lastErr
}
