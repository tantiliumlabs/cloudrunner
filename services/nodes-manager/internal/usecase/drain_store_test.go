package usecase

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
)

// memStore is an in-memory port.DrainStore.
type memStore struct {
	mu     sync.Mutex
	drains map[string]entity.Drain
	saves  int
}

func newMemStore() *memStore { return &memStore{drains: map[string]entity.Drain{}} }

func (m *memStore) Save(_ context.Context, d *entity.Drain) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *d
	cp.Pods = append([]entity.DrainPodResult(nil), d.Pods...)
	m.drains[d.ID] = cp
	m.saves++
	return nil
}

func (m *memStore) Get(_ context.Context, id string) (*entity.Drain, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.drains[id]
	if !ok {
		return nil, nil
	}
	return &d, nil
}

func (m *memStore) StartedSince(_ context.Context, since time.Time) ([]entity.Drain, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []entity.Drain
	for _, d := range m.drains {
		if !d.StartedAt.Before(since) {
			out = append(out, d)
		}
	}
	return out, nil
}

func (m *memStore) MarkInterrupted(_ context.Context, msg string, at time.Time) ([]entity.Drain, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []entity.Drain
	for id, d := range m.drains {
		if d.Status == entity.DrainRunning {
			d.Status, d.Phase, d.Message, d.FinishedAt = entity.DrainInterrupted, "done", msg, &at
			m.drains[id] = d
			out = append(out, d)
		}
	}
	return out, nil
}

func TestDrainIsSavedAndReadableAfterRestart(t *testing.T) {
	store := newMemStore()
	ops := &fakeOps{facts: healthyFacts()}
	s := NewDrainService(fastSettings(), nil, nil, zap.NewNop()).WithStore(store)
	d, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: ops}, req("n1"))
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, s, d.ID)

	// A new service (nodes-manager restarted) still answers for the drain.
	restarted := NewDrainService(fastSettings(), nil, nil, zap.NewNop()).WithStore(store)
	got, ok := restarted.Get(context.Background(), d.ID)
	if !ok || got.Status != entity.DrainSucceeded || len(got.Pods) != 2 {
		t.Fatalf("after restart: ok=%v drain=%+v", ok, got)
	}
}

func TestRecoverInterruptsRunningDrainsAndKeepsTheHourlyLimit(t *testing.T) {
	store := newMemStore()
	now := time.Now()
	_ = store.Save(context.Background(), &entity.Drain{ID: "cut", Cluster: "c1", Node: "n1", Status: entity.DrainRunning, StartedAt: now.Add(-2 * time.Minute)})
	_ = store.Save(context.Background(), &entity.Drain{ID: "d2", Cluster: "c1", Node: "n2", Status: entity.DrainSucceeded, StartedAt: now.Add(-10 * time.Minute)})
	_ = store.Save(context.Background(), &entity.Drain{ID: "d3", Cluster: "c1", Node: "n3", Status: entity.DrainSucceeded, StartedAt: now.Add(-20 * time.Minute)})
	_ = store.Save(context.Background(), &entity.Drain{ID: "old", Cluster: "c1", Node: "n4", Status: entity.DrainSucceeded, StartedAt: now.Add(-2 * time.Hour)})

	log := &memLog{}
	s := NewDrainService(fastSettings(), nil, log, zap.NewNop()).WithStore(store)
	if err := s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	cut, ok := s.Get(context.Background(), "cut")
	if !ok || cut.Status != entity.DrainInterrupted || !strings.Contains(cut.Message, "restarted") {
		t.Errorf("cut-off drain = %+v", cut)
	}
	if a := log.actions(); len(a) != 1 || !strings.HasPrefix(a[0].Result, entity.DrainInterrupted) {
		t.Errorf("audit = %+v, want the interruption recorded", a)
	}
	// Three drains started in the last hour: the default limit of 3 holds
	// across the restart.
	_, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: &fakeOps{facts: healthyFacts()}}, req("n5"))
	if err == nil || !strings.Contains(err.Error(), "too many drains") {
		t.Errorf("err = %v, want the hourly limit", err)
	}
}

func TestDrainEvictsItsOwnPodLast(t *testing.T) {
	store := newMemStore()
	facts := healthyFacts()
	facts.Pods = append([]entity.DrainPodPlan{{Namespace: "kubeopera-core", Name: "nodes-manager-abc", Action: "evict"}}, facts.Pods...)
	ops := &fakeOps{facts: facts}
	s := NewDrainService(fastSettings(), nil, nil, zap.NewNop()).WithStore(store).
		WithSelf(SelfPod{Node: "n1", Namespace: "kubeopera-core", Name: "nodes-manager-abc"})

	p, err := s.Preview(context.Background(), DrainCluster{ID: "c1", Ops: ops}, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "nodes-manager runs on this node") {
		t.Errorf("preview warnings %v lack the self warning", p.Warnings)
	}

	d, err := s.Start(context.Background(), DrainCluster{ID: "c1", Ops: ops}, req("n1"))
	if err != nil {
		t.Fatal(err)
	}
	done := waitDone(t, s, d.ID)
	if done.Status != entity.DrainSucceeded {
		t.Fatalf("status = %s (%s)", done.Status, done.Message)
	}
	// The finished drain was saved before the self-eviction.
	if saved, _ := store.Get(context.Background(), d.ID); saved == nil || saved.Status != entity.DrainSucceeded {
		t.Errorf("saved drain = %+v", saved)
	}
	deadline := time.Now().Add(time.Second)
	for {
		ops.mu.Lock()
		ev := append([]string(nil), ops.evicted...)
		ops.mu.Unlock()
		if len(ev) == 2 {
			if ev[0] != "a/web-1" || ev[1] != "kubeopera-core/nodes-manager-abc" {
				t.Errorf("evicted %v, want web-1 first and nodes-manager last", ev)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("evicted %v", ev)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
