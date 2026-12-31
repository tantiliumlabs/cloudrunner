// Package nodesmanager is Plimsoll's client for nodes-manager's capacity
// routes: the only way Plimsoll sees a cluster.
package nodesmanager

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

	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/adapters/servicetoken"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/plimsoll/internal/ports"
)

// Client calls nodes-manager.
type Client struct {
	base  string
	token *servicetoken.Source
	http  *http.Client
}

// New returns a client for base (e.g. http://nodes-manager:8115).
func New(base, secret string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: servicetoken.New(secret), http: &http.Client{Timeout: 30 * time.Second}}
}

// Clusters lists the clusters nodes-manager can reach.
func (c *Client) Clusters(ctx context.Context) ([]domain.Cluster, error) {
	var out struct {
		Clusters []domain.Cluster `json:"clusters"`
	}
	if err := c.get(ctx, "/api/v1/capacity/clusters", &out); err != nil {
		return nil, err
	}
	return out.Clusters, nil
}

// Snapshot is one cluster's capacity now.
func (c *Client) Snapshot(ctx context.Context, cluster string) (*domain.Snapshot, error) {
	var out struct {
		Snapshot *domain.Snapshot `json:"snapshot"`
	}
	if err := c.get(ctx, "/api/v1/capacity/clusters/"+url.PathEscape(cluster)+"/snapshot", &out); err != nil {
		return nil, err
	}
	if out.Snapshot == nil {
		return nil, fmt.Errorf("nodes-manager returned no snapshot for %s", cluster)
	}
	return out.Snapshot, nil
}

// Headroom lists a cluster's placeholder sets.
func (c *Client) Headroom(ctx context.Context, cluster string) ([]domain.HeadroomSet, error) {
	var out struct {
		Headroom []domain.HeadroomSet `json:"headroom"`
	}
	if err := c.get(ctx, "/api/v1/capacity/clusters/"+url.PathEscape(cluster)+"/headroom", &out); err != nil {
		return nil, err
	}
	return out.Headroom, nil
}

// SetHeadroom sizes one pool's placeholders.
func (c *Client) SetHeadroom(ctx context.Context, cluster, kind, pool string, h domain.HeadroomChange) (*domain.HeadroomSet, error) {
	var out struct {
		Headroom *domain.HeadroomSet `json:"headroom"`
	}
	if err := c.do(ctx, http.MethodPut, poolPath(cluster, "headroom", kind, pool), h, &out); err != nil {
		return nil, err
	}
	return out.Headroom, nil
}

// RaiseNodeGroup raises a node group's desired size.
func (c *Client) RaiseNodeGroup(ctx context.Context, cluster, group string, desired int, reason string) error {
	path := "/api/v1/capacity/clusters/" + url.PathEscape(cluster) + "/nodegroups/" + url.PathEscape(group) + "/raise"
	return c.do(ctx, http.MethodPost, path, map[string]any{"desired": desired, "reason": reason}, nil)
}

func poolPath(cluster, what, kind, pool string) string {
	return "/api/v1/capacity/clusters/" + url.PathEscape(cluster) + "/" + what + "/" + url.PathEscape(kind) + "/" + url.PathEscape(pool)
}

// HoldPool keeps the pool's nodes for d.
func (c *Client) HoldPool(ctx context.Context, cluster, kind, pool string, d time.Duration, reason string) (time.Time, error) {
	var out struct {
		Until time.Time `json:"until"`
	}
	err := c.do(ctx, http.MethodPut, poolPath(cluster, "holds", kind, pool),
		map[string]any{"minutes": int(d / time.Minute), "reason": reason}, &out)
	return out.Until, err
}

// ReleasePool ends a hold.
func (c *Client) ReleasePool(ctx context.Context, cluster, kind, pool string) error {
	return c.do(ctx, http.MethodDelete, poolPath(cluster, "holds", kind, pool), nil, nil)
}

// RemoveNode starts removing one node of a group.
func (c *Client) RemoveNode(ctx context.Context, cluster, group, reason string) (*domain.Drain, error) {
	var out domain.Drain
	path := "/api/v1/capacity/clusters/" + url.PathEscape(cluster) + "/nodegroups/" + url.PathEscape(group) + "/remove-node"
	if err := c.do(ctx, http.MethodPost, path, map[string]any{"reason": reason}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Drain is one drain's state.
func (c *Client) Drain(ctx context.Context, id string) (*domain.Drain, error) {
	var out domain.Drain
	if err := c.get(ctx, "/api/v1/capacity/drains/"+url.PathEscape(id), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// do sends one request. Writes aren't retried here: the next step plans
// again from a fresh snapshot, and every write is safe to repeat.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	tok, err := c.token.Token()
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("nodes-manager %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err := fmt.Errorf("nodes-manager %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
		switch resp.StatusCode {
		case http.StatusConflict:
			return fmt.Errorf("%w: %w", ports.ErrRefused, err)
		case http.StatusNotImplemented:
			return fmt.Errorf("%w: %w", ports.ErrUnsupported, err)
		}
		return err
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
}
