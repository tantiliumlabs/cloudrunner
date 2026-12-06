package jaeger

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/domain"
)

type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL:    baseURL,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

type jaegerTrace struct {
	Data []struct {
		TraceID string `json:"traceID"`
		Spans   []struct {
			SpanID        string            `json:"spanID"`
			OperationName string            `json:"operationName"`
			Duration      int64             `json:"duration"` // microseconds
			Tags          []struct{ Key, Value string } `json:"tags"`
		} `json:"spans"`
		Processes map[string]struct{ ServiceName string } `json:"processes"`
	} `json:"data"`
}

func (c *Client) GetTrace(ctx context.Context, traceID string) (*domain.Trace, error) {
	resp, err := c.get(ctx, "/api/traces/"+traceID)
	if err != nil {
		return nil, err
	}
	var jt jaegerTrace
	if err := json.Unmarshal(resp, &jt); err != nil || len(jt.Data) == 0 {
		return nil, fmt.Errorf("trace not found")
	}
	d := jt.Data[0]
	trace := &domain.Trace{TraceID: d.TraceID}
	for _, s := range d.Spans {
		trace.Spans = append(trace.Spans, domain.Span{
			TraceID:    d.TraceID,
			SpanID:     s.SpanID,
			Operation:  s.OperationName,
			DurationMs: float64(s.Duration) / 1000.0,
		})
		trace.DurationMs += float64(s.Duration) / 1000.0
	}
	return trace, nil
}

func (c *Client) GetServices(ctx context.Context) ([]string, error) {
	resp, err := c.get(ctx, "/api/services")
	if err != nil {
		return nil, err
	}
	var result struct{ Data []string }
	_ = json.Unmarshal(resp, &result)
	return result.Data, nil
}

func (c *Client) SearchTraces(ctx context.Context, service, operation string, limit int, minDurationMs float64) ([]domain.Trace, error) {
	u, _ := url.Parse(c.baseURL + "/api/traces")
	q := u.Query()
	if service != "" {
		q.Set("service", service)
	}
	if operation != "" {
		q.Set("operation", operation)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if minDurationMs > 0 {
		q.Set("minDuration", fmt.Sprintf("%dms", int(minDurationMs)))
	}
	u.RawQuery = q.Encode()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var jt jaegerTrace
	_ = json.Unmarshal(body, &jt)

	var traces []domain.Trace
	for _, d := range jt.Data {
		t := domain.Trace{TraceID: d.TraceID}
		for _, s := range d.Spans {
			t.DurationMs += float64(s.Duration) / 1000.0
		}
		traces = append(traces, t)
	}
	return traces, nil
}

func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("jaeger GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}
