package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

// PlatformConfig is how build-service builds and deploys the platform's
// own services (pipelines of the reserved "platform" tenant).
type PlatformConfig struct {
	// ImagePrefix every platform image repository must start with,
	// e.g. "ghcr.io/tantiliumlabs/".
	ImagePrefix string
	// PushSecret is the dockerconfigjson Secret in the build namespace
	// that can push to ImagePrefix.
	PushSecret string
}

// WithPlatform enables platform pipelines: git is the platform GitHub App
// (clone tokens, gitops commits), deployments verifies rollouts.
func (s *PipelineRunService) WithPlatform(cfg PlatformConfig, git ports.PlatformGit, deployments ports.DeploymentReader) *PipelineRunService {
	s.platform = &cfg
	s.platformGit = git
	s.deployments = deployments
	return s
}

var (
	ghRepoRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	dnsNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

	buildArgNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	tagSuffixRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
)

// validatePlatform checks the platform-only parts of a start request.
// Called by validateStart for every request.
func (s *PipelineRunService) validatePlatform(req *StartRunRequest) error {
	p := &req.Pipeline
	if !p.IsPlatform() {
		if p.ImageRepo != "" {
			return fmt.Errorf("%w: only platform pipelines choose their image repository", ErrInvalidRun)
		}
		if len(p.BuildArgs) > 0 || p.TagSuffix != "" {
			return fmt.Errorf("%w: build settings are for platform pipelines only", ErrInvalidRun)
		}
		for _, e := range p.Environments {
			if e.IsGitops() {
				return fmt.Errorf("%w: gitops environments are for platform pipelines only", ErrInvalidRun)
			}
		}
		return nil
	}
	if s.platform == nil || s.platformGit == nil {
		return fmt.Errorf("%w: platform pipelines", ErrNotConfigured)
	}
	if p.Provider != "github" || !ghRepoRe.MatchString(p.Repository) {
		return fmt.Errorf("%w: platform pipelines build GitHub repositories", ErrInvalidRun)
	}
	if !strings.HasPrefix(p.ImageRepo, s.platform.ImagePrefix) || !imagePathRe.MatchString(p.ImageRepo) ||
		strings.ContainsAny(strings.TrimPrefix(p.ImageRepo, s.platform.ImagePrefix), ":@") {
		return fmt.Errorf("%w: platform image repository must be under %s", ErrInvalidRun, s.platform.ImagePrefix)
	}
	for name, value := range p.BuildArgs {
		if !buildArgNameRe.MatchString(name) || strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("%w: invalid build argument %q", ErrInvalidRun, name)
		}
	}
	if p.TagSuffix != "" && !tagSuffixRe.MatchString(p.TagSuffix) {
		return fmt.Errorf("%w: invalid tag suffix", ErrInvalidRun)
	}
	if req.ChecksOnly && len(p.Environments) > 0 {
		return fmt.Errorf("%w: a checks-only run has no environments", ErrInvalidRun)
	}
	for i := range p.Environments {
		e := &p.Environments[i]
		if !e.IsGitops() || e.Gitops == nil {
			return fmt.Errorf("%w: platform environment %q must be a gitops target", ErrInvalidRun, e.Name)
		}
		g := e.Gitops
		if g.Branch == "" {
			g.Branch = "main"
		}
		switch {
		case !ghRepoRe.MatchString(g.Repository):
			return fmt.Errorf("%w: environment %q: invalid gitops repository", ErrInvalidRun, e.Name)
		case g.Path == "" || strings.Contains(g.Path, "..") || strings.HasPrefix(g.Path, "/") || !strings.HasSuffix(g.Path, ".yaml"):
			return fmt.Errorf("%w: environment %q: gitops path must be a .yaml file in the repository", ErrInvalidRun, e.Name)
		case g.ImageName == "" || strings.ContainsAny(g.ImageName, " \n:@"):
			return fmt.Errorf("%w: environment %q: invalid image name", ErrInvalidRun, e.Name)
		case !dnsNameRe.MatchString(g.Namespace) || !dnsNameRe.MatchString(g.Deployment):
			return fmt.Errorf("%w: environment %q: invalid namespace or deployment", ErrInvalidRun, e.Name)
		}
	}
	return nil
}

// platformImageTag keeps the tags GitHub Actions used (short commit), so
// both can run side by side; pull request images are marked "pr-". suffix
// tells apart several images built from one commit ("abc1234-prod").
func platformImageTag(commit, suffix string, checksOnly bool) string {
	tag := commit[:min(7, len(commit))]
	if suffix != "" {
		tag += "-" + suffix
	}
	if checksOnly {
		return "pr-" + tag
	}
	return tag
}

// platformTokenRefresh is how often the clone tokens of waiting platform
// runs are re-minted. Installation tokens last an hour, the GitHub App
// client hands out only tokens with 40 minutes or more left, and a step
// reads the Secret when its pod is created, so every pod gets at least 20
// minutes of token, however long its workflow sat in Argo's queue.
const platformTokenRefresh = 20 * time.Minute

// RunPlatformTokenRefresh re-mints clone tokens every platformTokenRefresh
// until ctx ends. A no-op without the platform GitHub App.
func (s *PipelineRunService) RunPlatformTokenRefresh(ctx context.Context) {
	if s.platformGit == nil {
		return
	}
	ticker := time.NewTicker(platformTokenRefresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.RefreshPlatformCloneTokens(ctx)
		}
	}
}

// RefreshPlatformCloneTokens re-mints the clone token of every pipeline
// with a queued or running platform run. Runs wait in Argo's queue
// (parallelism) for longer than a token lives; without this their clone
// fails with "Authentication failed".
func (s *PipelineRunService) RefreshPlatformCloneTokens(ctx context.Context) {
	execs, err := s.repo.ListActiveExecutions(ctx, domain.PlatformTenantID)
	if err != nil {
		slog.Warn("refresh platform clone tokens: list runs failed", "error", err)
		return
	}
	done := map[string]bool{}
	for _, e := range execs {
		p := e.Spec.Pipeline
		if done[p.ID] || !p.IsPlatform() {
			continue
		}
		done[p.ID] = true
		if _, _, err := s.platformGitSecret(ctx, &p); err != nil {
			slog.Warn("refresh platform clone token failed", "pipeline_id", p.ID, "error", err)
		}
	}
	if len(done) > 0 {
		slog.Info("refreshed platform clone tokens", "pipelines", len(done))
	}
}

// platformGitSecret refreshes the pipeline's clone token from the GitHub
// App and returns the Secret's name.
func (s *PipelineRunService) platformGitSecret(ctx context.Context, p *domain.PipelineSnapshot) (string, string, error) {
	token, err := s.platformGit.InstallationToken(ctx, p.Repository)
	if err != nil {
		return "", "", fmt.Errorf("github app token for %s: %w", p.Repository, err)
	}
	if err := s.secrets.EnsurePipelineGitSecret(ctx, p.TenantID, p.ID, token); err != nil {
		return "", "", err
	}
	name, _, err := s.secrets.PipelineGitSecret(ctx, p.TenantID, p.ID)
	return name, token, err
}

// buildArgLines is the workflow's build_args parameter: one NAME=value per
// line, in a fixed order.
func buildArgLines(args map[string]string) string {
	lines := make([]string, 0, len(args))
	for name, value := range args {
		lines = append(lines, name+"="+value)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

const gitopsMaxAttempts = 4

// deployGitops pins this run's image in the environment's gitops overlay
// (Flux applies it). Refuses an image without a digest: every environment
// must run exactly the scanned bytes.
func (s *PipelineRunService) deployGitops(ctx context.Context, exec *domain.PipelineExecution, pos int, env *domain.EnvironmentSpec) (string, error) {
	if s.platformGit == nil {
		return "", fmt.Errorf("%w: platform GitHub App", ErrNotConfigured)
	}
	if exec.ImageDigest == "" {
		return "", fmt.Errorf("%w: image digest unknown, refusing to deploy an unpinned image", ErrInvalidRun)
	}
	g := env.Gitops
	pin := domain.ImagePin{Tag: exec.ImageTag, Digest: exec.ImageDigest}
	msg := fmt.Sprintf("deploy(%s): %s to %s\n\nPipeline run %s, commit %s.", exec.Spec.Pipeline.Name, exec.ImageTag, env.Name, exec.RunID, exec.Spec.Commit)

	// Looked up before the commit: an app that is switched off here keeps the
	// pin for when it's switched on, but one that disappears during the
	// deploy is a failure. If the lookup fails, assume it exists.
	absent := false
	if s.deployments != nil {
		if r, err := s.deployments.DeploymentRollout(ctx, g.Namespace, g.Deployment, g.ImageName, pin); err == nil {
			absent = r.Phase == "absent"
		}
	}

	var rec domain.GitopsDeploy
	for attempt := 1; ; attempt++ {
		content, blob, err := s.platformGit.GetFile(ctx, g.Repository, g.Path, g.Branch)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", g.Path, err)
		}
		updated, prev, err := domain.SetImagePin(content, g.ImageName, pin)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrInvalidRun, err)
		}
		rec = domain.GitopsDeploy{Previous: prev, Deployed: pin, Absent: absent}
		if updated == content {
			break // already pinned (a retried callback): nothing to commit
		}
		commit, err := s.platformGit.PutFile(ctx, g.Repository, g.Path, g.Branch, updated, blob, msg)
		if errors.Is(err, ports.ErrGitConflict) && attempt < gitopsMaxAttempts {
			continue // someone else committed the file: re-read and re-apply
		}
		if err != nil {
			return "", fmt.Errorf("commit %s: %w", g.Path, err)
		}
		rec.Commit = commit
		break
	}
	if existing, ok := exec.GitopsDeploys[pos]; ok && rec.Commit == "" {
		rec = existing // retried callback: keep the original previous pin
	}
	if exec.GitopsDeploys == nil {
		exec.GitopsDeploys = map[int]domain.GitopsDeploy{}
	}
	exec.GitopsDeploys[pos] = rec
	if err := s.repo.UpdateExecution(ctx, exec); err != nil {
		return "", fmt.Errorf("record gitops deploy: %w", err)
	}
	image := g.ImageName + ":" + pin.Tag + "@" + pin.Digest
	slog.Info("gitops deploy committed", "run_id", exec.RunID, "environment", env.Name, "path", g.Path, "image", image, "commit", rec.Commit)
	return image, nil
}

// gitopsStatus reports the rollout of this run's pin and, the first time
// it fails, puts the previous pin back (unless another deploy has moved
// the pin since: never undo someone else's change).
func (s *PipelineRunService) gitopsStatus(ctx context.Context, exec *domain.PipelineExecution, pos int, env *domain.EnvironmentSpec) (*ports.AppRollout, error) {
	rec, ok := exec.GitopsDeploys[pos]
	if !ok {
		return nil, fmt.Errorf("%w: environment %s has not been deployed by this run", ErrInvalidRun, env.Name)
	}
	if s.deployments == nil {
		return nil, fmt.Errorf("%w: deployment reader", ErrNotConfigured)
	}
	g := env.Gitops
	r, err := s.deployments.DeploymentRollout(ctx, g.Namespace, g.Deployment, g.ImageName, rec.Deployed)
	if err != nil {
		return nil, err
	}
	if r.Phase == "absent" {
		if rec.Absent {
			return &ports.AppRollout{Phase: "ready", Message: fmt.Sprintf("%s is not running in %s: the new image is pinned and starts when the app is switched on", g.Deployment, env.Name)}, nil
		}
		r.Phase = "failed"
	}
	if r.Phase != "failed" || rec.Reverted {
		return r, nil
	}
	note, err := s.revertGitops(ctx, exec, env, rec)
	if err != nil {
		slog.Error("revert gitops pin", "run_id", exec.RunID, "environment", env.Name, "error", err)
		note = "could not revert the pin: " + err.Error()
	} else {
		rec.Reverted = true
		exec.GitopsDeploys[pos] = rec
		if err := s.repo.UpdateExecution(ctx, exec); err != nil {
			slog.Error("record gitops revert", "run_id", exec.RunID, "error", err)
		}
	}
	return &ports.AppRollout{Phase: "failed", Message: r.Message + "; " + note}, nil
}

func (s *PipelineRunService) revertGitops(ctx context.Context, exec *domain.PipelineExecution, env *domain.EnvironmentSpec, rec domain.GitopsDeploy) (string, error) {
	g := env.Gitops
	if rec.Previous.Tag == "" {
		return "no previous pin to restore", nil
	}
	msg := fmt.Sprintf("revert(%s): %s failed to roll out in %s, back to %s\n\nPipeline run %s.", exec.Spec.Pipeline.Name, rec.Deployed.Tag, env.Name, rec.Previous.Tag, exec.RunID)
	for attempt := 1; ; attempt++ {
		content, blob, err := s.platformGit.GetFile(ctx, g.Repository, g.Path, g.Branch)
		if err != nil {
			return "", err
		}
		if cur, err := domain.CurrentImagePin(content, g.ImageName); err != nil || cur != rec.Deployed {
			return "pin already changed by a later deploy; left as is", nil
		}
		updated, _, err := domain.SetImagePin(content, g.ImageName, rec.Previous)
		if err != nil {
			return "", err
		}
		_, err = s.platformGit.PutFile(ctx, g.Repository, g.Path, g.Branch, updated, blob, msg)
		if errors.Is(err, ports.ErrGitConflict) && attempt < gitopsMaxAttempts {
			continue
		}
		if err != nil {
			return "", err
		}
		return "pin reverted to " + rec.Previous.Tag, nil
	}
}
