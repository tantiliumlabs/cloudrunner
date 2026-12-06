package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

// extractJSONPayload returns the actual JSON payload to parse. GitHub lets
// a webhook be configured as either "application/json" (raw JSON body) or
// "application/x-www-form-urlencoded" (its own UI default) -- in the
// latter case the body is a single urlencoded "payload=<json>" field, not
// JSON itself. Confirmed live: a webhook added via GitHub's UI without
// explicitly switching content type sends form-urlencoded, and the raw
// body was being handed straight to json.Unmarshal, failing every single
// delivery ("invalid character 'p' looking for beginning of value" --
// the 'p' of "payload="). GitLab has no such alternate mode; passing
// non-form content straight through here is a no-op for it.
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

// WebhookService turns GitHub/GitLab push webhooks into pipeline runs.
//
// engine=argo pipelines each have their own webhook secret, and a delivery
// belongs to whichever pipeline registered for that repository whose
// secret it verifies against -- a single platform-wide secret would let
// any tenant forge a push (and so a deploy) for any other tenant's
// repository. Matching argo pipelines then filter on branch and dispatch
// the run to the executor.
//
// engine=external pipelines keep the original behavior: the platform-wide
// GITHUB_WEBHOOK_SECRET / GITLAB_WEBHOOK_TOKEN (when set) and the first
// pipeline registered for the repository. They only ever record a run,
// never execute anything.
type WebhookService struct {
	githubSecret string
	gitlabToken  string
	pipeline     *PipelineService
	runs         *RunService
	repo         ports.PipelineRepository
}

// NewWebhookService creates a WebhookService.
func NewWebhookService(githubSecret, gitlabToken string, pipeline *PipelineService, runs *RunService, repo ports.PipelineRepository) *WebhookService {
	return &WebhookService{
		githubSecret: githubSecret,
		gitlabToken:  gitlabToken,
		pipeline:     pipeline,
		runs:         runs,
		repo:         repo,
	}
}

// pushEvent is the provider-independent part of a push webhook.
type pushEvent struct {
	Repository string
	Branch     string
	Commit     string
	Author     string
	Message    string
}

// HandleGitHub processes a GitHub push event. The HMAC-SHA256 signature is
// computed over the original raw body, regardless of content type.
func (s *WebhookService) HandleGitHub(ctx context.Context, signature, contentType string, body []byte) error {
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

	ev := pushEvent{
		Repository: payload.Repository.FullName,
		Branch:     strings.TrimPrefix(payload.Ref, "refs/heads/"),
		Commit:     payload.HeadCommit.ID,
		Author:     payload.HeadCommit.Author.Name,
		Message:    payload.HeadCommit.Message,
	}
	verify := func(secret string) bool { return verifyGitHubSignature(secret, signature, body) == nil }

	matched, err := s.handleArgo(ctx, ev, verify)
	if err != nil || matched {
		return err
	}

	if s.githubSecret != "" {
		if err := verifyGitHubSignature(s.githubSecret, signature, body); err != nil {
			return fmt.Errorf("invalid GitHub signature: %w", err)
		}
	}
	return s.handleExternal(ctx, ev)
}

// HandleGitLab processes a GitLab push event, authenticated by its
// X-Gitlab-Token header.
func (s *WebhookService) HandleGitLab(ctx context.Context, token, contentType string, body []byte) error {
	jsonBody, err := extractJSONPayload(contentType, body)
	if err != nil {
		return fmt.Errorf("parse GitLab payload: %w", err)
	}

	var payload struct {
		Ref      string `json:"ref"`
		UserName string `json:"user_name"`
		After    string `json:"after"`
		Commits  []struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		} `json:"commits"`
		Project struct {
			PathWithNamespace string `json:"path_with_namespace"`
		} `json:"project"`
	}
	if err := json.Unmarshal(jsonBody, &payload); err != nil {
		return fmt.Errorf("parse GitLab payload: %w", err)
	}

	ev := pushEvent{
		Repository: payload.Project.PathWithNamespace,
		Branch:     strings.TrimPrefix(payload.Ref, "refs/heads/"),
		Author:     payload.UserName,
	}
	// `after` is the pushed head; fall back to the first listed commit
	// (the original behavior) for payloads without it.
	if len(payload.Commits) > 0 {
		ev.Commit = payload.Commits[0].ID
		ev.Message = payload.Commits[0].Message
	}
	if payload.After != "" && !strings.HasPrefix(payload.After, "0000000") {
		ev.Commit = payload.After
		for _, c := range payload.Commits {
			if c.ID == payload.After {
				ev.Message = c.Message
			}
		}
	}
	verify := func(secret string) bool {
		return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(secret)) == 1
	}

	matched, err := s.handleArgo(ctx, ev, verify)
	if err != nil || matched {
		return err
	}

	if s.gitlabToken != "" && token != s.gitlabToken {
		return fmt.Errorf("invalid GitLab token")
	}
	return s.handleExternal(ctx, ev)
}

// handleArgo finds the argo pipeline (if any) this delivery is signed for
// and starts a run when the branch matches. matched=true means the
// delivery belonged to an argo pipeline (whether or not it started a run),
// so the legacy external path must not also handle it.
func (s *WebhookService) handleArgo(ctx context.Context, ev pushEvent, verify func(secret string) bool) (matched bool, err error) {
	if s.repo == nil || ev.Repository == "" {
		return false, nil
	}
	candidates, err := s.repo.ListPipelinesByRepository(ctx, ev.Repository)
	if err != nil {
		return false, fmt.Errorf("look up pipelines for %s: %w", ev.Repository, err)
	}
	for _, p := range candidates {
		if p.Engine != domain.EngineArgo || len(p.WebhookSecretEnc) == 0 {
			continue
		}
		secret, err := s.pipeline.secrets.Open(p.WebhookSecretEnc)
		if err != nil {
			slog.Error("open pipeline webhook secret", "pipeline_id", p.ID, "error", err)
			continue
		}
		if !verify(secret) {
			continue
		}

		// Ping / branch deletion / tag push: authenticated, nothing to run.
		if ev.Commit == "" || strings.HasPrefix(ev.Commit, "0000000") || !p.TriggersOnBranch(ev.Branch) {
			return true, nil
		}
		run := &domain.PipelineRun{
			PipelineID:  p.ID,
			ClusterID:   p.ClusterID,
			TriggerType: domain.TriggerPush,
			Commit:      ev.Commit,
			Branch:      ev.Branch,
			Author:      ev.Author,
			Message:     ev.Message,
			TriggeredBy: "push",
		}
		if err := s.pipeline.CreateRun(ctx, run); err != nil {
			return true, err
		}
		// A start failure is recorded on the run itself; the webhook
		// delivery still succeeded.
		_ = s.runs.Dispatch(ctx, p, run)
		return true, nil
	}
	return false, nil
}

func (s *WebhookService) handleExternal(ctx context.Context, ev pushEvent) error {
	if ev.Commit == "" {
		return nil // ignore non-push events (e.g. ping)
	}
	pipeline, err := s.pipeline.FindPipelineByRepository(ctx, ev.Repository)
	if err != nil {
		return fmt.Errorf("look up pipeline for %s: %w", ev.Repository, err)
	}
	if pipeline == nil {
		return nil // no registered pipeline for this repo -- ignore, not a failure
	}
	run := &domain.PipelineRun{
		PipelineID:  pipeline.ID,
		ClusterID:   pipeline.ClusterID,
		TriggerType: domain.TriggerPush,
		Commit:      ev.Commit,
		Branch:      ev.Branch,
		Author:      ev.Author,
		Message:     ev.Message,
	}
	return s.pipeline.CreateRun(ctx, run)
}

// verifyGitHubSignature validates the X-Hub-Signature-256 header.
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
