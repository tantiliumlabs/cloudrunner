package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/adapters/cicdgateway"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/build-service/internal/core/ports"
)

// fakeGateway stands in for cicd-gateway: GET /api/v1/runs/{id} answers
// from statuses, PATCH /api/v1/runs/{id} records the body and applies its
// status.
type fakeGateway struct {
	mu       sync.Mutex
	statuses map[string]string
	patches  map[string][]map[string]any
	gets     int
}

func newFakeGateway(statuses map[string]string) (*fakeGateway, *httptest.Server) {
	g := &fakeGateway{statuses: statuses, patches: map[string][]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/runs/")
		g.mu.Lock()
		defer g.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			g.gets++
			st, ok := g.statuses[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "status": st})
		case http.MethodPatch:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			g.patches[id] = append(g.patches[id], body)
			if st, ok := body["status"].(string); ok && st != "" {
				g.statuses[id] = st
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	return g, srv
}

func (g *fakeGateway) patchesFor(id string) []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.patches[id]...)
}

type fakeBuildRepo struct {
	ports.BuildRepository
	mu     sync.Mutex
	builds []*domain.Build
}

func (r *fakeBuildRepo) ListWithPipelineRun(context.Context, time.Time) ([]*domain.Build, error) {
	return r.builds, nil
}

func (r *fakeBuildRepo) UpdateStatus(_ context.Context, id string, status domain.BuildStatus, _, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.builds {
		if b.ID == id {
			b.Status = status
		}
	}
	return nil
}

// fakeRunner reports every Job as finished with status.
type fakeRunner struct {
	ports.JobRunner
	status domain.BuildStatus
}

func (f *fakeRunner) JobStatus(context.Context, string) (domain.BuildStatus, string, error) {
	return f.status, "", nil
}

func (f *fakeRunner) StageTimestamps(context.Context, string) (domain.StageState, domain.StageState, error) {
	return domain.StageState{Status: "success"}, domain.StageState{Status: "success"}, nil
}

func (f *fakeRunner) CleanupBuild(context.Context, string) error { return nil }

func TestReconcileClosesRunOfFinishedBuild(t *testing.T) {
	finished := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	gw, srv := newFakeGateway(map[string]string{"run-stuck": "running"})
	defer srv.Close()
	repo := &fakeBuildRepo{builds: []*domain.Build{{
		ID: "b1", TenantID: "t1", Status: domain.StatusSucceeded,
		PipelineRunID: "run-stuck", JobName: "job-1", FinishedAt: &finished,
	}}}
	svc := NewBuildService(repo, nil, &fakeRunner{}, cicdgateway.NewClient(srv.URL, "key"))

	svc.ReconcilePipelineRuns(context.Background())

	p := gw.patchesFor("run-stuck")
	if len(p) != 1 {
		t.Fatalf("want 1 PATCH, got %d", len(p))
	}
	if p[0]["status"] != "success" {
		t.Errorf("status = %v, want success", p[0]["status"])
	}
	if got, _ := time.Parse(time.RFC3339, p[0]["finished_at"].(string)); !got.Equal(finished) {
		t.Errorf("finished_at = %v, want the build's own %v", p[0]["finished_at"], finished)
	}

	// Settled: the next pass neither asks nor reports again.
	gets := gw.gets
	svc.ReconcilePipelineRuns(context.Background())
	if gw.gets != gets || len(gw.patchesFor("run-stuck")) != 1 {
		t.Errorf("second pass touched a settled run (gets %d->%d)", gets, gw.gets)
	}
}

func TestReconcileLeavesTerminalRunsAlone(t *testing.T) {
	gw, srv := newFakeGateway(map[string]string{"run-done": "cancelled"})
	defer srv.Close()
	repo := &fakeBuildRepo{builds: []*domain.Build{{
		ID: "b1", TenantID: "t1", Status: domain.StatusSucceeded, PipelineRunID: "run-done",
	}}}
	svc := NewBuildService(repo, nil, &fakeRunner{}, cicdgateway.NewClient(srv.URL, "key"))

	svc.ReconcilePipelineRuns(context.Background())

	if p := gw.patchesFor("run-done"); len(p) != 0 {
		t.Errorf("a run already terminal in cicd-gateway was overwritten: %v", p)
	}
}

func TestReconcileReportsFailureReason(t *testing.T) {
	gw, srv := newFakeGateway(map[string]string{"run-f": "running"})
	defer srv.Close()
	repo := &fakeBuildRepo{builds: []*domain.Build{{
		ID: "b1", TenantID: "t1", Status: domain.StatusFailed, Error: "kaniko: push denied", PipelineRunID: "run-f",
	}}}
	svc := NewBuildService(repo, nil, &fakeRunner{}, cicdgateway.NewClient(srv.URL, "key"))

	svc.ReconcilePipelineRuns(context.Background())

	p := gw.patchesFor("run-f")
	if len(p) != 1 || p[0]["status"] != "failed" || p[0]["status_reason"] != "kaniko: push denied" {
		t.Errorf("got %v, want one failed PATCH carrying the build's error", p)
	}
}

func TestReconcileResumesWatcherForBuildInFlight(t *testing.T) {
	gw, srv := newFakeGateway(map[string]string{"run-live": "running"})
	defer srv.Close()
	repo := &fakeBuildRepo{builds: []*domain.Build{{
		ID: "b1", TenantID: "t1", Status: domain.StatusBuilding, PipelineRunID: "run-live", JobName: "job-1",
	}}}
	svc := NewBuildService(repo, nil, &fakeRunner{status: domain.StatusSucceeded}, cicdgateway.NewClient(srv.URL, "key"))

	svc.ReconcilePipelineRuns(context.Background())

	deadline := time.Now().Add(5 * time.Second)
	for {
		p := gw.patchesFor("run-live")
		if len(p) > 0 && p[len(p)-1]["status"] == "success" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("resumed watcher never reported success; patches: %v", p)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestReconcileSkipsBuildAlreadyWatched(t *testing.T) {
	gw, srv := newFakeGateway(map[string]string{"run-w": "running"})
	defer srv.Close()
	repo := &fakeBuildRepo{builds: []*domain.Build{{
		ID: "b1", TenantID: "t1", Status: domain.StatusSucceeded, PipelineRunID: "run-w",
	}}}
	svc := NewBuildService(repo, nil, &fakeRunner{}, cicdgateway.NewClient(srv.URL, "key"))
	svc.watching.Store("b1", struct{}{})

	svc.ReconcilePipelineRuns(context.Background())

	if gw.gets != 0 || len(gw.patchesFor("run-w")) != 0 {
		t.Errorf("reconciler raced a live watcher (gets=%d)", gw.gets)
	}
}

// cloneRunner reports a finished build whose clone checked out commit.
type cloneRunner struct {
	fakeRunner
	commit *domain.ClonedCommit
}

func (f *cloneRunner) StageTimestamps(context.Context, string) (domain.StageState, domain.StageState, error) {
	return domain.StageState{Status: "success", Commit: f.commit}, domain.StageState{Status: "success"}, nil
}

type commitRepo struct {
	fakeBuildRepo
	commits map[string]string
}

func (r *commitRepo) SetCommit(_ context.Context, id, commit string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commits[id] = commit
	return nil
}

// The watcher gives the run the commit the clone really checked out --
// the private-repo case where nothing could resolve it up front.
func TestWatcherReportsClonedCommit(t *testing.T) {
	gw, srv := newFakeGateway(map[string]string{"run-c": "running"})
	defer srv.Close()
	b := &domain.Build{ID: "b1", TenantID: "t1", Status: domain.StatusBuilding, PipelineRunID: "run-c", JobName: "job-1"}
	repo := &commitRepo{fakeBuildRepo: fakeBuildRepo{builds: []*domain.Build{b}}, commits: map[string]string{}}
	runner := &cloneRunner{fakeRunner: fakeRunner{status: domain.StatusSucceeded}, commit: &domain.ClonedCommit{SHA: "abc123", Author: "Ada", Message: "Sundry changes"}}
	svc := NewBuildService(repo, nil, runner, cicdgateway.NewClient(srv.URL, "key"))

	svc.watchPipelineRun(context.Background(), b, "run-c")

	var commitPatch map[string]any
	for _, p := range gw.patchesFor("run-c") {
		if p["commit"] != nil {
			commitPatch = p
		}
	}
	if commitPatch == nil || commitPatch["commit"] != "abc123" || commitPatch["author"] != "Ada" || commitPatch["message"] != "Sundry changes" {
		t.Fatalf("no commit report; patches: %v", gw.patchesFor("run-c"))
	}
	if repo.commits["b1"] != "abc123" {
		t.Errorf("build commit not persisted: %v", repo.commits)
	}
}
