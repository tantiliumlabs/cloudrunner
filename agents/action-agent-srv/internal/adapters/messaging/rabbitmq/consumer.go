package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
)

const (
	decisionConsumerExchange = "analysis.decisions"
	decisionConsumerQueue    = "action-agent.decisions"
)

// DecisionConsumer consumes from analysis.decisions. Connecting happens in Start, which keeps
// reconnecting for as long as its context lives, so a broker that's down at
// startup or restarts later doesn't stop it.
type DecisionConsumer struct {
	url string
}

func NewDecisionConsumer(url string) (*DecisionConsumer, error) {
	if url == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	return &DecisionConsumer{url: url}, nil
}

func (c *DecisionConsumer) setup(ch *amqp.Channel) (<-chan amqp.Delivery, error) {
	if err := ch.ExchangeDeclare(decisionConsumerExchange, "topic", true, false, false, false, nil); err != nil {
		return nil, fmt.Errorf("declare exchange: %w", err)
	}
	q, err := ch.QueueDeclare(decisionConsumerQueue, true, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("declare queue: %w", err)
	}
	if err := ch.QueueBind(q.Name, "decision.#", decisionConsumerExchange, false, nil); err != nil {
		return nil, fmt.Errorf("bind queue: %w", err)
	}
	deliveries, err := ch.Consume(q.Name, "action-agent", false, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return deliveries, nil
}

// Start consumes in the background until ctx is cancelled. It never fails:
// connection problems are logged and retried.
func (c *DecisionConsumer) Start(ctx context.Context, handler func(ctx context.Context, msg *domain.DecisionMessage) error) error {
	go consumeUntilCancelled(ctx, c.url, "action-agent", c.setup, func(d amqp.Delivery) {
		var msg domain.DecisionMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil {
			slog.Warn("unmarshal decision msg", "err", err)
			_ = d.Nack(false, false)
			return
		}
		if err := handler(ctx, &msg); err != nil {
			slog.Warn("handle decision", "err", err)
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
	})
	return nil
}

// Close is a no-op: the connection is closed when Start's context is cancelled.
func (c *DecisionConsumer) Close() {}
