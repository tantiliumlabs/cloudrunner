// Package scaffolder is host-cluster-controller's HTTP client for the
// gitops-scaffolder service (Phase 17, Stage 4) -- the same trusted-server
// X-Api-Key pattern used throughout this monorepo for one internal service
// calling another, mirroring internal/clusterprovisioner's identical shape.
package scaffolder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

func NewClient(baseURL, apiKey string) *Client {
	return &Client{
		baseURL:    baseURL,
		apiKey:     apiKey,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// StartInput mirrors gitops-scaffolder's own StartScaffoldRequest DTO.
type StartInput struct {
	ClusterID                 string
	Slug                      string
	Domain                    string
	Region                    string
	TargetKubeconfigSecretRef string
	GitRepoURL                string
	GitCredentialSecretRef    string
	GitBranch                 string
	RegistryPullSecretRef     string
}

// ScaffoldJob mirrors the fields of gitops-scaffolder's own
// domain.ScaffoldJob this controller actually needs -- deliberately not the
// full struct, matching clusterprovisioner.ProvisionJob's identical
// reasoning.
type ScaffoldJob struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	GitOpsPath string `json:"gitops_path"`
}

// Start begins generating a HostCluster's GitOps tree and returns the new
// job's ID.
func (c *Client) Start(ctx context.Context, input StartInput) (string, error) {
	body, err := json.Marshal(map[string]interface{}{
		"cluster_id":                   input.ClusterID,
		"slug":                         input.Slug,
		"domain":                       input.Domain,
		"region":                       input.Region,
		"target_kubeconfig_secret_ref": input.TargetKubeconfigSecretRef,
		"git_repo_url":                 input.GitRepoURL,
		"git_credential_secret_ref":    input.GitCredentialSecretRef,
		"git_branch":                   input.GitBranch,
		"registry_pull_secret_ref":     input.RegistryPullSecretRef,
	})
	if err != nil {
		return "", fmt.Errorf("marshal start request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/scaffolds", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build start request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("call gitops-scaffolder: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return "", fmt.Errorf("gitops-scaffolder start returned status %d", resp.StatusCode)
	}

	var job ScaffoldJob
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		return "", fmt.Errorf("decode start response: %w", err)
	}
	return job.ID, nil
}

// GetStatus polls a scaffold job's current status/message/gitops_path.
func (c *Client) GetStatus(ctx context.Context, jobID string) (*ScaffoldJob, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/scaffolds/"+jobID, nil)
	if err != nil {
		return nil, fmt.Errorf("build status request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call gitops-scaffolder: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gitops-scaffolder status returned status %d", resp.StatusCode)
	}

	var job ScaffoldJob
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		return nil, fmt.Errorf("decode status response: %w", err)
	}
	return &job, nil
}
