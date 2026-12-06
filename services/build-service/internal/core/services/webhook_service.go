package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// extractJSONPayload mirrors cicd-gateway's helper of the same name
// exactly -- GitHub's webhook UI defaults to
// application/x-www-form-urlencoded (a "payload=<json>" form field), not
// raw JSON.
func extractJSONPayload(contentType string, body []byte) ([]byte, error) {
	if strings.HasPrefix(contentType, "application/x-www-form-urlencoded") {
		values, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, fmt.Errorf("parse form-urlencoded body: %w", err)
		}
		return []byte(values.Get("payload")), nil
	}
	return body, nil
}

// WebhookService parses incoming GitHub/GitLab push webhooks and triggers
// a build for any registered BuildConfig matching the pushed
// repository+branch.
type WebhookService struct {
	githubSecret string
	gitlabToken  string
	build        *BuildService
}

func NewWebhookService(githubSecret, gitlabToken string, build *BuildService) *WebhookService {
	return &WebhookService{githubSecret: githubSecret, gitlabToken: gitlabToken, build: build}
}

// HandleGitHub verifies the HMAC-SHA256 signature (over the original raw
// body) and processes a GitHub push event.
func (s *WebhookService) HandleGitHub(ctx context.Context, signature, contentType string, body []byte) error {
	if s.githubSecret != "" {
		if err := verifyGitHubSignature(s.githubSecret, signature, body); err != nil {
			return fmt.Errorf("invalid GitHub signature: %w", err)
		}
	}

	jsonBody, err := extractJSONPayload(contentType, body)
	if err != nil {
		return fmt.Errorf("parse GitHub payload: %w", err)
	}

	var payload struct {
		Ref        string `json:"ref"`
		HeadCommit struct {
			ID      string `json:"id"`
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
			} `json:"author"`
		} `json:"head_commit"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(jsonBody, &payload); err != nil {
		return fmt.Errorf("parse GitHub payload: %w", err)
	}
	if payload.HeadCommit.ID == "" {
		return nil // ignore non-push events (e.g. ping)
	}

	branch := strings.TrimPrefix(payload.Ref, "refs/heads/")
	cfg, err := s.build.FindBuildConfigByRepository(ctx, payload.Repository.FullName, branch)
	if err != nil {
		return fmt.Errorf("look up build config for %s: %w", payload.Repository.FullName, err)
	}
	if cfg == nil {
		return nil // no registered config for this repo+branch -- ignore, not a failure
	}

	hc := payload.HeadCommit
	_, err = s.build.CreateBuildFromConfig(ctx, cfg, hc.ID, hc.Author.Name, hc.Message)
	return err
}

// HandleGitLab verifies the X-Gitlab-Token header and processes a GitLab push event.
func (s *WebhookService) HandleGitLab(ctx context.Context, token, contentType string, body []byte) error {
	if s.gitlabToken != "" && token != s.gitlabToken {
		return fmt.Errorf("invalid GitLab token")
	}

	jsonBody, err := extractJSONPayload(contentType, body)
	if err != nil {
		return fmt.Errorf("parse GitLab payload: %w", err)
	}

	var payload struct {
		Ref         string         `json:"ref"`
		CheckoutSHA string         `json:"checkout_sha"`
		Commits     []gitlabCommit `json:"commits"`
		Project     struct {
			PathWithNamespace string `json:"path_with_namespace"`
		} `json:"project"`
	}
	if err := json.Unmarshal(jsonBody, &payload); err != nil {
		return fmt.Errorf("parse GitLab payload: %w", err)
	}
	if len(payload.Commits) == 0 {
		return nil
	}

	branch := strings.TrimPrefix(payload.Ref, "refs/heads/")
	cfg, err := s.build.FindBuildConfigByRepository(ctx, payload.Project.PathWithNamespace, branch)
	if err != nil {
		return fmt.Errorf("look up build config for %s: %w", payload.Project.PathWithNamespace, err)
	}
	if cfg == nil {
		return nil
	}

	head := gitlabHeadCommit(payload.CheckoutSHA, payload.Commits)
	_, err = s.build.CreateBuildFromConfig(ctx, cfg, head.ID, head.Author.Name, head.Message)
	return err
}

type gitlabCommit struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	Author  struct {
		Name string `json:"name"`
	} `json:"author"`
}

// gitlabHeadCommit picks the pushed branch's new head. GitLab lists a
// push's commits oldest first, so commits[0] (used before) was the oldest
// one; checkout_sha names the head, and the last commit is the fallback.
func gitlabHeadCommit(checkoutSHA string, commits []gitlabCommit) gitlabCommit {
	for _, c := range commits {
		if checkoutSHA != "" && c.ID == checkoutSHA {
			return c
		}
	}
	head := commits[len(commits)-1]
	if checkoutSHA != "" {
		// checkout_sha not among the listed commits (GitLab caps the list
		// at 20): build the right commit even without its details.
		return gitlabCommit{ID: checkoutSHA}
	}
	return head
}

func verifyGitHubSignature(secret, signature string, body []byte) error {
	sig := strings.TrimPrefix(signature, "sha256=")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}
