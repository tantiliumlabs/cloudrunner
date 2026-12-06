package rabbitmq

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

type ConsumerConfig struct {
	URL        string
	Exchange   string
	Queue      string
	RoutingKey string
	Prefetch   int
	Consumer   string
}

// Consumer connects in Start, which keeps reconnecting for as long as its
// context lives.
type Consumer struct {
	cfg ConsumerConfig
}

func NewConsumer(cfg ConsumerConfig) (*Consumer, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	if cfg.Exchange == "" {
		cfg.Exchange = "security.posture"
	}
	if cfg.Queue == "" {
		cfg.Queue = "security-api.posture.snapshots"
	}
	if cfg.RoutingKey == "" {
		cfg.RoutingKey = "posture.snapshot"
	}
	if cfg.Prefetch <= 0 {
		cfg.Prefetch = 10
	}
	if cfg.Consumer == "" {
		cfg.Consumer = "github.com/tantiliumlabs/cloudrunner/services/security-api"
	}

	return &Consumer{cfg: cfg}, nil
}

func (c *Consumer) setup(ch *amqp.Channel) (<-chan amqp.Delivery, error) {
	cfg := c.cfg
	if err := ch.ExchangeDeclare(
		cfg.Exchange,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		return nil, fmt.Errorf("declare exchange: %w", err)
	}

	q, err := ch.QueueDeclare(
		cfg.Queue,
		true,  // durable
		false, // auto-delete
		false, // exclusive
		false, // no-wait
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("declare queue: %w", err)
	}

	if err := ch.QueueBind(q.Name, cfg.RoutingKey, cfg.Exchange, false, nil); err != nil {
		return nil, fmt.Errorf("bind queue: %w", err)
	}

	if err := ch.Qos(cfg.Prefetch, 0, false); err != nil {
		return nil, fmt.Errorf("set qos: %w", err)
	}

	msgs, err := ch.Consume(
		cfg.Queue,
		cfg.Consumer,
		false, // auto-ack
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return msgs, nil
}

// Start consumes in the background until ctx is cancelled. It never fails:
// connection problems are logged and retried.
func (c *Consumer) Start(ctx context.Context, handler func(ctx context.Context, body []byte) error) error {
	go consumeUntilCancelled(ctx, c.cfg.URL, c.cfg.Consumer, c.setup, func(msg amqp.Delivery) {
		msgCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := handler(msgCtx, msg.Body)
		cancel()

		if err == nil {
			_ = msg.Ack(false)
			return
		}
		// KUB-103: this path had zero logging, so a handler that
		// fails on every delivery (e.g. a broken upsert) produced an
		// invisible infinite requeue loop instead of a visible error.
		slog.Error("rabbitmq message handler failed, requeueing",
			"queue", c.cfg.Queue, "routing_key", c.cfg.RoutingKey, "error", err)
		// requeue on transient failures; drop on explicit non-requeue headers if needed later
		_ = msg.Nack(false, true)
	})
	return nil
}

// Close is a no-op: the connection is closed when Start's context is cancelled.
func (c *Consumer) Close() error { return nil }
