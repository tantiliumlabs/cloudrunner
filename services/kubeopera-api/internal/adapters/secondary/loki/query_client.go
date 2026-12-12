// Package loki reads stored logs from Loki's HTTP API.
package loki

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

const maxResponse = 32 << 20

// QueryClient implements ports.LogQuerier.
type QueryClient struct {
	baseURL string
	http    *http.Client
}

func NewQueryClient(baseURL string) *QueryClient {
	return &QueryClient{baseURL: strings.TrimRight(baseURL, "/"), http: &http.Client{Timeout: 20 * time.Second}}
}

func (c *QueryClient) QueryLogs(ctx context.Context, q ports.LogQuery) ([]ports.LogEntry, error) {
	direction := "backward"
	if q.Oldest {
		direction = "forward"
	}
	params := url.Values{
		"query":     {q.LogQL},
		"start":     {strconv.FormatInt(q.Start.UnixNano(), 10)},
		"end":       {strconv.FormatInt(q.End.UnixNano(), 10)},
		"limit":     {strconv.Itoa(q.Limit)},
		"direction": {direction},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/loki/api/v1/query_range?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("loki query: %w", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return nil, fmt.Errorf("loki query: read: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		// Loki answers errors in plain text.
		return nil, fmt.Errorf("loki query: HTTP %d: %.300s", res.StatusCode, body)
	}
	var r struct {
		Data struct {
			Result []struct {
				Stream map[string]string `json:"stream"`
				Values [][2]string       `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("loki query: decode: %w", err)
	}
	var out []ports.LogEntry
	for _, s := range r.Data.Result {
		for _, v := range s.Values {
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				continue
			}
			out = append(out, ports.LogEntry{TimeNS: ns, Line: v[1], Labels: s.Stream})
		}
	}
	return out, nil
}
