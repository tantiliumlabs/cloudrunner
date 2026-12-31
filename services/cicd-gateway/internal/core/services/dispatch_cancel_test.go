package services

import (
	"context"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// ctxRepo fails reads and writes on a cancelled context, as the Postgres
// repository does.
type ctxRepo struct{ *memRepo }

func (r ctxRepo) GetRun(ctx context.Context, id string) (*domain.PipelineRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r.memRepo.GetRun(ctx, id)
}

func (r ctxRepo) UpdateRun(ctx context.Context, id string, u domain.RunUpdate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.memRepo.UpdateRun(ctx, id, u)
}

// cancellingExecutor fails the way build-service did when GitHub dropped the
// delivery: the request context is cancelled while the run is starting.
type cancellingExecutor struct {
	fakeExecutor
	cancel context.CancelFunc
}

func (c *cancellingExecutor) StartRun(ctx context.Context, p *domain.Pipeline, run *domain.PipelineRun) error {
	c.cancel()
	return ctx.Err()
}

// A start cut short by a cancelled context still marks the run failed, so
// the commit status does not stay pending.
func TestDispatch_CancelledContext_RunMarkedFailed(t *testing.T) {
	f := newFixture(t)
	c := f.argoPipeline(t, "tenant-a", "acme/web")
	repo := ctxRepo{f.repo}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exec := &cancellingExecutor{cancel: cancel}
	f.pipelines = NewPipelineService(repo, nil, nil)
	f.runs = NewRunService(f.pipelines, repo, exec)

	run := &domain.PipelineRun{PipelineID: c.Pipeline.ID, Commit: "abc123", Branch: "main", TriggerType: domain.TriggerPush}
	if err := f.pipelines.CreateRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if err := f.runs.Dispatch(ctx, c.Pipeline, run); err == nil {
		t.Fatal("want the start error returned")
	}
	got, err := f.repo.GetRun(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusFailed {
		t.Fatalf("run status %q, want failed", got.Status)
	}
}
