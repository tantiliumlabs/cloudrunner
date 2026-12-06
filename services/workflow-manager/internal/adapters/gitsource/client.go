// Package gitsource reads pipeline definition files from GitHub and GitLab
// over their REST APIs (no clone): the newest commit touching the file on
// the branch, and the file's content at that commit.
package gitsource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

type Client struct {
	http      *http.Client
	githubAPI string
	gitlabAPI string
}

func New() *Client {
	return &Client{http: &http.Client{Timeout: 20 * time.Second},
		githubAPI: "https://api.github.com", gitlabAPI: "https://gitlab.com/api/v4"}
}

// WithBaseURLs points the client elsewhere (tests, self-hosted GitLab).
func (c *Client) WithBaseURLs(github, gitlab string) *Client {
	if github != "" {
		c.githubAPI = strings.TrimRight(github, "/")
	}
	if gitlab != "" {
		c.gitlabAPI = strings.TrimRight(gitlab, "/")
	}
	return c
}

func (c *Client) LatestCommit(ctx context.Context, src domain.GitSource, token string) (ports.GitCommit, error) {
	switch src.Provider {
	case "github":
		q := url.Values{"sha": {src.Branch}, "path": {src.Path}, "per_page": {"1"}}
		var out []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/commits?%s", c.githubAPI, src.Repository, q.Encode()), src.Provider, token, &out); err != nil {
			return ports.GitCommit{}, err
		}
		if len(out) == 0 {
			return ports.GitCommit{}, fmt.Errorf("no commit on %s touches %s", src.Branch, src.Path)
		}
		return ports.GitCommit{SHA: out[0].SHA, Message: out[0].Commit.Message}, nil
	case "gitlab":
		q := url.Values{"ref_name": {src.Branch}, "path": {src.Path}, "per_page": {"1"}}
		var out []struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("%s/projects/%s/repository/commits?%s", c.gitlabAPI, url.PathEscape(src.Repository), q.Encode()), src.Provider, token, &out); err != nil {
			return ports.GitCommit{}, err
		}
		if len(out) == 0 {
			return ports.GitCommit{}, fmt.Errorf("no commit on %s touches %s", src.Branch, src.Path)
		}
		return ports.GitCommit{SHA: out[0].ID, Message: out[0].Message}, nil
	}
	return ports.GitCommit{}, fmt.Errorf("unsupported Git provider %q", src.Provider)
}

func (c *Client) ReadFile(ctx context.Context, src domain.GitSource, token, ref string) ([]byte, error) {
	var u string
	switch src.Provider {
	case "github":
		u = fmt.Sprintf("%s/repos/%s/contents/%s?ref=%s", c.githubAPI, src.Repository, escapePath(src.Path), url.QueryEscape(ref))
	case "gitlab":
		u = fmt.Sprintf("%s/projects/%s/repository/files/%s/raw?ref=%s", c.gitlabAPI,
			url.PathEscape(src.Repository), url.PathEscape(src.Path), url.QueryEscape(ref))
	default:
		return nil, fmt.Errorf("unsupported Git provider %q", src.Provider)
	}
	resp, err := c.do(ctx, u, src.Provider, token, "application/vnd.github.raw")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 512<<10))
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func (c *Client) getJSON(ctx context.Context, u, provider, token string, out interface{}) error {
	resp, err := c.do(ctx, u, provider, token, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (c *Client) do(ctx context.Context, u, provider, token, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if token != "" {
		if provider == "gitlab" {
			req.Header.Set("PRIVATE-TOKEN", token)
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s unreachable: %v", provider, err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusNotFound:
			return nil, fmt.Errorf("not found on %s (check the repository, branch, path and token access)", provider)
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("%s refused the token (%d)", provider, resp.StatusCode)
		}
		return nil, fmt.Errorf("%s returned %d: %s", provider, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp, nil
}
