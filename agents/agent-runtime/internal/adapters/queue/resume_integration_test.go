package queue_test

import (
	"context"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/queue"
	pgRepo "github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/llm"
)

// replicaRunner stands in for one replica's runner: it saves a checkpoint,
// then either waits to be interrupted or finishes from the checkpoint it
// finds.
type replicaRunner struct {
	runs    *pgRepo.RunRepository
	started chan struct{}
	resumed chan int // iterations found in the checkpoint
}

func (r *replicaRunner) Execute(ctx context.Context, run *domain.AgentRun, _ chan<- domain.SSEEvent) error {
	b, it, err := r.runs.LoadCheckpoint(ctx, run.ID)
	if err != nil {
		return err
	}
	if b != nil {
		r.resumed <- it
		return nil
	}
	msgs, _ := llm.EncodeMessages([]llm.Message{llm.UserText(run.Prompt), {Role: llm.RoleAssistant, Parts: []llm.Part{{Kind: llm.PartText, Text: "step 1"}}}})
	if err := r.runs.SaveCheckpoint(ctx, run.ID, 1, msgs); err != nil {
		return err
	}
	close(r.started)
	<-ctx.Done()
	return ctx.Err()
}

func newReplica(t *testing.T, e *env, r *replicaRunner) (*services.RunService, *queue.Queue) {
	t.Helper()
	svc := services.NewRunService(e.runs, r, broadcaster{})
	q, err := queue.New(e.pool, e.db, svc, queue.Config{Schema: schema, Workers: 1, RunTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetQueue(q)
	if err := q.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return svc, q
}

func TestShutdownHandsRunToAnotherReplica(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	a := &replicaRunner{runs: e.runs, started: make(chan struct{}), resumed: make(chan int, 1)}
	svcA, qA := newReplica(t, e, a)
	run, err := svcA.CreateRun(ctx, domain.AgentTypeSRE, "c1", "", "", "investigate", "manual")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.started:
	case <-time.After(30 * time.Second):
		t.Fatal("replica A never started the run")
	}
	// Replica A is shut down mid-run (its grace period is short here).
	stopCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	qA.Stop(stopCtx)
	cancel()
	if got, _ := e.runs.GetRun(ctx, run.ID); got.Status != domain.RunStatusPending {
		t.Fatalf("after shutdown: %+v", got)
	}

	b := &replicaRunner{runs: e.runs, started: make(chan struct{}), resumed: make(chan int, 1)}
	_, qB := newReplica(t, e, b)
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		qB.Stop(sctx)
	})
	select {
	case it := <-b.resumed:
		if it != 1 {
			t.Fatalf("resumed at %d steps, want 1", it)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("replica B did not resume the run")
	}
	got := waitFinished(t, e, run.ID)
	// The shutdown did not use up an attempt.
	if got.Status != domain.RunStatusCompleted || got.Attempts != 1 {
		t.Fatalf("run %+v", got)
	}
	if b, _, _ := e.runs.LoadCheckpoint(ctx, run.ID); b != nil {
		t.Fatal("finished run kept its checkpoint")
	}
	if s := jobState(t, e, run.ID, "completed"); s != "completed" {
		t.Fatalf("job state %s", s)
	}
}

func TestToolCallKeysAndCheckpointPruning(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	run := &domain.AgentRun{ID: "r-keys", AgentType: domain.AgentTypeSRE, Status: domain.RunStatusRunning, Prompt: "x", StartedAt: time.Now().UTC()}
	if err := e.runs.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	ledger := pgRepo.NewApprovalRepository(e.db)
	key := domain.ToolCallKey{RunID: run.ID, CallID: "toolu_1", Tool: "restart_deployment", PayloadHash: "h1"}
	if _, created, err := ledger.BeginCall(ctx, key); err != nil || !created {
		t.Fatalf("first begin: created %v err %v", created, err)
	}
	rec, created, err := ledger.BeginCall(ctx, key)
	if err != nil || created || rec.Status != domain.ToolCallStarted || rec.PayloadHash != "h1" {
		t.Fatalf("second begin: %+v created %v err %v", rec, created, err)
	}
	if err := ledger.FinishCall(ctx, run.ID, "toolu_1", "restarted", false); err != nil {
		t.Fatal(err)
	}
	rec, _, _ = ledger.BeginCall(ctx, key)
	if rec.Status != domain.ToolCallDone || rec.Output != "restarted" || rec.FinishedAt == nil {
		t.Fatalf("after finish: %+v", rec)
	}

	if err := e.runs.SaveCheckpoint(ctx, run.ID, 1, []byte(`[]`)); err != nil {
		t.Fatal(err)
	}
	if err := e.runs.SaveCheckpoint(ctx, run.ID, 2, []byte(`[{"role":"user","parts":[]}]`)); err != nil {
		t.Fatal(err)
	}
	if b, it, _ := e.runs.LoadCheckpoint(ctx, run.ID); it != 2 || len(b) == 0 {
		t.Fatalf("upsert: it %d b %s", it, b)
	}
	if n, _ := e.runs.PruneCheckpoints(ctx); n != 0 {
		t.Fatalf("pruned a running run's checkpoint")
	}
	run.Status = domain.RunStatusFailed
	_ = e.runs.UpdateRun(ctx, run)
	if n, err := e.runs.PruneCheckpoints(ctx); n != 1 || err != nil {
		t.Fatalf("prune: %d %v", n, err)
	}
}
