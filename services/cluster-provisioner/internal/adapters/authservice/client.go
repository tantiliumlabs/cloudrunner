// Package authservice resolves a cloud_credentials row's decrypted
// plaintext from auth-service's internal, API-key-authenticated endpoint
// (see auth-service/internal/adapters/http/handlers/cloud_credential_handler.go's
// ResolveCloudCredential) -- the same trusted-server X-Api-Key pattern used
// throughout this monorepo for one service calling another's internal API
// (e.g. build-service -> cicd-gateway, kubeopera-api -> auth-service).
package authservice

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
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

func (c *Client) Resolve(ctx context.Context, credentialID string) (domain.CloudCredentialPayload, error) {
	url := fmt.Sprintf("%s/internal/cloud-credentials/%s/resolve", c.baseURL, credentialID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return domain.CloudCredentialPayload{}, fmt.Errorf("build resolve request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return domain.CloudCredentialPayload{}, fmt.Errorf("call auth-service: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return domain.CloudCredentialPayload{}, fmt.Errorf("cloud credential %s not found", credentialID)
	}
	if resp.StatusCode != http.StatusOK {
		return domain.CloudCredentialPayload{}, fmt.Errorf("auth-service resolve returned status %d", resp.StatusCode)
	}

	var body struct {
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
		RoleARN         string `json:"role_arn"`
		ExternalID      string `json:"external_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return domain.CloudCredentialPayload{}, fmt.Errorf("decode resolve response: %w", err)
	}
	return domain.CloudCredentialPayload{
		AccessKeyID:     body.AccessKeyID,
		SecretAccessKey: body.SecretAccessKey,
		RoleARN:         body.RoleARN,
		ExternalID:      body.ExternalID,
	}, nil
}
