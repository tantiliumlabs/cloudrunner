package services

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

const (
	platformRunID = "aaaaaaaa-2222-3333-4444-555555555555"
	digestA       = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestOld     = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	overlayPath   = "fluxcd/apps/job-service/overlays/development/kustomization.yaml"
	jobImage      = "ghcr.io/example/job-service"
)

// fakeGit is an in-memory gitops repository with optimistic concurrency.
type fakeGit struct {
	mu        sync.Mutex
	files     map[string]string
	version   int
	commits   []string
	conflicts int // fail this many PutFiles with a conflict first
	tokens    []string
}

func (g *fakeGit) InstallationToken(ctx context.Context, repo string) (string, error) {
	g.tokens = append(g.tokens, repo)
	return "ghs_" + repo, nil
}
func (g *fakeGit) GetFile(ctx context.Context, repo, path, branch string) (string, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.files[path]
	if !ok {
		return "", "", errors.New("404")
	}
	return c, string(rune('a' + g.version)), nil
}
func (g *fakeGit) PutFile(ctx context.Context, repo, path, branch, content, blob, msg string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conflicts > 0 {
		g.conflicts--
		g.version++ // someone else committed
		return "", ports.ErrGitConflict
	}
	if blob != string(rune('a'+g.version)) {
		return "", ports.ErrGitConflict
	}
	g.version++
	g.files[path] = content
	g.commits = append(g.commits, msg)
	return "commit" + string(rune('0'+len(g.commits))), nil
}

type fakeDeployments struct {
	phase string
	asked []domain.ImagePin
}

func (d *fakeDeployments) DeploymentRollout(ctx context.Context, ns, name, image string, pin domain.ImagePin) (*ports.AppRollout, error) {
	d.asked = append(d.asked, pin)
	return &ports.AppRollout{Phase: d.phase, Message: "pods " + d.phase}, nil
}

func overlayWith(tag, digest string) string {
	return "resources:\n  - ../../base\nimages:\n  - name: " + jobImage + "\n    newTag: " + tag + "\n    digest: " + digest + "\n"
}

func platformFixture() (*runFixture, *fakeGit, *fakeDeployments) {
	f := newRunFixture()
	git := &fakeGit{files: map[string]string{overlayPath: overlayWith("0ld0000", digestOld)}}
	deps := &fakeDeployments{phase: "ready"}
	f.svc.WithPlatform(PlatformConfig{ImagePrefix: "ghcr.io/example/", PushSecret: "platform-registry-push"}, git, deps)
	return f, git, deps
}

func platformReq() StartRunRequest {
	return StartRunRequest{
		RunID: platformRunID, Commit: "abc1234def5678", Branch: "main",
		Pipeline: domain.PipelineSnapshot{
			ID: "p-job", TenantID: domain.PlatformTenantID, Name: "job-service",
			Repository: "example/monorepo", Provider: "github",
			DockerfilePath: "job-service/Dockerfile", BuildContext: "job-service",
			ImageRepo: jobImage,
			Environments: []domain.EnvironmentSpec{{
				Position: 0, Name: "dev", Target: domain.TargetGitops,
				Gitops: &domain.GitopsTarget{
					Repository: "example/gitops", Path: overlayPath, ImageName: jobImage,
					Namespace: "kubeopera-core", Deployment: "job-service",
				},
			}},
		},
	}
}

func startPlatform(t *testing.T, f *runFixture) *domain.PipelineExecution {
	t.Helper()
	if err := f.svc.Start(context.Background(), platformReq()); err != nil {
		t.Fatal(err)
	}
	exec := f.repo.m[platformRunID]
	exec.ImageDigest = digestA // as the watcher records after the build
	return exec
}

func TestPlatformStart_GhcrImageAndAppToken(t *testing.T) {
	f, git, _ := platformFixture()
	startPlatform(t, f)
	p := f.engine.submitted[0].Parameters
	for k, want := range map[string]string{
		"image_repo":       jobImage,
		"image_tag":        "abc1234",
		"push_secret_name": "platform-registry-push",
		"repo_url":         "https://github.com/example/monorepo.git",
		"env_count":        "1",
	} {
		if p[k] != want {
			t.Errorf("param %s = %q, want %q", k, p[k], want)
		}
	}
	if len(git.tokens) != 1 || git.tokens[0] != "example/monorepo" {
		t.Fatalf("clone token minted for %v", git.tokens)
	}
}

func TestPlatformStart_ChecksOnlyTag(t *testing.T) {
	f, _, _ := platformFixture()
	req := platformReq()
	req.ChecksOnly = true
	req.Pipeline.Environments = nil
	if err := f.svc.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := f.engine.submitted[0].Parameters["image_tag"]; got != "pr-abc1234" {
		t.Fatalf("image_tag = %q", got)
	}
	if got := f.engine.submitted[0].Parameters["env_count"]; got != "0" {
		t.Fatalf("env_count = %q", got)
	}
}

func TestPlatformStart_BuildSettings(t *testing.T) {
	f, _, _ := platformFixture()
	req := platformReq()
	req.Pipeline.TagSuffix = "prod"
	req.Pipeline.BuildArgs = map[string]string{"SITE_URL": "https://example.com/?a=b c", "EMPTY": ""}
	if err := f.svc.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	p := f.engine.submitted[0].Parameters
	if p["image_tag"] != "abc1234-prod" || p["build_args"] != "EMPTY=\nSITE_URL=https://example.com/?a=b c" {
		t.Fatalf("image_tag %q build_args %q", p["image_tag"], p["build_args"])
	}
}

func TestPlatformStart_NoBuildArgsParameterByDefault(t *testing.T) {
	f, _, _ := platformFixture()
	startPlatform(t, f)
	if _, ok := f.engine.submitted[0].Parameters["build_args"]; ok {
		t.Fatal("build_args must only be sent when the pipeline sets some")
	}
}

func TestTenantStart_CannotUseBuildSettings(t *testing.T) {
	for name, mutate := range map[string]func(*domain.PipelineSnapshot){
		"build args": func(p *domain.PipelineSnapshot) { p.BuildArgs = map[string]string{"A": "b"} },
		"tag suffix": func(p *domain.PipelineSnapshot) { p.TagSuffix = "prod" },
	} {
		f, _, _ := platformFixture()
		req := platformReq()
		req.Pipeline.TenantID, req.Pipeline.ImageRepo = "t1", ""
		req.Pipeline.Environments = nil
		mutate(&req.Pipeline)
		if err := f.svc.Start(context.Background(), req); !errors.Is(err, ErrInvalidRun) {
			t.Errorf("%s: want ErrInvalidRun, got %v", name, err)
		}
	}
}

func TestPlatformStart_Refusals(t *testing.T) {
	cases := map[string]func(*StartRunRequest){
		"image outside prefix":  func(r *StartRunRequest) { r.Pipeline.ImageRepo = "docker.io/evil/job" },
		"image with tag":        func(r *StartRunRequest) { r.Pipeline.ImageRepo = jobImage + ":latest" },
		"app target":            func(r *StartRunRequest) { r.Pipeline.Environments[0].Target = "" },
		"path escapes":          func(r *StartRunRequest) { r.Pipeline.Environments[0].Gitops.Path = "../x.yaml" },
		"bad namespace":         func(r *StartRunRequest) { r.Pipeline.Environments[0].Gitops.Namespace = "Kube Core" },
		"checks-only with envs": func(r *StartRunRequest) { r.ChecksOnly = true },
		"bad build arg name":    func(r *StartRunRequest) { r.Pipeline.BuildArgs = map[string]string{"A B": "x"} },
		"multi-line build arg":  func(r *StartRunRequest) { r.Pipeline.BuildArgs = map[string]string{"A": "x\nB=y"} },
		"bad tag suffix":        func(r *StartRunRequest) { r.Pipeline.TagSuffix = "Prod:1" },
		"gitlab platform":       func(r *StartRunRequest) { r.Pipeline.Provider = "gitlab" },
	}
	for name, mutate := range cases {
		f, _, _ := platformFixture()
		req := platformReq()
		mutate(&req)
		if err := f.svc.Start(context.Background(), req); !errors.Is(err, ErrInvalidRun) {
			t.Errorf("%s: want ErrInvalidRun, got %v", name, err)
		}
	}
}

func TestTenantStart_CannotUsePlatformFeatures(t *testing.T) {
	f, _, _ := platformFixture()
	req := platformReq()
	req.Pipeline.TenantID = "t1"
	if err := f.svc.Start(context.Background(), req); !errors.Is(err, ErrInvalidRun) {
		t.Fatalf("a tenant pipeline with an image repo / gitops env must be refused, got %v", err)
	}
}

func TestPlatformStart_NotConfigured(t *testing.T) {
	f := newRunFixture() // no WithPlatform
	if err := f.svc.Start(context.Background(), platformReq()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("want ErrNotConfigured, got %v", err)
	}
}

func TestGitopsDeploy_PinsDigestAndVerifies(t *testing.T) {
	f, git, deps := platformFixture()
	startPlatform(t, f)
	ctx := context.Background()

	image, err := f.svc.DeployEnvironment(ctx, platformRunID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if image != jobImage+":abc1234@"+digestA {
		t.Fatalf("image = %q", image)
	}
	if got := git.files[overlayPath]; got != overlayWith("abc1234", digestA) {
		t.Fatalf("overlay:\n%s", got)
	}
	if len(git.commits) != 1 || !strings.HasPrefix(git.commits[0], "deploy(job-service): abc1234 to dev") {
		t.Fatalf("commits = %q", git.commits)
	}
	if len(f.deployer.setImages) != 0 {
		t.Fatal("a gitops environment must not go through kubeopera-api")
	}

	r, err := f.svc.DeployStatus(ctx, platformRunID, 0)
	if err != nil || r.Phase != "ready" {
		t.Fatalf("status = %+v %v", r, err)
	}
	if deps.asked[0] != (domain.ImagePin{Tag: "abc1234", Digest: digestA}) {
		t.Fatalf("verified pin %+v", deps.asked[0])
	}

	// A retried callback commits nothing new and keeps the original previous pin.
	if _, err := f.svc.DeployEnvironment(ctx, platformRunID, 0); err != nil {
		t.Fatal(err)
	}
	if len(git.commits) != 1 || f.repo.m[platformRunID].GitopsDeploys[0].Previous.Tag != "0ld0000" {
		t.Fatalf("retry: commits %d, record %+v", len(git.commits), f.repo.m[platformRunID].GitopsDeploys[0])
	}
}

func TestGitopsDeploy_RetriesOnConflict(t *testing.T) {
	f, git, _ := platformFixture()
	startPlatform(t, f)
	git.conflicts = 2
	if _, err := f.svc.DeployEnvironment(context.Background(), platformRunID, 0); err != nil {
		t.Fatal(err)
	}
	if len(git.commits) != 1 {
		t.Fatalf("commits = %d", len(git.commits))
	}
}

func TestGitopsDeploy_RefusesWithoutDigest(t *testing.T) {
	f, git, _ := platformFixture()
	exec := startPlatform(t, f)
	exec.ImageDigest = ""
	if _, err := f.svc.DeployEnvironment(context.Background(), platformRunID, 0); !errors.Is(err, ErrInvalidRun) {
		t.Fatalf("want ErrInvalidRun, got %v", err)
	}
	if len(git.commits) != 0 {
		t.Fatal("nothing may be committed without a digest")
	}
}

func TestGitopsStatus_FailedRolloutRevertsOnce(t *testing.T) {
	f, git, deps := platformFixture()
	startPlatform(t, f)
	ctx := context.Background()
	if _, err := f.svc.DeployEnvironment(ctx, platformRunID, 0); err != nil {
		t.Fatal(err)
	}
	deps.phase = "failed"
	r, err := f.svc.DeployStatus(ctx, platformRunID, 0)
	if err != nil || r.Phase != "failed" || !strings.Contains(r.Message, "pin reverted to 0ld0000") {
		t.Fatalf("status = %+v %v", r, err)
	}
	if git.files[overlayPath] != overlayWith("0ld0000", digestOld) {
		t.Fatalf("not reverted:\n%s", git.files[overlayPath])
	}
	_, _ = f.svc.DeployStatus(ctx, platformRunID, 0)
	if len(git.commits) != 2 {
		t.Fatalf("commits = %d, want deploy + one revert", len(git.commits))
	}
}

// An app switched off in the environment keeps the new pin and passes.
func TestGitopsStatus_SwitchedOffAppKeepsThePin(t *testing.T) {
	f, git, deps := platformFixture()
	startPlatform(t, f)
	ctx := context.Background()
	deps.phase = "absent"
	if _, err := f.svc.DeployEnvironment(ctx, platformRunID, 0); err != nil {
		t.Fatal(err)
	}
	r, err := f.svc.DeployStatus(ctx, platformRunID, 0)
	if err != nil || r.Phase != "ready" || !strings.Contains(r.Message, "not running in dev") {
		t.Fatalf("status = %+v %v", r, err)
	}
	if git.files[overlayPath] != overlayWith("abc1234", digestA) || len(git.commits) != 1 {
		t.Fatalf("the pin must stay: %q\n%s", git.commits, git.files[overlayPath])
	}
}

// One that existed before the deploy and is gone after it is a failure.
func TestGitopsStatus_DeploymentGoneDuringDeployReverts(t *testing.T) {
	f, git, deps := platformFixture()
	startPlatform(t, f)
	ctx := context.Background()
	if _, err := f.svc.DeployEnvironment(ctx, platformRunID, 0); err != nil {
		t.Fatal(err)
	}
	deps.phase = "absent"
	r, err := f.svc.DeployStatus(ctx, platformRunID, 0)
	if err != nil || r.Phase != "failed" || git.files[overlayPath] != overlayWith("0ld0000", digestOld) {
		t.Fatalf("status = %+v %v\n%s", r, err, git.files[overlayPath])
	}
}

func TestGitopsStatus_NeverRevertsALaterDeploy(t *testing.T) {
	f, git, deps := platformFixture()
	startPlatform(t, f)
	ctx := context.Background()
	if _, err := f.svc.DeployEnvironment(ctx, platformRunID, 0); err != nil {
		t.Fatal(err)
	}
	later := overlayWith("1a7e000", "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	git.files[overlayPath] = later
	deps.phase = "failed"
	r, _ := f.svc.DeployStatus(ctx, platformRunID, 0)
	if git.files[overlayPath] != later || !strings.Contains(r.Message, "later deploy") {
		t.Fatalf("a later deploy was undone (msg %q)", r.Message)
	}
}

// A run queued longer than a token lives still clones: the refresher
// re-mints the token of every pipeline with a waiting run, once each.
func TestRefreshPlatformCloneTokens(t *testing.T) {
	f, git, _ := platformFixture()
	exec := startPlatform(t, f)
	git.tokens = nil

	f.svc.RefreshPlatformCloneTokens(context.Background())
	if len(git.tokens) != 1 || git.tokens[0] != "example/monorepo" {
		t.Fatalf("queued run: tokens %v", git.tokens)
	}

	exec.Status = domain.RunSuccess
	git.tokens = nil
	f.svc.RefreshPlatformCloneTokens(context.Background())
	if len(git.tokens) != 0 {
		t.Fatalf("finished run: tokens %v", git.tokens)
	}
}
