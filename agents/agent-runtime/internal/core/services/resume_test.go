package services

import (
	"context"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

type checkpointed struct {
	oneRun
	deleted int
}

func (c *checkpointed) SaveCheckpoint(context.Context, string, int, []byte) error { return nil }
func (c *checkpointed) LoadCheckpoint(context.Context, string) ([]byte, int, error) {
	return nil, 0, nil
}
func (c *checkpointed) DeleteCheckpoint(context.Context, string) error { c.deleted++; return nil }
func (c *checkpointed) PruneCheckpoints(context.Context) (int, error)  { return 0, nil }

// A shutdown on the last attempt hands the run on instead of failing it:
// River gives the attempt back.
func TestShutdownOnFinalAttemptKeepsRunPending(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	repo := &checkpointed{oneRun: oneRun{run: domain.AgentRun{ID: "r1"}}}
	svc := NewRunService(repo, failing{context.Canceled}, collect{make(chan domain.SSEEvent, 4)})
	if err := svc.ExecuteRun(ctx, "r1", 3, true); err == nil {
		t.Fatal("want the interruption returned for the queue")
	}
	if repo.run.Status != domain.RunStatusPending || repo.deleted != 0 {
		t.Fatalf("status %s, checkpoint deleted %d times", repo.run.Status, repo.deleted)
	}
}

// A finished run's checkpoint is deleted; nothing will resume it.
func TestFinishedRunDropsCheckpoint(t *testing.T) {
	repo := &checkpointed{oneRun: oneRun{run: domain.AgentRun{ID: "r1"}}}
	svc := NewRunService(repo, failing{nil}, collect{make(chan domain.SSEEvent, 4)})
	if err := svc.ExecuteRun(context.Background(), "r1", 1, false); err != nil {
		t.Fatal(err)
	}
	if repo.run.Status != domain.RunStatusCompleted || repo.deleted != 1 {
		t.Fatalf("status %s, checkpoint deleted %d times", repo.run.Status, repo.deleted)
	}
}
