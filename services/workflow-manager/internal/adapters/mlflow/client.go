// Package mlflow implements ports.Tracking on the shared MLflow server's
// REST API, as its admin (the basic-auth app): workflow-manager creates one
// MLflow user per tenant and gives it its pipelines' experiments, and reads
// runs back for the UI -- tenants never get the admin login.
package mlflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

type Client struct {
	base, user, password string
	http                 *http.Client
}

func New(baseURL, adminUser, adminPassword string) *Client {
	return &Client{base: strings.TrimRight(baseURL, "/"), user: adminUser, password: adminPassword,
		http: &http.Client{Timeout: 20 * time.Second}}
}

// apiError is MLflow's error body.
type apiError struct {
	Status  int
	Code    string `json:"error_code"`
	Message string `json:"message"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("mlflow %d %s: %s", e.Status, e.Code, e.Message)
}

func (c *Client) call(ctx context.Context, method, path string, body, out interface{}) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.user, c.password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: mlflow unreachable: %v", domain.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(raw))
		}
		return e
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func isCode(err error, code string) bool {
	e, ok := err.(*apiError)
	return ok && e.Code == code
}

func (c *Client) EnsureUser(ctx context.Context, username, password string) error {
	err := c.call(ctx, http.MethodPost, "/api/2.0/mlflow/users/create", map[string]string{"username": username, "password": password}, nil)
	if isCode(err, "RESOURCE_ALREADY_EXISTS") {
		return c.call(ctx, http.MethodPatch, "/api/2.0/mlflow/users/update-password", map[string]string{"username": username, "password": password}, nil)
	}
	return err
}

func (c *Client) ExperimentByName(ctx context.Context, name string) (*ports.TrackingExperiment, error) {
	var out struct {
		Experiment ports.TrackingExperiment `json:"experiment"`
	}
	err := c.call(ctx, http.MethodGet, "/api/2.0/mlflow/experiments/get-by-name?experiment_name="+url.QueryEscape(name), nil, &out)
	if isCode(err, "RESOURCE_DOES_NOT_EXIST") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out.Experiment, nil
}

func (c *Client) EnsureExperiment(ctx context.Context, name, username string) (string, error) {
	exp, err := c.ExperimentByName(ctx, name)
	if err != nil {
		return "", err
	}
	id := ""
	if exp != nil {
		id = exp.ID
	} else {
		var created struct {
			ID string `json:"experiment_id"`
		}
		err := c.call(ctx, http.MethodPost, "/api/2.0/mlflow/experiments/create", map[string]string{"name": name}, &created)
		if isCode(err, "RESOURCE_ALREADY_EXISTS") { // created concurrently
			return c.EnsureExperiment(ctx, name, username)
		}
		if err != nil {
			return "", err
		}
		id = created.ID
	}
	perm := map[string]string{"experiment_id": id, "username": username, "permission": "MANAGE"}
	err = c.call(ctx, http.MethodPost, "/api/2.0/mlflow/experiments/permissions/create", perm, nil)
	if isCode(err, "RESOURCE_ALREADY_EXISTS") {
		err = c.call(ctx, http.MethodPatch, "/api/2.0/mlflow/experiments/permissions/update", perm, nil)
	}
	return id, err
}

type kv struct {
	Key   string      `json:"key"`
	Value interface{} `json:"value"`
}

type apiRun struct {
	Info struct {
		RunID        string `json:"run_id"`
		RunName      string `json:"run_name"`
		ExperimentID string `json:"experiment_id"`
		Status       string `json:"status"`
		StartTime    int64  `json:"start_time"`
		EndTime      int64  `json:"end_time"`
	} `json:"info"`
	Data struct {
		Metrics []kv `json:"metrics"`
		Params  []kv `json:"params"`
		Tags    []kv `json:"tags"`
	} `json:"data"`
}

func (r apiRun) toPort() ports.TrackingRun {
	out := ports.TrackingRun{ID: r.Info.RunID, Name: r.Info.RunName, ExperimentID: r.Info.ExperimentID, Status: r.Info.Status,
		StartTime: r.Info.StartTime, EndTime: r.Info.EndTime,
		Metrics: map[string]float64{}, Params: map[string]string{}, Tags: map[string]string{}}
	for _, m := range r.Data.Metrics {
		if f, ok := m.Value.(float64); ok {
			out.Metrics[m.Key] = f
		}
	}
	for _, p := range r.Data.Params {
		out.Params[p.Key] = fmt.Sprint(p.Value)
	}
	for _, t := range r.Data.Tags {
		if !strings.HasPrefix(t.Key, "mlflow.") || t.Key == "mlflow.runName" || t.Key == "mlflow.parentRunId" {
			out.Tags[t.Key] = fmt.Sprint(t.Value)
		}
	}
	return out
}

func (c *Client) SearchRuns(ctx context.Context, experimentIDs []string, filter string, max int) ([]ports.TrackingRun, error) {
	body := map[string]interface{}{"experiment_ids": experimentIDs, "max_results": max, "order_by": []string{"attributes.start_time DESC"}}
	if filter != "" {
		body["filter"] = filter
	}
	var out struct {
		Runs []apiRun `json:"runs"`
	}
	if err := c.call(ctx, http.MethodPost, "/api/2.0/mlflow/runs/search", body, &out); err != nil {
		return nil, err
	}
	runs := make([]ports.TrackingRun, 0, len(out.Runs))
	for _, r := range out.Runs {
		runs = append(runs, r.toPort())
	}
	return runs, nil
}

func (c *Client) GetRun(ctx context.Context, runID string) (*ports.TrackingRun, error) {
	var out struct {
		Run apiRun `json:"run"`
	}
	err := c.call(ctx, http.MethodGet, "/api/2.0/mlflow/runs/get?run_id="+url.QueryEscape(runID), nil, &out)
	if isCode(err, "RESOURCE_DOES_NOT_EXIST") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r := out.Run.toPort()
	return &r, nil
}

func (c *Client) MetricHistory(ctx context.Context, runID, key string) ([]ports.TrackingMetric, error) {
	var out struct {
		Metrics []ports.TrackingMetric `json:"metrics"`
	}
	q := url.Values{"run_id": {runID}, "metric_key": {key}, "max_results": {"5000"}}
	if err := c.call(ctx, http.MethodGet, "/api/2.0/mlflow/metrics/get-history?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	if out.Metrics == nil {
		out.Metrics = []ports.TrackingMetric{}
	}
	return out.Metrics, nil
}
