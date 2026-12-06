package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	exchangeName = "nodes.events"
	exchangeType = "topic"
)

// ScalingEventMessage is the payload published to RabbitMQ
type ScalingEventMessage struct {
	ID            string    `json:"id"`
	ClusterID     string    `json:"cluster_id"`
	EventType     string    `json:"event_type"` // SCALE_UP | SCALE_DOWN | OPTIMIZE
	Status        string    `json:"status"`     // pending | completed | failed
	NodesAdded    int       `json:"nodes_added"`
	NodesRemoved  int       `json:"nodes_removed"`
	NodesAffected []string  `json:"nodes_affected"`
	Reason        string    `json:"reason"`
	SavingsUSD    float64   `json:"savings_usd"`
	OccurredAt    time.Time `json:"occurred_at"`
}

// Publisher sends scaling events to the nodes.events RabbitMQ exchange.
// Connects once at construction and reconnects lazily on the next publish
// after a failure -- this is a low-frequency (once per scan interval)
// heartbeat/event stream, not a high-throughput path, so a simple
// retry-on-publish is sufficient; no background reconnect loop needed.
type Publisher struct {
	mu      sync.Mutex
	conn    *amqp.Connection
	channel *amqp.Channel
	url     string
}

// NewPublisher creates a Publisher and declares the exchange. When the
// broker can't be reached yet it still returns the Publisher, with the
// error: the next publish connects. (On dev, nodes-manager and RabbitMQ
// can restart together, and a nil publisher meant no events until the
// next restart.)
func NewPublisher(amqpURL string) (*Publisher, error) {
	p := &Publisher{url: amqpURL}
	if err := p.connect(); err != nil {
		return p, err
	}
	return p, nil
}

func (p *Publisher) connect() error {
	conn, err := amqp.Dial(p.url)
	if err != nil {
		return fmt.Errorf("amqp dial: %w", err)
	}

	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("amqp channel: %w", err)
	}

	if err := ch.ExchangeDeclare(
		exchangeName, exchangeType,
		true,  // durable
		false, // auto-delete
		false, // internal
		false, // no-wait
		nil,
	); err != nil {
		_ = ch.Close()
		_ = conn.Close()
		return fmt.Errorf("exchange declare: %w", err)
	}

	p.conn = conn
	p.channel = ch
	return nil
}

// PublishScalingEvent sends a scaling event with routing key nodes.<eventType>.
// On a closed connection/channel (e.g. after a RabbitMQ restart -- the
// live failure mode this was written to fix, confirmed via
// "channel/connection is not open" errors persisting across every cycle
// until the pod itself was manually restarted), reconnects once and
// retries before giving up.
func (p *Publisher) PublishScalingEvent(ctx context.Context, event ScalingEventMessage) error {
	body, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}

	routingKey := fmt.Sprintf("nodes.%s", event.EventType)
	publishing := amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Timestamp:    time.Now(),
		Body:         body,
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.channel == nil {
		if err := p.reconnectLocked(); err != nil {
			return fmt.Errorf("not connected: %w", err)
		}
	}
	err = p.channel.PublishWithContext(ctx, exchangeName, routingKey, false, false, publishing)
	if err == nil {
		return nil
	}

	if reconnectErr := p.reconnectLocked(); reconnectErr != nil {
		return fmt.Errorf("publish failed (%w) and reconnect failed: %w", err, reconnectErr)
	}
	return p.channel.PublishWithContext(ctx, exchangeName, routingKey, false, false, publishing)
}

// reconnectLocked closes any stale connection/channel and re-establishes
// both. Caller must hold p.mu.
func (p *Publisher) reconnectLocked() error {
	if p.channel != nil {
		_ = p.channel.Close()
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.channel, p.conn = nil, nil
	return p.connect()
}

// Close closes the channel and connection
func (p *Publisher) Close() {
	if p.channel != nil {
		_ = p.channel.Close()
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
}
