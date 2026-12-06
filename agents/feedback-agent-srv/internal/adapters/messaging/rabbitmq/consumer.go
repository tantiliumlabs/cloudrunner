package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/domain"
)

const (
	outcomeConsumerExchange = "action.outcomes"
	outcomeConsumerQueue    = "feedback-agent.outcomes"
)

// OutcomeConsumer consumes from action.outcomes. Connecting happens in Start, which keeps
// reconnecting for as long as its context lives, so a broker that's down at
// startup or restarts later doesn't stop it.
type OutcomeConsumer struct {
	url string
}

func NewOutcomeConsumer(url string) (*OutcomeConsumer, error) {
	if url == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	return &OutcomeConsumer{url: url}, nil
}

func (c *OutcomeConsumer) setup(ch *amqp.Channel) (<-chan amqp.Delivery, error) {
	if err := ch.ExchangeDeclare(outcomeConsumerExchange, "topic", true, false, false, false, nil); err != nil {
		return nil, fmt.Errorf("declare exchange: %w", err)
	}
	q, err := ch.QueueDeclare(outcomeConsumerQueue, true, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("declare queue: %w", err)
	}
	if err := ch.QueueBind(q.Name, "outcome.#", outcomeConsumerExchange, false, nil); err != nil {
		return nil, fmt.Errorf("bind queue: %w", err)
	}
	deliveries, err := ch.Consume(q.Name, "feedback-agent", false, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return deliveries, nil
}

// Start consumes in the background until ctx is cancelled. It never fails:
// connection problems are logged and retried.
func (c *OutcomeConsumer) Start(ctx context.Context, handler func(ctx context.Context, outcome *domain.ActionOutcome) error) error {
	go consumeUntilCancelled(ctx, c.url, "feedback-agent", c.setup, func(d amqp.Delivery) {
		var outcome domain.ActionOutcome
		if err := json.Unmarshal(d.Body, &outcome); err != nil {
			slog.Warn("unmarshal outcome", "err", err)
			_ = d.Nack(false, false)
			return
		}
		if err := handler(ctx, &outcome); err != nil {
			slog.Warn("handle outcome", "err", err)
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
	})
	return nil
}

// Close is a no-op: the connection is closed when Start's context is cancelled.
func (c *OutcomeConsumer) Close() {}
