// Package jaeger reads traces from Jaeger's query HTTP API. It knows nothing
// about tenants; internal/core/traces applies those rules.
package jaeger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ErrNotFound is returned for a trace Jaeger doesn't have.
var ErrNotFound = errors.New("trace not found")

type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{baseURL: baseURL, httpClient: &http.Client{Timeout: 15 * time.Second}}
}

// KeyValue is a Jaeger tag. Value can be a string, number or bool.
type KeyValue struct {
	Key   string `json:"key"`
	Type  string `json:"type"`
	Value any    `json:"value"`
}

// String renders the value.
func (kv KeyValue) String() string {
	switch v := kv.Value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case nil:
		return ""
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

type Reference struct {
	RefType string `json:"refType"`
	SpanID  string `json:"spanID"`
}

type RawSpan struct {
	TraceID       string      `json:"traceID"`
	SpanID        string      `json:"spanID"`
	OperationName string      `json:"operationName"`
	References    []Reference `json:"references"`
	StartTime     int64       `json:"startTime"` // microseconds since the epoch
	Duration      int64       `json:"duration"`  // microseconds
	Tags          []KeyValue  `json:"tags"`
	ProcessID     string      `json:"processID"`
}

type Process struct {
	ServiceName string     `json:"serviceName"`
	Tags        []KeyValue `json:"tags"`
}

type RawTrace struct {
	TraceID   string             `json:"traceID"`
	Spans     []RawSpan          `json:"spans"`
	Processes map[string]Process `json:"processes"`
}

// FindParams is one trace search. Service is required by Jaeger.
type FindParams struct {
	Service     string
	Operation   string
	Tags        map[string]string
	MinDuration time.Duration
	Limit       int
	Start, End  time.Time
}

func (c *Client) Services(ctx context.Context) ([]string, error) {
	var out struct{ Data []string }
	if err := c.getJSON(ctx, "/api/services", nil, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

func (c *Client) Operations(ctx context.Context, service string) ([]string, error) {
	var out struct{ Data []string }
	if err := c.getJSON(ctx, "/api/services/"+url.PathEscape(service)+"/operations", nil, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

func (c *Client) Find(ctx context.Context, p FindParams) ([]RawTrace, error) {
	if p.Service == "" {
		return nil, errors.New("jaeger search needs a service")
	}
	q := url.Values{}
	q.Set("service", p.Service)
	if p.Operation != "" {
		q.Set("operation", p.Operation)
	}
	if len(p.Tags) > 0 {
		b, _ := json.Marshal(p.Tags)
		q.Set("tags", string(b))
	}
	if p.MinDuration > 0 {
		q.Set("minDuration", fmt.Sprintf("%dms", p.MinDuration.Milliseconds()))
	}
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}
	if !p.Start.IsZero() {
		q.Set("start", strconv.FormatInt(p.Start.UnixMicro(), 10))
	}
	if !p.End.IsZero() {
		q.Set("end", strconv.FormatInt(p.End.UnixMicro(), 10))
	}
	var out struct{ Data []RawTrace }
	if err := c.getJSON(ctx, "/api/traces", q, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}

func (c *Client) Trace(ctx context.Context, id string) (*RawTrace, error) {
	var out struct{ Data []RawTrace }
	err := c.getJSON(ctx, "/api/traces/"+url.PathEscape(id), nil, &out)
	if errors.Is(err, ErrNotFound) || (err == nil && len(out.Data) == 0) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out.Data[0], nil
}

func (c *Client) getJSON(ctx context.Context, path string, q url.Values, v any) error {
	u := c.baseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("jaeger GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("jaeger GET %s: status %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}
