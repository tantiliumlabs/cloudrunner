package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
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
//
// Pipelines of the platform tenant may instead share platformSecret (the
// platform GitHub App's webhook secret): a monorepo carries one pipeline
// per service, and GitHub allows at most 20 webhooks per repository. Every
// pipeline a delivery verifies for is considered, each filtered by branch
// and by the files the push changed (Pipeline.Paths).
type WebhookService struct {
	githubSecret   string
	gitlabToken    string
	platformSecret string
	pipeline       *PipelineService
	runs           *RunService
	repo           ports.PipelineRepository
}

// WithPlatformSecret sets the secret platform-tenant pipelines without a
// secret of their own are verified with. Empty disables that.
func (s *WebhookService) WithPlatformSecret(secret string) *WebhookService {
	s.platformSecret = secret
	return s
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
	Changes    domain.ChangeSet
}

// webhookCommit is the per-commit file list GitHub and GitLab both send.
type webhookCommit struct {
	ID       string   `json:"id"`
	Message  string   `json:"message"`
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
}

// githubMaxCommits is the most commits a GitHub push payload lists; a
// push of more may have been cut off, so its file list can't be trusted.
const githubMaxCommits = 2048

// changedFiles collects the distinct files the listed commits touched.
func changedFiles(commits []webhookCommit) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range commits {
		for _, list := range [][]string{c.Added, c.Modified, c.Removed} {
			for _, f := range list {
				if !seen[f] {
					seen[f] = true
					out = append(out, f)
				}
			}
		}
	}
	return out
}

// HandleGitHub processes a GitHub webhook delivery. event is the
// X-GitHub-Event header: only "push" (or no header, for older callers)
// can start a run; "ping" and every other event are acknowledged and
// ignored. The HMAC-SHA256 signature is computed over the original raw
// body, regardless of content type.
func (s *WebhookService) HandleGitHub(ctx context.Context, event, signature, contentType string, body []byte) error {
	if event == "installation" || event == "installation_repositories" {
		return s.handleInstallation(ctx, signature, contentType, body)
	}
	if event == "pull_request" {
		return s.handlePullRequest(ctx, signature, contentType, body)
	}
	if event != "" && event != "push" {
		return nil
	}
	jsonBody, err := extractJSONPayload(contentType, body)
	if err != nil {
		return fmt.Errorf("parse GitHub payload: %w", err)
	}

	var payload struct {
		Ref        string          `json:"ref"`
		Created    bool            `json:"created"`
		Forced     bool            `json:"forced"`
		Commits    []webhookCommit `json:"commits"`
		HeadCommit struct {
			ID      string `json:"id"`
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
			} `json:"author"`
		} `json:"head_commit"`
		Repository struct {
			FullName      string `json:"full_name"`
			DefaultBranch string `json:"default_branch"`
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
		// A new branch lists only part of its history and a forced push
		// may have removed what it replaced: neither says what changed.
		Changes: domain.ChangeSet{
			Files: changedFiles(payload.Commits),
			Known: !payload.Created && !payload.Forced && len(payload.Commits) > 0 && len(payload.Commits) < githubMaxCommits,
		},
	}
	verify := func(secret string) bool { return verifyGitHubSignature(secret, signature, body) == nil }

	// A delivery from the platform GitHub App: a push to the default
	// branch that may have changed the pipelines file re-syncs it first,
	// so this same push already runs against the new definitions.
	platformSigned := s.platformSecret != "" && verify(s.platformSecret)
	if platformSigned && ev.Branch != "" && ev.Branch == payload.Repository.DefaultBranch &&
		ev.Commit != "" && !strings.HasPrefix(ev.Commit, "0000000") && touchesPipelineFile(ev.Changes) {
		s.syncPlatformFile(ctx, ev.Repository, ev.Commit)
	}

	matched, err := s.handleArgo(ctx, ev, verify)
	if err != nil || matched {
		return err
	}
	if platformSigned {
		// The App is installed on repositories with no platform pipelines
		// (yet): nothing to do, and not the legacy external path's to handle.
		return nil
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
		Ref               string          `json:"ref"`
		UserName          string          `json:"user_name"`
		Before            string          `json:"before"`
		After             string          `json:"after"`
		TotalCommitsCount int             `json:"total_commits_count"`
		Commits           []webhookCommit `json:"commits"`
		Project           struct {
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
	// GitLab lists at most 20 commits; the file list is complete only when
	// every pushed commit is listed and the push isn't a new branch.
	ev.Changes = domain.ChangeSet{
		Files: changedFiles(payload.Commits),
		Known: len(payload.Commits) > 0 && len(payload.Commits) == payload.TotalCommitsCount &&
			!strings.HasPrefix(payload.Before, "0000000"),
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

// handleArgo starts a run for every argo pipeline this delivery is signed
// for whose branch and path filters it matches. matched=true means the
// delivery belonged to at least one argo pipeline (whether or not it
// started a run), so the legacy external path must not also handle it.
// One pipeline failing to start doesn't stop the others.
func (s *WebhookService) handleArgo(ctx context.Context, ev pushEvent, verify func(secret string) bool) (matched bool, err error) {
	if s.repo == nil || ev.Repository == "" {
		return false, nil
	}
	candidates, err := s.repo.ListPipelinesByRepository(ctx, ev.Repository)
	if err != nil {
		return false, fmt.Errorf("look up pipelines for %s: %w", ev.Repository, err)
	}
	var errs []error
	for _, p := range candidates {
		if p.Engine != domain.EngineArgo || !s.verifiesFor(p, verify) {
			continue
		}
		matched = true

		// Ping / branch deletion / tag push: authenticated, nothing to run.
		if ev.Commit == "" || strings.HasPrefix(ev.Commit, "0000000") ||
			!p.TriggersOnBranch(ev.Branch) || !p.MatchesChanges(ev.Changes) {
			continue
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
			errs = append(errs, fmt.Errorf("pipeline %s: %w", p.ID, err))
			continue
		}
		// A start failure is recorded on the run itself; the webhook
		// delivery still succeeded.
		_ = s.runs.Dispatch(ctx, p, run)
	}
	return matched, errors.Join(errs...)
}

// verifiesFor reports whether the delivery is signed for pipeline p: with
// its own secret, or, for a platform pipeline without one, the platform
// secret.
func (s *WebhookService) verifiesFor(p *domain.Pipeline, verify func(secret string) bool) bool {
	if len(p.WebhookSecretEnc) > 0 {
		secret, err := s.pipeline.secrets.Open(p.WebhookSecretEnc)
		if err != nil {
			slog.Error("open pipeline webhook secret", "pipeline_id", p.ID, "error", err)
			return false
		}
		return verify(secret)
	}
	return p.TenantID == domain.PlatformTenantID && s.platformSecret != "" && verify(s.platformSecret)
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

// prActions are the pull_request actions that put new code up for review.
var prActions = map[string]bool{"opened": true, "synchronize": true, "reopened": true, "ready_for_review": true}

// handlePullRequest starts a check-only run (test, build, scan; never a
// deploy, see buildservice.Client.StartRun) of every argo pipeline that
// opted in with trigger event "pull_request", targets the PR's base
// branch, and whose paths the PR changes. Pull requests from forks are
// ignored: their code would run in our build cluster.
func (s *WebhookService) handlePullRequest(ctx context.Context, signature, contentType string, body []byte) error {
	jsonBody, err := extractJSONPayload(contentType, body)
	if err != nil {
		return fmt.Errorf("parse GitHub payload: %w", err)
	}
	var payload struct {
		Action      string `json:"action"`
		Number      int    `json:"number"`
		PullRequest struct {
			Title string `json:"title"`
			Draft bool   `json:"draft"`
			User  struct {
				Login string `json:"login"`
			} `json:"user"`
			Head struct {
				SHA  string `json:"sha"`
				Ref  string `json:"ref"`
				Repo struct {
					FullName string `json:"full_name"`
				} `json:"repo"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		} `json:"pull_request"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(jsonBody, &payload); err != nil {
		return fmt.Errorf("parse GitHub payload: %w", err)
	}
	pr := payload.PullRequest
	repo := payload.Repository.FullName
	if !prActions[payload.Action] || pr.Draft || pr.Head.SHA == "" || repo == "" ||
		!strings.EqualFold(pr.Head.Repo.FullName, repo) {
		return nil
	}
	if s.repo == nil {
		return nil
	}
	candidates, err := s.repo.ListPipelinesByRepository(ctx, repo)
	if err != nil {
		return fmt.Errorf("look up pipelines for %s: %w", repo, err)
	}
	verify := func(secret string) bool { return verifyGitHubSignature(secret, signature, body) == nil }

	var changes *domain.ChangeSet // fetched once, only if a pipeline needs it
	var errs []error
	started, platform := 0, false
	for _, p := range candidates {
		if p.Engine != domain.EngineArgo || !s.verifiesFor(p, verify) {
			continue
		}
		platform = platform || p.TenantID == domain.PlatformTenantID
		if !p.TriggersOnEvent(string(domain.TriggerPR)) || !p.TriggersOnBranch(pr.Base.Ref) {
			continue
		}
		if len(p.Paths) > 0 && changes == nil {
			c := s.pullRequestChanges(ctx, repo, payload.Number)
			changes = &c
		}
		if changes != nil && !p.MatchesChanges(*changes) {
			continue
		}
		if existing, err := s.repo.FindRunByCommit(ctx, p.ID, pr.Head.SHA); err == nil && existing != nil &&
			existing.TriggerType == domain.TriggerPR {
			continue // redelivery, or the same head pushed again
		}
		run := &domain.PipelineRun{
			PipelineID:  p.ID,
			ClusterID:   p.ClusterID,
			TriggerType: domain.TriggerPR,
			Commit:      pr.Head.SHA,
			Branch:      pr.Head.Ref,
			Author:      pr.User.Login,
			Message:     pr.Title,
			TriggeredBy: fmt.Sprintf("pull request #%d", payload.Number),
		}
		if err := s.pipeline.CreateRun(ctx, run); err != nil {
			errs = append(errs, fmt.Errorf("pipeline %s: %w", p.ID, err))
			continue
		}
		started++
		_ = s.runs.Dispatch(ctx, p, run)
	}
	if started == 0 && platform {
		s.pipeline.ReportNoPipelines(ctx, repo, pr.Head.SHA)
	}
	return errors.Join(errs...)
}

// pullRequestChanges lists a PR's files through the platform GitHub App;
// without it, or if the list may be truncated, the changes are unknown
// (every pipeline runs).
func (s *WebhookService) pullRequestChanges(ctx context.Context, repo string, number int) domain.ChangeSet {
	host := s.pipeline.gitHost
	if host == nil {
		return domain.ChangeSet{}
	}
	files, complete, err := host.PullRequestFiles(ctx, repo, number)
	if err != nil {
		slog.Warn("list pull request files", "repository", repo, "number", number, "error", err)
		return domain.ChangeSet{}
	}
	return domain.ChangeSet{Files: files, Known: complete}
}

// touchesPipelineFile reports whether a push may have changed the
// platform pipelines file (an unknown change set may have).
func touchesPipelineFile(c domain.ChangeSet) bool {
	if !c.Known {
		return true
	}
	for _, f := range c.Files {
		if f == domain.PipelineFilePath {
			return true
		}
	}
	return false
}

// handleInstallation syncs the pipelines file of every repository the
// platform GitHub App was just given access to (the App installed, or
// repositories added to it), so a repository whose file is already on its
// default branch needs no further push. Only the App's own deliveries count.
func (s *WebhookService) handleInstallation(ctx context.Context, signature, contentType string, body []byte) error {
	if s.platformSecret == "" || verifyGitHubSignature(s.platformSecret, signature, body) != nil {
		return nil
	}
	jsonBody, err := extractJSONPayload(contentType, body)
	if err != nil {
		return fmt.Errorf("parse GitHub payload: %w", err)
	}
	type repo struct {
		FullName string `json:"full_name"`
	}
	var payload struct {
		Action       string `json:"action"`
		Repositories []repo `json:"repositories"`       // installation
		Added        []repo `json:"repositories_added"` // installation_repositories
	}
	if err := json.Unmarshal(jsonBody, &payload); err != nil {
		return fmt.Errorf("parse GitHub payload: %w", err)
	}
	var repos []repo
	switch payload.Action {
	case "created":
		repos = payload.Repositories
	case "added":
		repos = payload.Added
	default:
		return nil
	}
	host := s.pipeline.gitHost
	if host == nil {
		return nil
	}
	for _, r := range repos {
		_, head, err := host.DefaultBranchHead(ctx, r.FullName)
		if err != nil {
			slog.Warn("sync platform pipelines on install: no default branch head", "repository", r.FullName, "error", err)
			continue
		}
		s.syncPlatformFile(ctx, r.FullName, head)
	}
	return nil
}

// syncPlatformFile applies the repository's pipelines file at commit and
// reports the outcome as the commit status "kubeopera/pipelines". A failed
// sync leaves the previous definitions in place; the push still runs.
func (s *WebhookService) syncPlatformFile(ctx context.Context, repository, commit string) {
	host := s.pipeline.gitHost
	if host == nil {
		return
	}
	res, found, err := s.pipeline.SyncPlatformFile(ctx, repository, commit)
	if !found && err == nil {
		return
	}
	status := ports.CommitStatus{Context: "kubeopera/pipelines", State: ports.CommitStateSuccess}
	if err != nil {
		slog.Error("sync platform pipelines", "repository", repository, "commit", commit, "error", err)
		status.State = ports.CommitStateFailure
		status.Description = "pipelines.yaml not applied: " + err.Error()
	} else {
		status.Description = fmt.Sprintf("pipelines.yaml applied: %d created, %d updated", len(res.Created), len(res.Updated))
		if len(res.Unlisted) > 0 {
			status.Description += fmt.Sprintf(", %d no longer listed", len(res.Unlisted))
		}
	}
	if err := host.SetCommitStatus(ctx, repository, commit, status); err != nil {
		slog.Warn("post pipelines sync status", "repository", repository, "error", err)
	}
}
