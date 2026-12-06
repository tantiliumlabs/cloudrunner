// Package platform talks to kubeopera-api's internal routes to apply and
// verify incident fixes on tenant apps.
package platform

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

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

// Client implements ports.AppPlatform with kubeopera-api's
// /internal/v1/tenants/{tenantId}/apps/{appId}/* routes, authenticated by
// the shared INTERNAL_API_KEY.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *Client) appURL(tenantID, appID, path string) string {
	return fmt.Sprintf("%s/internal/v1/tenants/%s/apps/%s/%s", c.baseURL, url.PathEscape(tenantID), url.PathEscape(appID), path)
}

func (c *Client) do(ctx context.Context, method, u string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, u, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		msg := e.Message
		if msg == "" {
			msg = e.Error
		}
		return fmt.Errorf("kubeopera-api %s: status %d %s", path(u), resp.StatusCode, msg)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func path(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Path
	}
	return u
}

type actorBody struct {
	ActorID       string `json:"actor_id"`
	ActorEmail    string `json:"actor_email"`
	IncidentID    string `json:"incident_id"`
	RemediationID string `json:"remediation_id"`
}

type resourceSpec struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

type resources struct {
	Requests resourceSpec `json:"requests"`
	Limits   resourceSpec `json:"limits"`
}

func (c *Client) ListRevisions(ctx context.Context, tenantID, appID string) (*ports.AppRevisions, error) {
	var resp struct {
		Revisions []struct {
			Revision  int       `json:"revision"`
			Image     string    `json:"image"`
			Resources resources `json:"resources"`
			CreatedAt time.Time `json:"created_at"`
			IsCurrent bool      `json:"is_current"`
		} `json:"revisions"`
		Resources resources `json:"resources"`
		Replicas  int       `json:"replicas"`
	}
	if err := c.do(ctx, http.MethodGet, c.appURL(tenantID, appID, "revisions"), nil, &resp); err != nil {
		return nil, err
	}
	out := &ports.AppRevisions{
		MemoryLimit: resp.Resources.Limits.Memory, MemoryRequest: resp.Resources.Requests.Memory, Replicas: resp.Replicas,
	}
	for _, r := range resp.Revisions {
		out.Revisions = append(out.Revisions, ports.AppRevision{
			Revision: r.Revision, Image: r.Image, CreatedAt: r.CreatedAt, IsCurrent: r.IsCurrent,
			MemoryLimit: r.Resources.Limits.Memory, CPULimit: r.Resources.Limits.CPU,
		})
	}
	return out, nil
}

func (c *Client) Rollback(ctx context.Context, tenantID, appID string, revision int, actor ports.Actor, incidentID, remediationID string) error {
	body := struct {
		Revision int `json:"revision"`
		actorBody
	}{revision, actorBody{actor.ID, actor.Email, incidentID, remediationID}}
	return c.do(ctx, http.MethodPost, c.appURL(tenantID, appID, "rollback"), body, nil)
}

func (c *Client) SetMemory(ctx context.Context, tenantID, appID, limit, request string, actor ports.Actor, incidentID, remediationID string) (string, string, error) {
	body := struct {
		Limit   string `json:"limit"`
		Request string `json:"request,omitempty"`
		actorBody
	}{limit, request, actorBody{actor.ID, actor.Email, incidentID, remediationID}}
	var resp struct {
		PreviousLimit   string `json:"previous_limit"`
		PreviousRequest string `json:"previous_request"`
	}
	if err := c.do(ctx, http.MethodPut, c.appURL(tenantID, appID, "memory"), body, &resp); err != nil {
		return "", "", err
	}
	return resp.PreviousLimit, resp.PreviousRequest, nil
}

func (c *Client) Health(ctx context.Context, tenantID, appID string) (*ports.AppHealth, error) {
	var resp struct {
		Healthy bool     `json:"healthy"`
		Summary string   `json:"summary"`
		Ready   int      `json:"ready"`
		Desired int      `json:"desired"`
		Images  []string `json:"images"`
	}
	if err := c.do(ctx, http.MethodGet, c.appURL(tenantID, appID, "health"), nil, &resp); err != nil {
		return nil, err
	}
	return &ports.AppHealth{Healthy: resp.Healthy, Summary: resp.Summary, Ready: resp.Ready, Desired: resp.Desired, Images: resp.Images}, nil
}
