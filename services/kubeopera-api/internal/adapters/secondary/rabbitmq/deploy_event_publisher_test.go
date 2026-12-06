package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type sent struct {
	exchange, key string
	msg           amqp.Publishing
}

// fakeBrokers records publishes across every connection the publisher dials.
type fakeBrokers struct {
	mu        sync.Mutex
	dials     int
	dialErrs  []error // consumed one per dial
	pubErrs   []error // consumed one per publish
	published []sent
	closed    int
}

func (f *fakeBrokers) dial(string, string) (broker, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dials++
	if len(f.dialErrs) > 0 {
		err := f.dialErrs[0]
		f.dialErrs = f.dialErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	return &fakeBroker{f}, nil
}

type fakeBroker struct{ f *fakeBrokers }

func (b *fakeBroker) Publish(_ context.Context, exchange, key string, msg amqp.Publishing) error {
	b.f.mu.Lock()
	defer b.f.mu.Unlock()
	if len(b.f.pubErrs) > 0 {
		err := b.f.pubErrs[0]
		b.f.pubErrs = b.f.pubErrs[1:]
		if err != nil {
			return err
		}
	}
	b.f.published = append(b.f.published, sent{exchange, key, msg})
	return nil
}

func (b *fakeBroker) Close() error {
	b.f.mu.Lock()
	b.f.closed++
	b.f.mu.Unlock()
	return nil
}

func newTestPublisher(f *fakeBrokers, buffer int) *DeployEventPublisher {
	p := NewDeployEventPublisher("amqp://test", "", zap.NewNop())
	p.dial = f.dial
	p.backoff = func(int) time.Duration { return 0 }
	p.queue = make(chan amqp.Publishing, buffer)
	return p
}

func event(id string) *models.DeployEvent {
	return &models.DeployEvent{
		ID: id, AppID: "app-1", AppName: "api", TenantID: "tenant-a", CloudSpaceID: "cs-1",
		Kind: models.DeployKindRollback, Image: "api:v1.41", ActorKind: models.ActorUser,
		ActorID: "user-1", ActorEmail: "maya@acme.test", Detail: map[string]any{"to_revision": 3},
		CreatedAt: time.Date(2026, 10, 25, 14, 33, 0, 0, time.UTC),
	}
}

func closeWithin(t *testing.T, p *DeployEventPublisher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.Close(ctx)
}

func TestPublishesAppDeployedMessage(t *testing.T) {
	f := &fakeBrokers{}
	p := newTestPublisher(f, 10)
	p.Start()
	p.PublishDeployed(context.Background(), event("evt-1"))
	closeWithin(t, p)

	if len(f.published) != 1 {
		t.Fatalf("want 1 publish, got %d", len(f.published))
	}
	got := f.published[0]
	if got.exchange != "apps.events" || got.key != "app.deployed" || got.msg.MessageId != "evt-1" ||
		got.msg.DeliveryMode != amqp.Persistent || got.msg.ContentType != "application/json" {
		t.Fatalf("unexpected publishing: %+v", got)
	}
	var m AppDeployedMessage
	if err := json.Unmarshal(got.msg.Body, &m); err != nil {
		t.Fatal(err)
	}
	if m.Type != "app.deployed" || m.SchemaVersion != 1 || m.EventID != "evt-1" || m.TenantID != "tenant-a" ||
		m.Kind != "rollback" || m.Actor.Email != "maya@acme.test" || m.Detail["to_revision"] != float64(3) {
		t.Fatalf("unexpected message: %+v", m)
	}
	if f.closed != 1 {
		t.Fatalf("connection should be closed on shutdown, closed=%d", f.closed)
	}
}

func TestRedialsAfterAFailedPublish(t *testing.T) {
	f := &fakeBrokers{pubErrs: []error{errors.New("channel closed")}}
	p := newTestPublisher(f, 10)
	p.Start()
	p.PublishDeployed(context.Background(), event("evt-1"))
	closeWithin(t, p)

	if len(f.published) != 1 || f.dials != 2 {
		t.Fatalf("want a redial and one successful publish, got dials=%d published=%d", f.dials, len(f.published))
	}
}

func TestGivesUpOnOneEventAndMovesOn(t *testing.T) {
	down := errors.New("connection refused")
	f := &fakeBrokers{dialErrs: []error{down, down, down, down}}
	p := newTestPublisher(f, 10)
	p.Start()
	p.PublishDeployed(context.Background(), event("lost"))
	p.PublishDeployed(context.Background(), event("delivered"))
	closeWithin(t, p)

	if len(f.published) != 1 || f.published[0].msg.MessageId != "delivered" {
		t.Fatalf("the first event should be dropped after %d attempts and the next delivered: %+v", maxAttempts, f.published)
	}
}

func TestFullQueueDropsInsteadOfBlocking(t *testing.T) {
	f := &fakeBrokers{}
	p := newTestPublisher(f, 1) // worker not started: nothing drains
	done := make(chan struct{})
	go func() {
		p.PublishDeployed(context.Background(), event("1"))
		p.PublishDeployed(context.Background(), event("2"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PublishDeployed blocked on a full queue")
	}
	if len(p.queue) != 1 {
		t.Fatalf("queue length %d, want 1", len(p.queue))
	}
}

func TestPublishAfterCloseIsANoOp(t *testing.T) {
	f := &fakeBrokers{}
	p := newTestPublisher(f, 10)
	p.Start()
	closeWithin(t, p)
	p.PublishDeployed(context.Background(), event("late")) // must not panic on the closed queue
	closeWithin(t, p)                                      // a second Close is safe
	if len(f.published) != 0 {
		t.Fatal("nothing should be published after Close")
	}
}

func TestCloseGivesUpWhenItsDeadlinePasses(t *testing.T) {
	down := errors.New("connection refused")
	f := &fakeBrokers{dialErrs: []error{down, down, down, down}}
	p := newTestPublisher(f, 10)
	p.backoff = func(int) time.Duration { return time.Hour }
	p.Start()
	p.PublishDeployed(context.Background(), event("stuck"))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	p.Close(ctx)
	if time.Since(start) > 2*time.Second {
		t.Fatal("Close must return once its context expires")
	}
}

func TestPublishesAppSignalOnItsOwnRoutingKey(t *testing.T) {
	f := &fakeBrokers{}
	p := newTestPublisher(f, 10)
	p.Start()
	p.PublishDeployed(context.Background(), event("evt-1"))
	p.PublishSignal(context.Background(), &models.AppSignal{
		ID: "sig-1", Kind: models.SignalCrashLoop, Severity: "high", TenantID: "tenant-a", CloudSpaceID: "cs-1",
		AppID: "app-1", AppName: "api", HostNamespace: "vcluster-acme", Summary: "api keeps crashing",
		Evidence:   []models.SignalEvidence{{Kind: "instance", Label: "api-1 restarted 5 times", Ref: "pod/default/api-1"}},
		DetectedAt: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC),
	})
	closeWithin(t, p)

	if len(f.published) != 2 || f.published[0].key != "app.deployed" || f.published[1].key != "app.signal" {
		t.Fatalf("want app.deployed then app.signal, got %+v", f.published)
	}
	var m AppSignalMessage
	if err := json.Unmarshal(f.published[1].msg.Body, &m); err != nil {
		t.Fatal(err)
	}
	if m.Type != "app.signal" || m.SchemaVersion != 1 || m.SignalID != "sig-1" || m.Namespace != "vcluster-acme" ||
		m.Kind != "crash_loop" || len(m.Evidence) != 1 || m.Evidence[0].Ref != "pod/default/api-1" {
		t.Fatalf("unexpected message: %+v", m)
	}
}
