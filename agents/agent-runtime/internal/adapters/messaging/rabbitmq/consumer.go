package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/agent-runtime/internal/core/domain"
)

const (
	insightConsumerExchange = "analysis.insights"
	insightConsumerQueue    = "agent-runtime.insights"
)

// InsightConsumer consumes from analysis.insights. Connecting happens in Start, which keeps
// reconnecting for as long as its context lives, so a broker that's down at
// startup or restarts later doesn't stop it.
type InsightConsumer struct {
	url string
}

func NewInsightConsumer(url string) (*InsightConsumer, error) {
	if url == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	return &InsightConsumer{url: url}, nil
}

func (c *InsightConsumer) setup(ch *amqp.Channel) (<-chan amqp.Delivery, error) {
	if err := ch.ExchangeDeclare(insightConsumerExchange, "topic", true, false, false, false, nil); err != nil {
		return nil, fmt.Errorf("declare exchange: %w", err)
	}
	q, err := ch.QueueDeclare(insightConsumerQueue, true, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("declare queue: %w", err)
	}
	if err := ch.QueueBind(q.Name, "#", insightConsumerExchange, false, nil); err != nil {
		return nil, fmt.Errorf("bind queue: %w", err)
	}
	deliveries, err := ch.Consume(q.Name, "", false, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return deliveries, nil
}

// Start consumes in the background until ctx is cancelled. It never fails:
// connection problems are logged and retried.
func (c *InsightConsumer) Start(ctx context.Context, handler func(*domain.InsightMessage)) error {
	go consumeUntilCancelled(ctx, c.url, "agent-runtime.insights", c.setup, func(d amqp.Delivery) {
		var msg domain.InsightMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil {
			slog.Warn("insight decode error", "err", err)
			_ = d.Nack(false, false)
			return
		}
		handler(&msg)
		_ = d.Ack(false)
	})
	return nil
}

// Close is a no-op: the connection is closed when Start's context is cancelled.
func (c *InsightConsumer) Close() {}
