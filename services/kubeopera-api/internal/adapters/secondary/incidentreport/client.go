// Package incidentreport reads incident counts from incident-manager.
package incidentreport

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// Client asks as the signed-in caller, so incident-manager applies its own
// tenant checks.
type Client struct {
	baseURL string
	client  *http.Client
}

func New(baseURL string) *Client {
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), client: &http.Client{Timeout: 10 * time.Second}}
}

func (c *Client) Counts(ctx context.Context, authorization, cloudSpaceID string, from, to time.Time) (*ports.IncidentCounts, error) {
	q := url.Values{"cloud_space_id": {cloudSpaceID}, "from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/incidents/report?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", authorization)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("incident-manager returned %d", resp.StatusCode)
	}
	counts := new(ports.IncidentCounts)
	if err := json.NewDecoder(resp.Body).Decode(counts); err != nil {
		return nil, err
	}
	return counts, nil
}
