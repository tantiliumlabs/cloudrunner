package services

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

const platformSecret = "platform-app-secret"

func (f *fixture) platformPipeline(t *testing.T, name string, paths ...string) *domain.Pipeline {
	t.Helper()
	c, err := f.pipelines.CreatePlatformPipeline(context.Background(), &domain.Pipeline{
		Engine: domain.EngineArgo, Name: name, Repository: "example/monorepo", Branch: "main",
		Provider: domain.ProviderGitHub, Paths: paths,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.WebhookSecret != "" {
		t.Fatal("a platform pipeline must not get a secret of its own")
	}
	return c.Pipeline
}

// githubPush builds a push payload; files are listed on one commit.
func githubPush(repo, extra string, files ...string) []byte {
	list := "[]"
	if len(files) > 0 {
		list = "["
		for i, f := range files {
			if i > 0 {
				list += ","
			}
			list += fmt.Sprintf("%q", f)
		}
		list += "]"
	}
	return []byte(fmt.Sprintf(`{"ref":"refs/heads/main",%s"commits":[{"id":"abc123","added":[],"modified":%s,"removed":[]}],"head_commit":{"id":"abc123","message":"m","author":{"name":"a"}},"repository":{"full_name":%q}}`, extra, list, repo))
}

func (f *fixture) startedPipelines() []string {
	var out []string
	for _, id := range f.exec.started {
		out = append(out, f.repo.runs[id].PipelineID)
	}
	sort.Strings(out)
	return out
}

func TestPlatformWebhook_MonorepoStartsOnlyChangedServices(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	auth := f.platformPipeline(t, "auth-service", "auth-service/**", "pkg/entitlements/**")
	job := f.platformPipeline(t, "job-service", "job-service/**")
	all := f.platformPipeline(t, "everything")

	body := githubPush("example/monorepo", "", "job-service/cmd/server/main.go", "README.md")
	if err := f.webhooks.HandleGitHub(context.Background(), "push", sign(platformSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
	want := []string{all.ID, job.ID}
	sort.Strings(want)
	if got := f.startedPipelines(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("started %v, want %v (auth-service %s must not run)", got, want, auth.ID)
	}
}

func TestPlatformWebhook_SharedPackageFansOut(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	auth := f.platformPipeline(t, "auth-service", "auth-service/**", "pkg/entitlements/**")
	f.platformPipeline(t, "job-service", "job-service/**")

	body := githubPush("example/monorepo", "", "pkg/entitlements/client.go")
	if err := f.webhooks.HandleGitHub(context.Background(), "push", sign(platformSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
	if got := f.startedPipelines(); len(got) != 1 || got[0] != auth.ID {
		t.Fatalf("started %v, want only auth-service", got)
	}
}

func TestPlatformWebhook_UnknownChangesStartEverything(t *testing.T) {
	for name, extra := range map[string]string{"new branch": `"created":true,`, "forced push": `"forced":true,`} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.webhooks.WithPlatformSecret(platformSecret)
			f.platformPipeline(t, "auth-service", "auth-service/**")
			f.platformPipeline(t, "job-service", "job-service/**")

			body := githubPush("example/monorepo", extra, "docs/readme.md")
			if err := f.webhooks.HandleGitHub(context.Background(), "push", sign(platformSecret, body), "application/json", body); err != nil {
				t.Fatal(err)
			}
			if len(f.exec.started) != 2 {
				t.Fatalf("started %d runs, want 2: when the changes are unknown every pipeline must run", len(f.exec.started))
			}
		})
	}
}

func TestGitHubWebhook_NonPushEventsStartNothing(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	f.platformPipeline(t, "everything")

	body := githubPush("example/monorepo", "", "x.go")
	for _, event := range []string{"ping", "pull_request", "workflow_run"} {
		if err := f.webhooks.HandleGitHub(context.Background(), event, sign(platformSecret, body), "application/json", body); err != nil {
			t.Fatalf("%s: %v", event, err)
		}
	}
	if len(f.repo.runs) != 0 {
		t.Fatal("only push events may create runs")
	}
}

func TestPlatformWebhook_SecretNeverVerifiesTenantPipelines(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	f.argoPipeline(t, "tenant-a", "acme/web")

	body := githubPush("acme/web", "", "x.go")
	_ = f.webhooks.HandleGitHub(context.Background(), "push", sign(platformSecret, body), "application/json", body)
	if len(f.repo.runs) != 0 {
		t.Fatal("the platform secret must not start a tenant's pipeline")
	}
}

func TestPlatformWebhook_DisabledWithoutSecret(t *testing.T) {
	f := newFixture(t) // no WithPlatformSecret
	f.platformPipeline(t, "everything")

	body := githubPush("example/monorepo", "", "x.go")
	_ = f.webhooks.HandleGitHub(context.Background(), "push", sign("", body), "application/json", body)
	if len(f.repo.runs) != 0 {
		t.Fatal("platform pipelines must not start when no platform secret is configured")
	}
}

func TestCreatePipeline_PlatformTenantReserved(t *testing.T) {
	f := newFixture(t)
	_, err := f.pipelines.CreatePipeline(context.Background(), domain.PlatformTenantID, &domain.Pipeline{
		Engine: domain.EngineArgo, Name: "x", Repository: "a/b", Provider: domain.ProviderGitHub,
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for the reserved tenant, got %v", err)
	}
}

func TestCreatePipeline_RejectsBadPathFilter(t *testing.T) {
	f := newFixture(t)
	_, err := f.pipelines.CreatePipeline(context.Background(), "tenant-a", &domain.Pipeline{
		Engine: domain.EngineArgo, Name: "x", Repository: "a/b", Provider: domain.ProviderGitHub,
		Paths: []string{"/abs/**"},
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}

func TestGitLabWebhook_TruncatedCommitListFailsOpen(t *testing.T) {
	f := newFixture(t)
	c, err := f.pipelines.CreatePipeline(context.Background(), "tenant-a", &domain.Pipeline{
		Engine: domain.EngineArgo, Name: "x", Repository: "acme/mono", Branch: "main",
		Provider: domain.ProviderGitLab, Paths: []string{"svc-a/**"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 25 commits pushed, 1 listed, and it touches only svc-b: the other 24
	// might touch svc-a, so the pipeline must run.
	body := []byte(`{"ref":"refs/heads/main","before":"1111111","after":"abc123","total_commits_count":25,` +
		`"commits":[{"id":"abc123","message":"m","added":[],"modified":["svc-b/x.go"],"removed":[]}],` +
		`"project":{"path_with_namespace":"acme/mono"}}`)
	if err := f.webhooks.HandleGitLab(context.Background(), c.WebhookSecret, "application/json", body); err != nil {
		t.Fatal(err)
	}
	if len(f.exec.started) != 1 {
		t.Fatalf("started %d, want 1", len(f.exec.started))
	}

	// All commits listed, none under svc-a: no run.
	f2 := newFixture(t)
	c2, _ := f2.pipelines.CreatePipeline(context.Background(), "tenant-a", &domain.Pipeline{
		Engine: domain.EngineArgo, Name: "x", Repository: "acme/mono", Branch: "main",
		Provider: domain.ProviderGitLab, Paths: []string{"svc-a/**"},
	})
	body = []byte(`{"ref":"refs/heads/main","before":"1111111","after":"abc123","total_commits_count":1,` +
		`"commits":[{"id":"abc123","message":"m","added":[],"modified":["svc-b/x.go"],"removed":[]}],` +
		`"project":{"path_with_namespace":"acme/mono"}}`)
	if err := f2.webhooks.HandleGitLab(context.Background(), c2.WebhookSecret, "application/json", body); err != nil {
		t.Fatal(err)
	}
	if len(f2.exec.started) != 0 {
		t.Fatalf("started %d, want 0", len(f2.exec.started))
	}
}
