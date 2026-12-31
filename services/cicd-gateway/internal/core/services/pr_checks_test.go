package services

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

type fakeHost struct {
	mu       sync.Mutex
	files    []string
	complete bool
	fileErr  error
	calls    int
	statuses map[string]ports.CommitStatus // context -> latest
	content  map[string]string             // "repo:path" -> file
}

func newFakeHost(files ...string) *fakeHost {
	return &fakeHost{files: files, complete: true, statuses: map[string]ports.CommitStatus{}}
}

func (h *fakeHost) PullRequestFiles(ctx context.Context, repo string, n int) ([]string, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	return h.files, h.complete, h.fileErr
}

func (h *fakeHost) SetCommitStatus(ctx context.Context, repo, sha string, s ports.CommitStatus) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.statuses[s.Context] = s
	return nil
}

func (h *fakeHost) DefaultBranchHead(ctx context.Context, repo string) (string, string, error) {
	return "main", "head0000000000000000000000000000000000000", nil
}

func (h *fakeHost) GetFile(ctx context.Context, repo, path, ref string) ([]byte, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, ok := h.content[repo+":"+path]
	return []byte(c), ok, nil
}

// waitStatus waits for the background poster to settle on a state.
func (h *fakeHost) waitStatus(t *testing.T, context, state string) ports.CommitStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		s, ok := h.statuses[context]
		h.mu.Unlock()
		if ok && s.State == state {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t.Fatalf("status %s never became %s (last: %+v)", context, state, h.statuses[context])
	return ports.CommitStatus{}
}

const monorepo = "example/monorepo"

func (f *fixture) prPipeline(t *testing.T, name string, paths ...string) *domain.Pipeline {
	t.Helper()
	c, err := f.pipelines.CreatePlatformPipeline(context.Background(), &domain.Pipeline{
		Engine: domain.EngineArgo, Name: name, Repository: monorepo, Branch: "main",
		Provider: domain.ProviderGitHub, Paths: paths, TriggerEvents: []string{"push", "pull_request"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c.Pipeline
}

func prBody(action, headRepo string, draft bool) []byte {
	return []byte(fmt.Sprintf(`{"action":%q,"number":7,"pull_request":{"title":"Fix","draft":%v,"user":{"login":"dev"},`+
		`"head":{"sha":"feedbeef","ref":"fix/x","repo":{"full_name":%q}},"base":{"ref":"main"}},"repository":{"full_name":%q}}`,
		action, draft, headRepo, monorepo))
}

func (f *fixture) deliverPR(t *testing.T, body []byte) {
	t.Helper()
	if err := f.webhooks.HandleGitHub(context.Background(), "pull_request", sign(platformSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
}

func TestPullRequest_ChecksOnlyChangedServices(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	host := newFakeHost("job-service/x.go")
	f.pipelines.WithGitHost(host, "")
	job := f.prPipeline(t, "job-service", "job-service/**")
	f.prPipeline(t, "auth-service", "auth-service/**")

	f.deliverPR(t, prBody("synchronize", monorepo, false))

	if got := f.startedPipelines(); len(got) != 1 || got[0] != job.ID {
		t.Fatalf("started %v, want only job-service", got)
	}
	run := f.repo.runs[f.exec.started[0]]
	if run.TriggerType != domain.TriggerPR || run.Commit != "feedbeef" || run.Branch != "fix/x" {
		t.Fatalf("run = %+v, want a pull_request run of the head commit", run)
	}
	if host.calls != 1 {
		t.Fatalf("PR files fetched %d times, want once per delivery", host.calls)
	}
}

func TestPullRequest_OnlyOptedInPipelines(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	f.platformPipeline(t, "push-only") // TriggerEvents not set

	f.deliverPR(t, prBody("opened", monorepo, false))
	if len(f.repo.runs) != 0 {
		t.Fatal("a pipeline without the pull_request trigger must not run for a PR")
	}
}

func TestPullRequest_IgnoredCases(t *testing.T) {
	for name, body := range map[string][]byte{
		"fork":   prBody("opened", "someone/monorepo", false),
		"draft":  prBody("opened", monorepo, true),
		"closed": prBody("closed", monorepo, false),
		"label":  prBody("labeled", monorepo, false),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.webhooks.WithPlatformSecret(platformSecret)
			f.prPipeline(t, "everything")
			f.deliverPR(t, body)
			if len(f.repo.runs) != 0 {
				t.Fatalf("%s: no run expected", name)
			}
		})
	}
}

func TestPullRequest_RedeliveryStartsNoSecondRun(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	f.prPipeline(t, "everything")
	f.deliverPR(t, prBody("opened", monorepo, false))
	f.deliverPR(t, prBody("reopened", monorepo, false))
	if len(f.repo.runs) != 1 {
		t.Fatalf("%d runs for one head commit, want 1", len(f.repo.runs))
	}
}

func TestPullRequest_FilesUnavailableRunsEverything(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	host := newFakeHost()
	host.fileErr = fmt.Errorf("github down")
	f.pipelines.WithGitHost(host, "")
	f.prPipeline(t, "job-service", "job-service/**")
	f.prPipeline(t, "auth-service", "auth-service/**")

	f.deliverPR(t, prBody("opened", monorepo, false))
	if len(f.exec.started) != 2 {
		t.Fatalf("started %d, want 2 when the file list can't be read", len(f.exec.started))
	}
}

func TestPullRequest_NothingChangedReportsSuccess(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	host := newFakeHost("docs/readme.md")
	f.pipelines.WithGitHost(host, "")
	f.prPipeline(t, "job-service", "job-service/**")

	f.deliverPR(t, prBody("opened", monorepo, false))
	if len(f.repo.runs) != 0 {
		t.Fatal("no run expected")
	}
	host.waitStatus(t, AggregateStatusContext, ports.CommitStateSuccess)
}

func TestCommitStatus_PerPipelineAndAggregate(t *testing.T) {
	f := newFixture(t)
	f.webhooks.WithPlatformSecret(platformSecret)
	host := newFakeHost("job-service/x.go", "auth-service/y.go")
	f.pipelines.WithGitHost(host, "https://symphony.example/ci/runs/{run_id}")
	f.prPipeline(t, "job-service", "job-service/**")
	f.prPipeline(t, "auth-service", "auth-service/**")
	ctx := context.Background()

	f.deliverPR(t, prBody("opened", monorepo, false))
	host.waitStatus(t, AggregateStatusContext, ports.CommitStatePending)
	st := host.waitStatus(t, "kubeopera/job-service", ports.CommitStatePending)
	if st.TargetURL == "" || st.TargetURL[len(st.TargetURL)-5:] == "{run_id}"[3:] {
		t.Fatalf("target URL not filled in: %q", st.TargetURL)
	}

	var jobRun, authRun string
	for id, r := range f.repo.runs {
		if f.repo.pipelines[r.PipelineID].Name == "job-service" {
			jobRun = id
		} else {
			authRun = id
		}
	}
	_ = f.pipelines.UpdateRun(ctx, jobRun, domain.RunUpdate{Status: domain.StatusSuccess})
	host.waitStatus(t, "kubeopera/job-service", ports.CommitStateSuccess)
	host.waitStatus(t, AggregateStatusContext, ports.CommitStatePending) // auth still running

	_ = f.pipelines.UpdateRun(ctx, authRun, domain.RunUpdate{Status: domain.StatusFailed, StatusReason: "tests failed"})
	host.waitStatus(t, "kubeopera/auth-service", ports.CommitStateFailure)
	agg := host.waitStatus(t, AggregateStatusContext, ports.CommitStateFailure)
	if agg.Description != "1 of 2 services failed" {
		t.Fatalf("aggregate description %q", agg.Description)
	}
}

func TestCommitStatus_NeverForTenantPipelines(t *testing.T) {
	f := newFixture(t)
	host := newFakeHost()
	f.pipelines.WithGitHost(host, "")
	c := f.argoPipeline(t, "tenant-a", "acme/web")
	body := pushBody("acme/web", "main", "abc123")
	if err := f.webhooks.HandleGitHub(context.Background(), "push", sign(c.WebhookSecret, body), "application/json", body); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.statuses) != 0 {
		t.Fatalf("posted %v for a tenant repository", host.statuses)
	}
}
