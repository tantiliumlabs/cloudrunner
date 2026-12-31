package services

import (
	"context"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

const pilotFile = `
version: 1
defaults:
  gitops: {repository: example/gitops}
pipelines:
  - name: content-service
    paths: [content-service/**]
    context: content-service
    image: ghcr.io/example/content-service
    environments:
      - {name: dev, path: fluxcd/apps/content-api/overlays/development/kustomization.yaml, namespace: kubeopera-admin, deployment: content-api}
  - name: job-service
    paths: [job-service/**]
    context: job-service
    image: ghcr.io/example/job-service
`

func (f *fixture) platformByName(t *testing.T) map[string]*domain.Pipeline {
	t.Helper()
	return f.platformOf(t, monorepo)
}

func (f *fixture) platformOf(t *testing.T, repository string) map[string]*domain.Pipeline {
	t.Helper()
	ps, _ := f.repo.ListPipelinesByRepository(context.Background(), repository)
	out := map[string]*domain.Pipeline{}
	for _, p := range ps {
		if p.TenantID == domain.PlatformTenantID {
			out[p.Name] = p
		}
	}
	return out
}

func TestSyncPlatformFile_CreatesThenUpdates(t *testing.T) {
	f := newFixture(t)
	host := newFakeHost()
	host.content = map[string]string{monorepo + ":" + domain.PipelineFilePath: pilotFile}
	f.pipelines.WithGitHost(host, "")
	ctx := context.Background()

	res, found, err := f.pipelines.SyncPlatformFile(ctx, monorepo, "abc")
	if err != nil || !found || len(res.Created) != 2 {
		t.Fatalf("first sync: %+v found=%v err=%v", res, found, err)
	}
	got := f.platformByName(t)
	if got["content-service"].Environments[0].GitopsBranch != "main" || got["content-service"].ImageRepo == "" {
		t.Fatalf("content-service not stored as defined: %+v", got["content-service"])
	}
	firstID := got["content-service"].ID

	// Path change for content-service, job-service dropped from the file.
	host.content[monorepo+":"+domain.PipelineFilePath] = `
version: 1
pipelines:
  - name: content-service
    paths: [content-service/**, pkg/**]
    context: content-service
    image: ghcr.io/example/content-service
`
	res, _, err = f.pipelines.SyncPlatformFile(ctx, monorepo, "def")
	if err != nil || len(res.Updated) != 1 || len(res.Created) != 0 || len(res.Unlisted) != 1 || res.Unlisted[0] != "job-service" {
		t.Fatalf("second sync: %+v err=%v", res, err)
	}
	got = f.platformByName(t)
	if got["content-service"].ID != firstID || len(got["content-service"].Paths) != 2 || len(got["content-service"].Environments) != 0 {
		t.Fatalf("content-service not updated in place: %+v", got["content-service"])
	}
	if got["job-service"] == nil {
		t.Fatal("an unlisted pipeline must be kept, not deleted")
	}
}

func TestSyncPlatformFile_InvalidChangesNothing(t *testing.T) {
	f := newFixture(t)
	host := newFakeHost()
	// The second pipeline's image is outside the platform prefix rules
	// enforced elsewhere; here: a gitops env missing its deployment.
	host.content = map[string]string{monorepo + ":" + domain.PipelineFilePath: `
version: 1
pipelines:
  - {name: a, image: ghcr.io/example/a}
  - name: b
    image: ghcr.io/example/b
    environments: [{name: dev, repository: example/gitops, path: x.yaml, namespace: ns}]
`}
	f.pipelines.WithGitHost(host, "")
	if _, _, err := f.pipelines.SyncPlatformFile(context.Background(), monorepo, "abc"); err == nil {
		t.Fatal("want a validation error")
	}
	if n := len(f.platformByName(t)); n != 0 {
		t.Fatalf("a bad file must change nothing, %d pipelines created", n)
	}
}

func TestPlatformWebhook_PushSyncsPipelinesFile(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	host := newFakeHost()
	host.content = map[string]string{monorepo + ":" + domain.PipelineFilePath: pilotFile}
	f.pipelines.WithGitHost(host, "")

	// The push adds the file and touches content-service: the new pipeline
	// is synced first, so the same push already runs it.
	body := githubPush(monorepo, "", domain.PipelineFilePath, "content-service/main.go")
	body = []byte(string(body[:len(body)-2]) + `,"default_branch":"main"}}`)
	if err := f.webhooks.HandleGitHub(context.Background(), "push", sign(platformSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
	got := f.platformByName(t)
	if len(got) != 2 {
		t.Fatalf("want 2 synced pipelines, got %d", len(got))
	}
	if s := host.waitStatus(t, "kubeopera/pipelines", "success"); s.Description == "" {
		t.Fatal("sync status needs a description")
	}
	if started := f.startedPipelines(); len(started) != 1 || started[0] != got["content-service"].ID {
		t.Fatalf("started %v, want only content-service", started)
	}
}

func TestPlatformWebhook_RepoWithoutPipelinesIsAcknowledged(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	f.webhooks.githubSecret = "legacy-secret"
	body := githubPush("example/other", "", "README.md")
	if err := f.webhooks.HandleGitHub(context.Background(), "push", sign(platformSecret, body), "application/json", body); err != nil {
		t.Fatalf("a platform App delivery for a repo with no pipelines must not fail: %v", err)
	}
}

// A public repository's pipelines.yaml names no gitops repository: its
// environments deploy through the server's default. One that names its own
// keeps it.
func TestSyncPlatformFile_DefaultGitopsRepository(t *testing.T) {
	f := newFixture(t)
	host := newFakeHost()
	host.content = map[string]string{"example/docs:" + domain.PipelineFilePath: `
version: 1
pipelines:
  - name: kubeopera-docs
    paths: [docs/**]
    image: ghcr.io/example/docs
    environments:
      - {name: dev, path: fluxcd/apps/kubeopera-docs/overlays/development/kustomization.yaml, namespace: kubeopera-core, deployment: kubeopera-docs}
  - name: other
    paths: [other/**]
    image: ghcr.io/example/other
    environments:
      - {name: dev, repository: example/elsewhere, path: a/kustomization.yaml, namespace: ns, deployment: other}
`}
	f.pipelines.WithGitHost(host, "").WithDefaultGitopsRepository("example/gitops")

	if _, _, err := f.pipelines.SyncPlatformFile(context.Background(), "example/docs", "abc"); err != nil {
		t.Fatal(err)
	}
	got := f.platformOf(t, "example/docs")
	if r := got["kubeopera-docs"].Environments[0].GitopsRepository; r != "example/gitops" {
		t.Fatalf("default not applied: %q", r)
	}
	if r := got["other"].Environments[0].GitopsRepository; r != "example/elsewhere" {
		t.Fatalf("named repository overridden: %q", r)
	}
}

// Without a default, an environment with no gitops repository is refused.
func TestSyncPlatformFile_NoGitopsRepositoryRefused(t *testing.T) {
	f := newFixture(t)
	host := newFakeHost()
	host.content = map[string]string{"example/docs:" + domain.PipelineFilePath: `
version: 1
pipelines:
  - name: kubeopera-docs
    paths: [docs/**]
    image: ghcr.io/example/docs
    environments:
      - {name: dev, path: a/kustomization.yaml, namespace: ns, deployment: d}
`}
	f.pipelines.WithGitHost(host, "")
	if _, _, err := f.pipelines.SyncPlatformFile(context.Background(), "example/docs", "abc"); err == nil {
		t.Fatal("want an error without a gitops repository")
	}
}

// Adding a repository to the platform App syncs the pipelines file already
// on its default branch: no further push is needed.
func TestPlatformWebhook_RepositoryAddedSyncs(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	host := newFakeHost()
	host.content = map[string]string{monorepo + ":" + domain.PipelineFilePath: pilotFile}
	f.pipelines.WithGitHost(host, "")

	body := []byte(`{"action":"added","repositories_added":[{"full_name":"` + monorepo + `"}]}`)
	if err := f.webhooks.HandleGitHub(context.Background(), "installation_repositories", sign(platformSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
	if got := f.platformByName(t); len(got) != 2 {
		t.Fatalf("want 2 synced pipelines, got %d", len(got))
	}
	host.waitStatus(t, "kubeopera/pipelines", "success")
	if started := f.startedPipelines(); len(started) != 0 {
		t.Fatalf("an install must not start runs, started %v", started)
	}
}

// Installation events not signed by the platform App, and removals, change
// nothing.
func TestPlatformWebhook_InstallationIgnored(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	host := newFakeHost()
	host.content = map[string]string{monorepo + ":" + domain.PipelineFilePath: pilotFile}
	f.pipelines.WithGitHost(host, "")

	added := []byte(`{"action":"added","repositories_added":[{"full_name":"` + monorepo + `"}]}`)
	removed := []byte(`{"action":"removed","repositories_removed":[{"full_name":"` + monorepo + `"}]}`)
	for _, c := range []struct {
		sig  string
		body []byte
	}{{sign("someone-else", added), added}, {sign(platformSecret, removed), removed}} {
		if err := f.webhooks.HandleGitHub(context.Background(), "installation_repositories", c.sig, "application/json", c.body); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.platformByName(t); len(got) != 0 {
		t.Fatalf("want nothing synced, got %d", len(got))
	}
}

// Build settings reach the stored pipeline, and are cleared when the file
// drops them.
func TestSyncPlatformFile_BuildSettings(t *testing.T) {
	f := newFixture(t)
	host := newFakeHost()
	f.pipelines.WithGitHost(host, "")
	ctx := context.Background()
	key := monorepo + ":" + domain.PipelineFilePath

	host.content = map[string]string{key: `
version: 1
pipelines:
  - name: web-prod
    image: ghcr.io/example/web
    build:
      tag_suffix: prod
      args: {SITE_URL: "https://example.com", EMPTY: ""}
`}
	if _, _, err := f.pipelines.SyncPlatformFile(ctx, monorepo, "abc"); err != nil {
		t.Fatal(err)
	}
	p := f.platformByName(t)["web-prod"]
	if p.TagSuffix != "prod" || len(p.BuildArgs) != 2 || p.BuildArgs["SITE_URL"] != "https://example.com" {
		t.Fatalf("stored %q %v", p.TagSuffix, p.BuildArgs)
	}

	host.content[key] = "version: 1\npipelines:\n  - {name: web-prod, image: ghcr.io/example/web}\n"
	if _, _, err := f.pipelines.SyncPlatformFile(ctx, monorepo, "def"); err != nil {
		t.Fatal(err)
	}
	p = f.platformByName(t)["web-prod"]
	if p.TagSuffix != "" || p.BuildArgs == nil || len(p.BuildArgs) != 0 {
		t.Fatalf("not cleared: %q %v", p.TagSuffix, p.BuildArgs)
	}

	for name, build := range map[string]string{
		"bad name":   `{args: {"A B": x}}`,
		"multi-line": `{args: {A: "x\nB=y"}}`,
		"bad suffix": `{tag_suffix: "Prod:1"}`,
	} {
		host.content[key] = "version: 1\npipelines:\n  - {name: web-prod, image: ghcr.io/example/web, build: " + build + "}\n"
		if _, _, err := f.pipelines.SyncPlatformFile(ctx, monorepo, "ghi"); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestValidateArgoPipeline_TenantBuildSettingsRefused(t *testing.T) {
	p := &domain.Pipeline{TenantID: "t1", Repository: "o/r", Provider: domain.ProviderGitHub, TagSuffix: "prod"}
	if err := validateArgoPipeline(p); err == nil {
		t.Fatal("tenant pipelines must not set build settings")
	}
}
