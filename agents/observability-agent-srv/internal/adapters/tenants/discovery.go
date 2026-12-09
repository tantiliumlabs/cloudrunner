// Package tenants discovers every tenant's Ready vCluster + host namespace
// so observability-agent-srv can collect per-tenant telemetry instead of
// only the host cluster's. There is no service-to-service auth bypass in
// auth-service today -- its unscoped CloudSpace listing requires a real
// DB-validated Bearer token whose Roles include "Super Admin", not an API
// key or a locally-signed shared-secret token (confirmed by reading
// auth-service's middleware directly) -- so this logs in as a real
// Super-Admin-role account, same as any other user.
//
// The token is cached and reused across refresh cycles rather than
// re-authenticating every time (a real bug live-caught: re-logging in on
// every 5-minute RefreshTargets tick tripped auth-service's own login rate
// limiter -- 10 attempts per 15-minute window, keyed by email -- and, since
// that window's TTL resets on every increment, a steady one-call-per-cycle
// caller never gave it a chance to expire, so every login attempt failed
// with 429 indefinitely). auth-service's own access tokens are minted with
// a fixed 24h expiry (see auth-service's GenerateToken); this refreshes
// proactively well before that.
package tenants

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// errUnauthorized signals a 401/403 from auth-service or kubeopera-api --
// distinct from other failures because it's the one case worth invalidating
// the cached token and retrying once, rather than just giving up for this
// cycle (see DiscoverTargets).
var errUnauthorized = errors.New("unauthorized")

// tokenRefreshMargin is how far ahead of the token's assumed 24h expiry to
// proactively re-authenticate -- comfortably early, but still only once
// roughly per day rather than once per discovery cycle.
const tokenRefreshMargin = 23 * time.Hour

// defaultAppID matches kubeopera's own "Kubeopera" app row -- the same
// fallback the frontend uses when NEXT_PUBLIC_AUTH_APP_ID isn't set.
const defaultAppID = "055b4c02-005e-4036-a4b3-7ab1eaccc840"

// TenantTarget is one tenant's Ready vCluster, identified by its host
// namespace on the shared host cluster.
type TenantTarget struct {
	CloudSpaceID string
	VClusterName string
	Namespace    string
}

type Client struct {
	authServiceBaseURL  string
	kubeoperaAPIBaseURL string
	login               string
	password            string
	appID               string
	httpClient          *http.Client

	mu             sync.Mutex
	cachedToken    string
	cachedTokenExp time.Time
}

func New(authServiceBaseURL, kubeoperaAPIBaseURL, login, password, appID string) *Client {
	if appID == "" {
		appID = defaultAppID
	}
	return &Client{
		authServiceBaseURL:  authServiceBaseURL,
		kubeoperaAPIBaseURL: kubeoperaAPIBaseURL,
		login:               login,
		password:            password,
		appID:               appID,
		httpClient:          &http.Client{Timeout: 15 * time.Second},
	}
}

// Configured reports whether enough env-driven config is present to attempt
// discovery at all -- callers should skip discovery entirely (not error)
// when this is false, e.g. before the system account is provisioned.
func (c *Client) Configured() bool {
	return c.authServiceBaseURL != "" && c.kubeoperaAPIBaseURL != "" && c.login != "" && c.password != ""
}

// token returns a cached access token when one is still fresh, otherwise
// logs in once and caches the result. Safe for the single-goroutine caller
// this has today (RefreshTargets' own ticker); the mutex is cheap insurance
// against that assumption changing later, not a sign of real concurrent use.
func (c *Client) token(ctx context.Context, forceRefresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !forceRefresh && c.cachedToken != "" && time.Now().Before(c.cachedTokenExp) {
		return c.cachedToken, nil
	}

	tok, err := c.authenticate(ctx)
	if err != nil {
		return "", err
	}
	c.cachedToken = tok
	c.cachedTokenExp = time.Now().Add(tokenRefreshMargin)
	return tok, nil
}

// invalidateToken drops the cached token -- called when a downstream 401/403
// suggests it's gone stale for a reason other than our own 24h assumption
// (e.g. revoked, auth-service restarted with a new signing key).
func (c *Client) invalidateToken() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cachedToken = ""
}

func (c *Client) authenticate(ctx context.Context) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"email":    c.login,
		"password": c.password,
		"app_id":   c.appID,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.authServiceBaseURL+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("login request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("login: status %d", resp.StatusCode)
	}

	var out struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode login response: %w", err)
	}
	if out.Data.AccessToken == "" {
		return "", fmt.Errorf("login response had no access_token")
	}
	return out.Data.AccessToken, nil
}

// DiscoverTargets returns one TenantTarget per Ready vCluster across every
// tenant's CloudSpaces.
func (c *Client) DiscoverTargets(ctx context.Context) ([]TenantTarget, error) {
	token, err := c.token(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("authenticate: %w", err)
	}

	cloudSpaceIDs, err := c.listCloudSpaceIDs(ctx, token)
	if errors.Is(err, errUnauthorized) {
		// The cached token was rejected -- invalidate it and retry once
		// with a fresh login, rather than waiting out the rest of its
		// assumed 23h lifetime failing every cycle in between.
		c.invalidateToken()
		token, err = c.token(ctx, true)
		if err != nil {
			return nil, fmt.Errorf("re-authenticate: %w", err)
		}
		cloudSpaceIDs, err = c.listCloudSpaceIDs(ctx, token)
	}
	if err != nil {
		return nil, fmt.Errorf("list cloudspaces: %w", err)
	}

	var targets []TenantTarget
	for _, csID := range cloudSpaceIDs {
		vclusters, err := c.listVClusters(ctx, token, csID)
		if err != nil {
			// One tenant's lookup failing shouldn't drop every other
			// tenant's targets -- skip and continue, but say so.
			slog.Warn("vcluster lookup failed", "cloudspace", csID, "err", err)
			continue
		}
		for _, v := range vclusters {
			if v.Phase == "Ready" && v.Namespace != "" {
				targets = append(targets, TenantTarget{CloudSpaceID: csID, VClusterName: v.Name, Namespace: v.Namespace})
			}
		}
	}
	return targets, nil
}

func (c *Client) listCloudSpaceIDs(ctx context.Context, token string) ([]string, error) {
	var out struct {
		Data []struct {
			SpaceID string `json:"space_id"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, c.authServiceBaseURL+"/api/v1/cloudspaces", token, &out); err != nil {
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

func (c *Client) listVClusters(ctx context.Context, token, cloudSpaceID string) ([]vclusterEntry, error) {
	var raw json.RawMessage
	url := fmt.Sprintf("%s/api/v1/cloudspaces/%s/vclusters", c.kubeoperaAPIBaseURL, cloudSpaceID)
	if err := c.getJSON(ctx, url, token, &raw); err != nil {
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

func (c *Client) getJSON(ctx context.Context, url, token string, out interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errUnauthorized
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
