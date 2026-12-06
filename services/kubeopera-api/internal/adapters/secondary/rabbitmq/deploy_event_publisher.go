// Package rabbitmq publishes kubeopera-api's domain events on the shared
// RabbitMQ, following the platform convention: each producer owns a durable
// topic exchange, publishes persistent JSON, and consumers bind their own
// queues by routing key.
package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

const (
	// RoutingKeyAppDeployed is the routing key for every app change event.
	RoutingKeyAppDeployed = "app.deployed"
	// DeployedSchemaVersion is bumped on any breaking change to
	// AppDeployedMessage.
	DeployedSchemaVersion = 1
	// RoutingKeyAppSignal is the routing key for app health changes.
	RoutingKeyAppSignal = "app.signal"
	// SignalSchemaVersion is bumped on any breaking change to
	// AppSignalMessage.
	SignalSchemaVersion = 1

	defaultExchange   = "apps.events"
	defaultBufferSize = 1000
	publishTimeout    = 5 * time.Second
	maxAttempts       = 4
)

// AppDeployedMessage is the wire format of app.deployed. EventID equals the
// ID of the same event in GET /internal/v1/deploy-events, so a consumer that
// reads both can de-duplicate.
type AppDeployedMessage struct {
	Type          string         `json:"type"`
	SchemaVersion int            `json:"schema_version"`
	EventID       string         `json:"event_id"`
	OccurredAt    time.Time      `json:"occurred_at"`
	TenantID      string         `json:"tenant_id"`
	CloudSpaceID  string         `json:"cloud_space_id"`
	AppID         string         `json:"app_id"`
	AppName       string         `json:"app_name"`
	Kind          string         `json:"kind"`
	Version       string         `json:"version,omitempty"`
	Image         string         `json:"image,omitempty"`
	Commit        string         `json:"commit,omitempty"`
	Actor         MessageActor   `json:"actor"`
	Detail        map[string]any `json:"detail,omitempty"`
}

type MessageActor struct {
	Kind  string `json:"kind"`
	ID    string `json:"id,omitempty"`
	Email string `json:"email,omitempty"`
}

func newAppDeployedMessage(e *models.DeployEvent) AppDeployedMessage {
	return AppDeployedMessage{
		Type: RoutingKeyAppDeployed, SchemaVersion: DeployedSchemaVersion,
		EventID: e.ID, OccurredAt: e.CreatedAt, TenantID: e.TenantID, CloudSpaceID: e.CloudSpaceID,
		AppID: e.AppID, AppName: e.AppName, Kind: string(e.Kind), Version: e.Version, Image: e.Image,
		Commit: e.Commit, Actor: MessageActor{Kind: string(e.ActorKind), ID: e.ActorID, Email: e.ActorEmail},
		Detail: e.Detail,
	}
}

// AppSignalMessage is the wire format of app.signal.
type AppSignalMessage struct {
	Type          string                  `json:"type"`
	SchemaVersion int                     `json:"schema_version"`
	SignalID      string                  `json:"signal_id"`
	DetectedAt    time.Time               `json:"detected_at"`
	TenantID      string                  `json:"tenant_id"`
	CloudSpaceID  string                  `json:"cloud_space_id"`
	AppID         string                  `json:"app_id"`
	AppName       string                  `json:"app_name"`
	Namespace     string                  `json:"namespace"`
	Kind          string                  `json:"kind"`
	Severity      string                  `json:"severity,omitempty"`
	Summary       string                  `json:"summary"`
	Evidence      []models.SignalEvidence `json:"evidence"`
}

func newAppSignalMessage(s *models.AppSignal) AppSignalMessage {
	return AppSignalMessage{
		Type: RoutingKeyAppSignal, SchemaVersion: SignalSchemaVersion,
		SignalID: s.ID, DetectedAt: s.DetectedAt, TenantID: s.TenantID, CloudSpaceID: s.CloudSpaceID,
		AppID: s.AppID, AppName: s.AppName, Namespace: s.HostNamespace, Kind: string(s.Kind),
		Severity: s.Severity, Summary: s.Summary, Evidence: s.Evidence,
	}
}

// broker is one live connection+channel to RabbitMQ. Abstracted so the
// queueing, retry and shutdown logic can be tested without a broker.
type broker interface {
	Publish(ctx context.Context, exchange, routingKey string, msg amqp.Publishing) error
	Close() error
}

type dialFunc func(url, exchange string) (broker, error)

// DeployEventPublisher implements ports.DeployEventPublisher and
// ports.AppSignalPublisher: every apps.events message shares one queue and
// connection, routed by its Type. Publishing only enqueues; a single worker owns the connection, (re)dials lazily with
// backoff, and waits for broker confirms. When the queue is full or the
// broker stays unreachable, events are dropped with a warning -- the change
// itself already happened and is still in the deploy-events table.
type DeployEventPublisher struct {
	url      string
	exchange string
	logger   *zap.Logger
	dial     dialFunc
	backoff  func(attempt int) time.Duration

	queue chan amqp.Publishing
	done  chan struct{}
	wg    sync.WaitGroup

	mu     sync.Mutex
	closed bool
}

func NewDeployEventPublisher(url, exchange string, logger *zap.Logger) *DeployEventPublisher {
	if exchange == "" {
		exchange = defaultExchange
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	return &DeployEventPublisher{
		url: url, exchange: exchange, logger: logger,
		dial:    dialAMQP,
		backoff: func(attempt int) time.Duration { return time.Duration(1<<attempt) * time.Second },
		queue:   make(chan amqp.Publishing, defaultBufferSize),
		done:    make(chan struct{}),
	}
}

// Start runs the delivery worker. Call once.
func (p *DeployEventPublisher) Start() {
	p.wg.Add(1)
	go p.run()
}

// PublishDeployed queues e for delivery and returns immediately.
func (p *DeployEventPublisher) PublishDeployed(_ context.Context, e *models.DeployEvent) {
	if e == nil {
		return
	}
	body, err := json.Marshal(newAppDeployedMessage(e))
	if err != nil {
		p.logger.Error("encode app.deployed failed", zap.String("event_id", e.ID), zap.Error(err))
		return
	}
	p.enqueue(amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		MessageId:    e.ID,
		Timestamp:    e.CreatedAt,
		Type:         RoutingKeyAppDeployed,
		Body:         body,
	})
}

// PublishSignal queues s for delivery and returns immediately.
func (p *DeployEventPublisher) PublishSignal(_ context.Context, s *models.AppSignal) {
	if s == nil {
		return
	}
	body, err := json.Marshal(newAppSignalMessage(s))
	if err != nil {
		p.logger.Error("encode app.signal failed", zap.String("signal_id", s.ID), zap.Error(err))
		return
	}
	p.enqueue(amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		MessageId:    s.ID,
		Timestamp:    s.DetectedAt,
		Type:         RoutingKeyAppSignal,
		Body:         body,
	})
}

func (p *DeployEventPublisher) enqueue(msg amqp.Publishing) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		p.logger.Warn(msg.Type+" dropped: publisher closed", zap.String("id", msg.MessageId))
		return
	}
	select {
	case p.queue <- msg:
	default:
		p.logger.Warn(msg.Type+" dropped: queue full", zap.String("id", msg.MessageId), zap.Int("capacity", cap(p.queue)))
	}
}

// Close stops accepting events, delivers what is queued until ctx expires,
// and closes the connection.
func (p *DeployEventPublisher) Close(ctx context.Context) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.queue) // no sender can be mid-send: senders hold mu
	p.mu.Unlock()

	finished := make(chan struct{})
	go func() { p.wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-ctx.Done():
		close(p.done) // abandon the remaining queue
		<-finished
	}
}

func (p *DeployEventPublisher) run() {
	defer p.wg.Done()
	var b broker
	defer func() {
		if b != nil {
			_ = b.Close()
		}
	}()
	for msg := range p.queue {
		b = p.deliver(b, msg)
		select {
		case <-p.done:
			p.logger.Warn("apps.events publisher stopped before its queue drained", zap.Int("dropped", len(p.queue)))
			return
		default:
		}
	}
}

// deliver tries msg up to maxAttempts times, redialling as needed, and
// returns the broker to reuse (nil after a failure).
func (p *DeployEventPublisher) deliver(b broker, msg amqp.Publishing) broker {
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(p.backoff(attempt - 1)):
			case <-p.done:
				return b
			}
		}
		if b == nil {
			nb, err := p.dial(p.url, p.exchange)
			if err != nil {
				lastErr = err
				continue
			}
			b = nb
		}
		ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
		err := b.Publish(ctx, p.exchange, msg.Type, msg)
		cancel()
		if err == nil {
			return b
		}
		lastErr = err
		_ = b.Close()
		b = nil
	}
	p.logger.Error(msg.Type+" dropped after retries", zap.String("id", msg.MessageId), zap.Int("attempts", maxAttempts), zap.Error(lastErr))
	return b
}

// amqpBroker is the real broker: one connection, one confirm-mode channel.
type amqpBroker struct {
	conn *amqp.Connection
	ch   *amqp.Channel
}

func dialAMQP(url, exchange string) (broker, error) {
	if url == "" {
		return nil, errors.New("rabbitmq url is empty")
	}
	conn, err := amqp.Dial(url)
	if err != nil {
		return nil, fmt.Errorf("dial rabbitmq: %w", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("open channel: %w", err)
	}
	if err := ch.ExchangeDeclare(exchange, "topic", true, false, false, false, nil); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("declare exchange %s: %w", exchange, err)
	}
	if err := ch.Confirm(false); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("enable publisher confirms: %w", err)
	}
	return &amqpBroker{conn: conn, ch: ch}, nil
}

func (a *amqpBroker) Publish(ctx context.Context, exchange, routingKey string, msg amqp.Publishing) error {
	confirm, err := a.ch.PublishWithDeferredConfirmWithContext(ctx, exchange, routingKey, false, false, msg)
	if err != nil {
		return err
	}
	acked, err := confirm.WaitContext(ctx)
	if err != nil {
		return fmt.Errorf("wait for confirm: %w", err)
	}
	if !acked {
		return errors.New("broker nacked the message")
	}
	return nil
}

func (a *amqpBroker) Close() error {
	_ = a.ch.Close()
	return a.conn.Close()
}
