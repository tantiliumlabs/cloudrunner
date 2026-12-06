// Package buildservice implements ports.RunExecutor against build-service,
// which executes engine=argo pipeline runs on Argo Workflows.
package buildservice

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

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// Client calls build-service's /api/v1/pipeline-runs API with the shared
// platform API key.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient returns nil when baseURL is empty -- argo runs then fail to
// start with a clear reason instead of this service refusing to boot.
func NewClient(baseURL, apiKey string) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil
	}
	return &Client{baseURL: baseURL, apiKey: apiKey, httpClient: &http.Client{Timeout: 20 * time.Second}}
}

// startRunRequest is the full, frozen description of what a run executes
// -- build-service never reads pipeline definitions back from here, so an
// edit to the pipeline mid-run can't change a run already in flight.
type startRunRequest struct {
	RunID    string           `json:"run_id"`
	Commit   string           `json:"commit"`
	Branch   string           `json:"branch"`
	Pipeline pipelineSnapshot `json:"pipeline"`
}

type pipelineSnapshot struct {
	ID                string                       `json:"id"`
	TenantID          string                       `json:"tenant_id"`
	Name              string                       `json:"name"`
	Repository        string                       `json:"repository"`
	Provider          domain.GitProvider           `json:"provider"`
	DockerfilePath    string                       `json:"dockerfile_path"`
	BuildContext      string                       `json:"build_context"`
	TestImage         string                       `json:"test_image"`
	TestCommand       string                       `json:"test_command"`
	ScanSeverity      string                       `json:"scan_severity"`
	ScanIgnoreUnfixed bool                         `json:"scan_ignore_unfixed"`
	SignImage         bool                         `json:"sign_image"`
	Environments      []domain.PipelineEnvironment `json:"environments"`
}

func (c *Client) StartRun(ctx context.Context, p *domain.Pipeline, run *domain.PipelineRun) error {
	return c.post(ctx, "/api/v1/pipeline-runs", startRunRequest{
		RunID:  run.ID,
		Commit: run.Commit,
		Branch: run.Branch,
		Pipeline: pipelineSnapshot{
			ID:                p.ID,
			TenantID:          p.TenantID,
			Name:              p.Name,
			Repository:        p.Repository,
			Provider:          p.Provider,
			DockerfilePath:    p.DockerfilePath,
			BuildContext:      p.BuildContext,
			TestImage:         p.TestImage,
			TestCommand:       p.TestCommand,
			ScanSeverity:      p.ScanSeverity,
			ScanIgnoreUnfixed: p.ScanIgnoreUnfixed,
			SignImage:         p.SignImage,
			Environments:      p.Environments,
		},
	})
}

func (c *Client) ResumeRun(ctx context.Context, runID, env string) error {
	return c.post(ctx, fmt.Sprintf("/api/v1/pipeline-runs/%s/resume", url.PathEscape(runID)), map[string]string{"environment": env})
}

func (c *Client) StopRun(ctx context.Context, runID, reason string) error {
	return c.post(ctx, fmt.Sprintf("/api/v1/pipeline-runs/%s/stop", url.PathEscape(runID)), map[string]string{"reason": reason})
}

func (c *Client) CancelRun(ctx context.Context, runID string) error {
	return c.post(ctx, fmt.Sprintf("/api/v1/pipeline-runs/%s/cancel", url.PathEscape(runID)), struct{}{})
}

func (c *Client) post(ctx context.Context, path string, body interface{}) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("build-service unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("build-service %s returned %d: %s", path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
