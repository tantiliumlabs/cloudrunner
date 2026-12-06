package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// QueryClient implements ports.MetricsQuerier against Prometheus's HTTP API.
type QueryClient struct {
	baseURL string
	http    *http.Client
}

func NewQueryClient(baseURL string) *QueryClient {
	return &QueryClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 15 * time.Second},
	}
}

type rangeResponse struct {
	Status    string `json:"status"`
	ErrorType string `json:"errorType"`
	Error     string `json:"error"`
	Data      struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Values [][2]json.RawMessage `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (c *QueryClient) QueryRange(ctx context.Context, query string, start, end time.Time, step time.Duration) (map[int64]float64, error) {
	form := url.Values{}
	form.Set("query", query)
	form.Set("start", strconv.FormatInt(start.Unix(), 10))
	form.Set("end", strconv.FormatInt(end.Unix(), 10))
	form.Set("step", strconv.Itoa(int(step/time.Second)))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/query_range", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("prometheus query: %w", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("prometheus query: read: %w", err)
	}
	return parseRange(res.StatusCode, body)
}

func parseRange(status int, body []byte) (map[int64]float64, error) {
	var r rangeResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("prometheus query: HTTP %d: decode: %w", status, err)
	}
	if r.Status != "success" {
		return nil, fmt.Errorf("prometheus query: HTTP %d: %s: %s", status, r.ErrorType, r.Error)
	}
	out := map[int64]float64{}
	if r.Data.ResultType != "matrix" || len(r.Data.Result) == 0 {
		return out, nil
	}
	for _, pair := range r.Data.Result[0].Values {
		var ts float64
		var raw string
		if json.Unmarshal(pair[0], &ts) != nil || json.Unmarshal(pair[1], &raw) != nil {
			continue
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		out[int64(math.Round(ts))] = v
	}
	return out, nil
}

type seriesResponse struct {
	Status    string `json:"status"`
	ErrorType string `json:"errorType"`
	Error     string `json:"error"`
	Data      struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string    `json:"metric"`
			Value  [2]json.RawMessage   `json:"value"`
			Values [][2]json.RawMessage `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (c *QueryClient) post(ctx context.Context, path string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("prometheus query: %w", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("prometheus query: read: %w", err)
	}
	return res.StatusCode, body, nil
}

func decodeSeries(status int, body []byte, want string) (*seriesResponse, error) {
	var r seriesResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("prometheus query: HTTP %d: decode: %w", status, err)
	}
	if r.Status != "success" {
		return nil, fmt.Errorf("prometheus query: HTTP %d: %s: %s", status, r.ErrorType, r.Error)
	}
	if r.Data.ResultType != want {
		r.Data.Result = nil
	}
	return &r, nil
}

// samplePair reads a [time, "value"] pair; false for NaN, Inf or junk.
func samplePair(pair [2]json.RawMessage) (int64, float64, bool) {
	var ts float64
	var raw string
	if json.Unmarshal(pair[0], &ts) != nil || json.Unmarshal(pair[1], &raw) != nil {
		return 0, 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, 0, false
	}
	return int64(math.Round(ts)), v, true
}

// QueryVector runs an instant query and returns every series.
func (c *QueryClient) QueryVector(ctx context.Context, query string, at time.Time) ([]ports.VectorSample, error) {
	form := url.Values{}
	form.Set("query", query)
	form.Set("time", strconv.FormatInt(at.Unix(), 10))
	status, body, err := c.post(ctx, "/api/v1/query", form)
	if err != nil {
		return nil, err
	}
	r, err := decodeSeries(status, body, "vector")
	if err != nil {
		return nil, err
	}
	out := make([]ports.VectorSample, 0, len(r.Data.Result))
	for _, res := range r.Data.Result {
		if _, v, ok := samplePair(res.Value); ok {
			out = append(out, ports.VectorSample{Labels: res.Metric, Value: v})
		}
	}
	return out, nil
}

// QueryRangeSeries runs a range query and returns every series.
func (c *QueryClient) QueryRangeSeries(ctx context.Context, query string, start, end time.Time, step time.Duration) ([]ports.RangeSeries, error) {
	form := url.Values{}
	form.Set("query", query)
	form.Set("start", strconv.FormatInt(start.Unix(), 10))
	form.Set("end", strconv.FormatInt(end.Unix(), 10))
	form.Set("step", strconv.Itoa(int(step/time.Second)))
	status, body, err := c.post(ctx, "/api/v1/query_range", form)
	if err != nil {
		return nil, err
	}
	r, err := decodeSeries(status, body, "matrix")
	if err != nil {
		return nil, err
	}
	out := make([]ports.RangeSeries, 0, len(r.Data.Result))
	for _, res := range r.Data.Result {
		s := ports.RangeSeries{Labels: res.Metric, Values: map[int64]float64{}}
		for _, pair := range res.Values {
			if ts, v, ok := samplePair(pair); ok {
				s.Values[ts] = v
			}
		}
		out = append(out, s)
	}
	return out, nil
}
