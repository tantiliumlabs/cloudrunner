// Package tenancy resolves which namespaces a tenant user owns by asking the
// services that own that data, with the user's own token.
package tenancy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// cacheTTL bounds how long a tenant keeps access to an environment after it
// is deleted, in exchange for not calling two services on every request.
const cacheTTL = 30 * time.Second

// HTTPResolver lists the caller's cloudspaces from auth-service and each
// cloudspace's environments from kubeopera-api. Only Ready environments
// count, matching the dashboard's own namespace check.
type HTTPResolver struct {
	authURL      string
	kubeoperaURL string
	client       *http.Client

	mu    sync.Mutex
	cache map[[32]byte]cached
}

type cached struct {
	namespaces []string
	expires    time.Time
}

// NewHTTPResolver takes auth-service's and kubeopera-api's base URLs (no
// /api/v1 suffix).
func NewHTTPResolver(authURL, kubeoperaURL string) *HTTPResolver {
	return &HTTPResolver{
		authURL:      strings.TrimRight(authURL, "/"),
		kubeoperaURL: strings.TrimRight(kubeoperaURL, "/"),
		client:       &http.Client{Timeout: 10 * time.Second},
		cache:        map[[32]byte]cached{},
	}
}

// AllowedNamespaces fails closed: any upstream error returns the error and
// no namespaces.
func (r *HTTPResolver) AllowedNamespaces(ctx context.Context, token string) ([]string, error) {
	key := sha256.Sum256([]byte(token))
	now := time.Now()
	r.mu.Lock()
	if c, ok := r.cache[key]; ok && now.Before(c.expires) {
		r.mu.Unlock()
		return c.namespaces, nil
	}
	r.mu.Unlock()

	var spaces struct {
		Data []struct {
			SpaceID string `json:"space_id"`
		} `json:"data"`
	}
	if err := r.getJSON(ctx, r.authURL+"/api/v1/cloudspaces", token, &spaces); err != nil {
		return nil, fmt.Errorf("list cloudspaces: %w", err)
	}

	namespaces := make([]string, 0)
	for _, s := range spaces.Data {
		if s.SpaceID == "" {
			continue
		}
		var envs []struct {
			Phase     string `json:"phase"`
			Namespace string `json:"namespace"`
		}
		u := r.kubeoperaURL + "/api/v1/cloudspaces/" + url.PathEscape(s.SpaceID) + "/vclusters"
		if err := r.getJSON(ctx, u, token, &envs); err != nil {
			return nil, fmt.Errorf("list environments of cloudspace %s: %w", s.SpaceID, err)
		}
		for _, e := range envs {
			if e.Phase == "Ready" && e.Namespace != "" {
				namespaces = append(namespaces, e.Namespace)
			}
		}
	}

	r.mu.Lock()
	for k, c := range r.cache {
		if now.After(c.expires) {
			delete(r.cache, k)
		}
	}
	r.cache[key] = cached{namespaces: namespaces, expires: now.Add(cacheTTL)}
	r.mu.Unlock()
	return namespaces, nil
}

func (r *HTTPResolver) getJSON(ctx context.Context, u, token string, out interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4<<20)).Decode(out)
}
