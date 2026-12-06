package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/recommendation-agent-srv/internal/core/domain"
)

const (
	insightConsumerExchange = "analysis.insights"
	insightConsumerQueue    = "recommendation-agent.insights"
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
	if err := ch.QueueBind(q.Name, "insight.#", insightConsumerExchange, false, nil); err != nil {
		return nil, fmt.Errorf("bind queue: %w", err)
	}
	deliveries, err := ch.Consume(q.Name, "recommendation-agent", false, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return deliveries, nil
}

// Start consumes in the background until ctx is cancelled. It never fails:
// connection problems are logged and retried.
func (c *InsightConsumer) Start(ctx context.Context, handler func(ctx context.Context, insight *domain.InsightMessage) error) error {
	go consumeUntilCancelled(ctx, c.url, "recommendation-agent", c.setup, func(d amqp.Delivery) {
		var msg domain.InsightMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil {
			slog.Warn("unmarshal insight", "err", err)
			_ = d.Nack(false, false)
			return
		}
		if err := handler(ctx, &msg); err != nil {
			// Drop, don't requeue -- a requeued message is
			// redelivered to this same (only) consumer
			// immediately, with no delay or backoff. For a
			// persistent failure (the AI advisor unreachable, no
			// key configured, the account on hold) that becomes
			// an infinite tight loop at machine speed -- confirmed
			// live: ~4-5 req/s sustained against both the
			// Anthropic API and auth-service's credential-resolve
			// endpoint, indefinitely, until whatever was actually
			// wrong got fixed. A dropped insight just means no
			// recommendation is generated for that one anomaly;
			// the next analysis cycle produces a fresh insight
			// regardless.
			slog.Warn("handle insight, dropping (not requeued)", "err", err)
			_ = d.Nack(false, false)
			return
		}
		_ = d.Ack(false)
	})
	return nil
}

// Close is a no-op: the connection is closed when Start's context is cancelled.
func (c *InsightConsumer) Close() {}
