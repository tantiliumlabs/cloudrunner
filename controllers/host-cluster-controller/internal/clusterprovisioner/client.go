// Package clusterprovisioner is host-cluster-controller's HTTP client for
// the cluster-provisioner service (Phase 15, Tier 2.1-2.3) -- the same
// trusted-server X-Api-Key pattern used throughout this monorepo for one
// internal service calling another (e.g. build-service -> cicd-gateway).
package clusterprovisioner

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

// StartInput mirrors cluster-provisioner's own StartProvisionRequest DTO.
type StartInput struct {
	ClusterID            string
	Topology             string
	Provider             string
	Region               string
	NodeCount            int
	InstanceType         string
	KubernetesVersion    string
	CredentialID         string
	TerraformEnvironment string
	// ControlPlaneCount is vanilla_kubeadm-only -- see ProvisioningSpec's
	// own doc comment. 0 defaults to 1 in cluster-provisioner.
	ControlPlaneCount int
}

// ProvisionJob mirrors the fields of cluster-provisioner's own
// domain.ProvisionJob that this controller actually needs -- deliberately
// not the full struct, so an unrelated field added there doesn't require a
// matching change here.
type ProvisionJob struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

// Start begins provisioning and returns the new job's ID.
func (c *Client) Start(ctx context.Context, input StartInput) (string, error) {
	body, err := json.Marshal(map[string]interface{}{
		"cluster_id":            input.ClusterID,
		"topology":              input.Topology,
		"provider":              input.Provider,
		"region":                input.Region,
		"node_count":            input.NodeCount,
		"instance_type":         input.InstanceType,
		"kubernetes_version":    input.KubernetesVersion,
		"credential_id":         input.CredentialID,
		"terraform_environment": input.TerraformEnvironment,
		"control_plane_count":   input.ControlPlaneCount,
	})
	if err != nil {
		return "", fmt.Errorf("marshal start request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/provisions", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build start request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("call cluster-provisioner: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return "", fmt.Errorf("cluster-provisioner start returned status %d", resp.StatusCode)
	}

	var job ProvisionJob
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		return "", fmt.Errorf("decode start response: %w", err)
	}
	return job.ID, nil
}

// GetStatus polls a provisioning job's current status/message.
func (c *Client) GetStatus(ctx context.Context, jobID string) (*ProvisionJob, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/provisions/"+jobID, nil)
	if err != nil {
		return nil, fmt.Errorf("build status request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call cluster-provisioner: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cluster-provisioner status returned status %d", resp.StatusCode)
	}

	var job ProvisionJob
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		return nil, fmt.Errorf("decode status response: %w", err)
	}
	return &job, nil
}

// GetKubeconfig fetches the real kubeconfig content for a succeeded job --
// only valid once GetStatus reports status=succeeded. Never cached; call
// once and hand the result straight to kube.SecretClient.StoreKubeconfig.
func (c *Client) GetKubeconfig(ctx context.Context, jobID string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/provisions/"+jobID+"/kubeconfig", nil)
	if err != nil {
		return nil, fmt.Errorf("build kubeconfig request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call cluster-provisioner: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cluster-provisioner kubeconfig returned status %d", resp.StatusCode)
	}

	var body struct {
		Kubeconfig string `json:"kubeconfig"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode kubeconfig response: %w", err)
	}
	return []byte(body.Kubeconfig), nil
}
