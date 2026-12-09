// Package tenants resolves the CALLER's own Ready vCluster namespaces for
// tenant-scoped Agent Runs. Unlike observability-agent-srv's tenant
// discovery (a background poller with no per-request user identity, so it
// has to log in as a real Super-Admin-role service account and list every
// tenant's CloudSpaces), agent-runtime handles live HTTP requests carrying
// the caller's own Bearer token -- auth-service's /cloudspaces and
// kubeopera-api's /cloudspaces/{id}/vclusters are both self-scoped for a
// non-admin caller (same self-service listing the kubeopera frontend's own
// tenant-namespaces.ts relies on), so simply forwarding that token is
// enough. No service account, no login step.
package tenants

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

type Client struct {
	authServiceBaseURL  string
	kubeoperaAPIBaseURL string
	httpClient          *http.Client
}

func New(authServiceBaseURL, kubeoperaAPIBaseURL string) *Client {
	return &Client{
		authServiceBaseURL:  authServiceBaseURL,
		kubeoperaAPIBaseURL: kubeoperaAPIBaseURL,
		httpClient:          &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) Configured() bool {
	return c.authServiceBaseURL != "" && c.kubeoperaAPIBaseURL != ""
}

// AllowedNamespaces returns the set of namespaces backing the caller's own
// Ready vClusters, using the caller's own bearerToken (e.g. "Bearer xyz",
// forwarded verbatim from the incoming request's Authorization header).
func (c *Client) AllowedNamespaces(ctx context.Context, bearerToken string) (map[string]bool, error) {
	cloudSpaceIDs, err := c.listCloudSpaceIDs(ctx, bearerToken)
	if err != nil {
		return nil, fmt.Errorf("list cloudspaces: %w", err)
	}

	namespaces := map[string]bool{}
	for _, csID := range cloudSpaceIDs {
		vclusters, err := c.listVClusters(ctx, bearerToken, csID)
		if err != nil {
			// One CloudSpace's lookup failing shouldn't drop every other
			// CloudSpace's namespaces -- skip and continue, but say so.
			slog.Warn("vcluster lookup failed", "cloudspace", csID, "err", err)
			continue
		}
		for _, v := range vclusters {
			if v.Phase == "Ready" && v.Namespace != "" {
				namespaces[v.Namespace] = true
			}
		}
	}
	return namespaces, nil
}

func (c *Client) listCloudSpaceIDs(ctx context.Context, bearerToken string) ([]string, error) {
	var out struct {
		Data []struct {
			SpaceID string `json:"space_id"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, c.authServiceBaseURL+"/api/v1/cloudspaces", bearerToken, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Data))
	for _, cs := range out.Data {
		ids = append(ids, cs.SpaceID)
	}
	return ids, nil
}

type vclusterEntry struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Phase     string `json:"phase"`
}

func (c *Client) listVClusters(ctx context.Context, bearerToken, cloudSpaceID string) ([]vclusterEntry, error) {
	var raw json.RawMessage
	url := fmt.Sprintf("%s/api/v1/cloudspaces/%s/vclusters", c.kubeoperaAPIBaseURL, cloudSpaceID)
	if err := c.getJSON(ctx, url, bearerToken, &raw); err != nil {
		return nil, err
	}
	return decodeVClusterList(raw)
}

// decodeVClusterList accepts kubeopera-api's list response: a bare JSON
// array (what GET /cloudspaces/{id}/vclusters returns), or the same list
// wrapped as {"data": [...]}. Expecting only the wrapper made every lookup
// fail, so no tenant had any allowed namespace.
func decodeVClusterList(raw []byte) ([]vclusterEntry, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '[' {
		var list []vclusterEntry
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var wrapped struct {
		Data []vclusterEntry `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Data, nil
}

func (c *Client) getJSON(ctx context.Context, url, bearerToken string, out interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", bearerToken)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
