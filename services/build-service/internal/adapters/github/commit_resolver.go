// Package github resolves a repository+branch's real HEAD commit before a
// Kaniko build starts, so the pipeline run reported into cicd-gateway
// (see services.BuildService.reportPipelineProgress) carries the same
// real commit SHA/message/author a tenant's own CI would send, rather
// than leaving those fields blank -- build-service itself never receives
// this information from anywhere else (the wizard only ever knows
// repo+branch, not a specific commit).
package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type HeadCommit struct {
	SHA     string
	Message string
	Author  string
}

type apiCommitResponse struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"commit"`
}

// ResolveHeadCommit calls GitHub's REST API for repository's branch tip.
// gitToken is optional -- used as-is (private repos need it; public repos
// work fine unauthenticated, just more tightly rate-limited). Best-effort:
// callers should treat a non-nil error as "couldn't resolve it this time,"
// not a build-blocking failure -- this is purely additive reporting
// metadata, not something a Kaniko build itself depends on.
func ResolveHeadCommit(ctx context.Context, repository, branch, gitToken string) (*HeadCommit, error) {
	repository = strings.TrimSuffix(repository, ".git")
	url := fmt.Sprintf("https://api.github.com/repos/%s/commits/%s", repository, branch)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if gitToken != "" {
		req.Header.Set("Authorization", "token "+gitToken)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request commit: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github api: unexpected status %d", resp.StatusCode)
	}

	var out apiCommitResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode commit response: %w", err)
	}

	// Only the summary line, matching how every other pipeline-run display
	// in this platform (cicd-gateway's own webhook-driven runs) shows
	// commit messages -- a full multi-line commit body isn't meaningful in
	// a one-line list row.
	message := out.Commit.Message
	if idx := strings.IndexByte(message, '\n'); idx >= 0 {
		message = message[:idx]
	}

	return &HeadCommit{SHA: out.SHA, Message: message, Author: out.Commit.Author.Name}, nil
}

// ResolveGitLabHeadCommit returns the SHA at the head of branch on
// gitlab.com -- the GitLab counterpart of ResolveHeadCommit, for manual
// runs of GitLab-hosted engine=argo pipelines.
func ResolveGitLabHeadCommit(ctx context.Context, repository, branch, gitToken string) (string, error) {
	project := url.PathEscape(strings.TrimSuffix(repository, ".git"))
	endpoint := fmt.Sprintf("https://gitlab.com/api/v4/projects/%s/repository/branches/%s", project, url.PathEscape(branch))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	if gitToken != "" {
		req.Header.Set("PRIVATE-TOKEN", gitToken)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request branch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gitlab api: unexpected status %d", resp.StatusCode)
	}
	var out struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode branch response: %w", err)
	}
	if out.Commit.ID == "" {
		return "", fmt.Errorf("gitlab api: branch %s has no head commit", branch)
	}
	return out.Commit.ID, nil
}
