// Package cicdgateway is build-service's own client for reporting a
// Kaniko build's progress into cicd-gateway's Pipeline/PipelineRun/
// StageRun system -- see the platform plan's Phase 10 for why build-service
// (not kubeopera-api) owns this call: it already creates and watches the
// Kaniko Job, and this is what lets a run stay correctly reported even if
// the wizard/browser that started the deploy is closed before the build
// finishes. Authenticates as a trusted platform server (X-Api-Key),
// mirroring exactly how kubeopera-api already calls the same downstream.
package cicdgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient returns nil when baseURL or apiKey is empty -- callers must
// nil-check before use. This is deliberate: reporting is an additive,
// best-effort feature, not a hard dependency of the build path itself, and
// an unconfigured environment (e.g. local dev) should silently skip it
// rather than fail builds.
func NewClient(baseURL, apiKey string) *Client {
	if baseURL == "" || apiKey == "" {
		return nil
	}
	return &Client{
		baseURL:    baseURL,
		apiKey:     apiKey,
		httpClient: &http.Client{Timeout: 10 * time.Second},
	}
}

// StageReport is one stage's status/timing, shaped to match cicd-gateway's
// domain.StageRun JSON exactly (see UpdateRunRequest.Stages) -- status
// values must be "queued"/"running"/"success"/"failed"/"cancelled".
type StageReport struct {
	Name         string     `json:"name"`
	Status       string     `json:"status"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	ErrorMessage *string    `json:"error_message,omitempty"`
	// engine=argo runs only.
	LogExcerpt  *string `json:"log_excerpt,omitempty"`
	ExitCode    *int    `json:"exit_code,omitempty"`
	Position    int     `json:"position,omitempty"`
	Kind        string  `json:"kind,omitempty"`
	Environment string  `json:"environment,omitempty"`
}

// RunReport is a full engine=argo run report -- status, stages and the
// run-level details only build-service knows (workflow, image, resolved
// commit, failure reason). Empty fields are left unchanged by cicd-gateway.
type RunReport struct {
	Status       string        `json:"status,omitempty"`
	Stages       []StageReport `json:"stages,omitempty"`
	Commit       string        `json:"commit,omitempty"`
	Author       string        `json:"author,omitempty"`
	Message      string        `json:"message,omitempty"`
	WorkflowName string        `json:"workflow_name,omitempty"`
	ImageRef     string        `json:"image_ref,omitempty"`
	ImageDigest  string        `json:"image_digest,omitempty"`
	StatusReason string        `json:"status_reason,omitempty"`
	// FinishedAt backdates a terminal status reported late (the stuck-run
	// reconciler), so the run's duration is the build's, not "until now".
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// GetRunStatus returns a run's current status (GET /api/v1/runs/{runId}).
// tenantID must own the run's pipeline, or cicd-gateway answers 404.
func (c *Client) GetRunStatus(ctx context.Context, tenantID, runID string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/api/v1/runs/%s?tenant_id=%s", c.baseURL, url.PathEscape(runID), url.QueryEscape(tenantID)), nil)
	if err != nil {
		return "", fmt.Errorf("build get run request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("get run: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("get run: unexpected status %d", resp.StatusCode)
	}
	var out struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode get run response: %w", err)
	}
	return out.Status, nil
}

// ReportRun sends one RunReport (PATCH /api/v1/runs/{runId}).
func (c *Client) ReportRun(ctx context.Context, runID string, report RunReport) error {
	return c.patchRun(ctx, runID, report)
}

type createRunRequest struct {
	Commit      string `json:"commit"`
	Branch      string `json:"branch"`
	Author      string `json:"author"`
	Message     string `json:"message"`
	TriggerType string `json:"trigger_type"`
}

type createRunResponse struct {
	ID string `json:"id"`
}

// CreateRun creates a PipelineRun for pipelineID and returns its id.
// commit/author/message are best-effort (see github.ResolveHeadCommit) --
// all safe to leave blank if unresolved.
func (c *Client) CreateRun(ctx context.Context, pipelineID, commit, branch, author, message string) (string, error) {
	body, err := json.Marshal(createRunRequest{
		Commit:      commit,
		Branch:      branch,
		Author:      author,
		Message:     message,
		TriggerType: "manual",
	})
	if err != nil {
		return "", fmt.Errorf("marshal create run request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/api/v1/pipelines/%s/runs", c.baseURL, pipelineID), bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build create run request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("create run: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("create run: unexpected status %d", resp.StatusCode)
	}
	var out createRunResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode create run response: %w", err)
	}
	return out.ID, nil
}

type updateRunRequest struct {
	Status string        `json:"status"`
	Stages []StageReport `json:"stages,omitempty"`
}

func (c *Client) UpdateRun(ctx context.Context, runID, status string, stages []StageReport) error {
	return c.patchRun(ctx, runID, updateRunRequest{Status: status, Stages: stages})
}

func (c *Client) patchRun(ctx context.Context, runID string, payload interface{}) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal update run request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch,
		fmt.Sprintf("%s/api/v1/runs/%s", c.baseURL, runID), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build update run request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("update run: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("update run: unexpected status %d", resp.StatusCode)
	}
	return nil
}
