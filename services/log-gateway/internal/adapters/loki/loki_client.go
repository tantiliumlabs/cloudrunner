package loki

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/log-gateway/internal/core/domain"
)

type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL:    baseURL,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

type lokiQueryResponse struct {
	Data struct {
		Result []struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"` // [timestamp_ns, log_line]
		} `json:"result"`
	} `json:"data"`
}

func (c *Client) QueryRange(ctx context.Context, query, start, end string, limit int) (*domain.LogSearchResult, error) {
	u, _ := url.Parse(c.baseURL + "/loki/api/v1/query_range")
	q := u.Query()
	q.Set("query", query)
	if start != "" {
		q.Set("start", start)
	}
	if end != "" {
		q.Set("end", end)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	q.Set("direction", "backward")
	u.RawQuery = q.Encode()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("loki query_range: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var lokiResp lokiQueryResponse
	if err := json.Unmarshal(body, &lokiResp); err != nil {
		return nil, fmt.Errorf("loki parse: %w", err)
	}

	result := &domain.LogSearchResult{}
	for _, stream := range lokiResp.Data.Result {
		for _, val := range stream.Values {
			result.Lines = append(result.Lines, domain.LogLine{
				Message: val[1],
				Labels:  stream.Stream,
			})
			result.Total++
		}
	}
	return result, nil
}
