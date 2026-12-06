package rabbitmq

import (
	"context"
	"encoding/json"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/action-agent-srv/internal/core/domain"
)

type OutcomePublisher struct {
	link *publisherLink
}

// NewOutcomePublisher never fails on a broker that's down: publishes reconnect.
func NewOutcomePublisher(url string) (*OutcomePublisher, error) {
	return &OutcomePublisher{link: newPublisherLink(url, "action.outcomes")}, nil
}

func (p *OutcomePublisher) Publish(ctx context.Context, outcome *domain.ActionOutcome) error {
	body, err := json.Marshal(outcome)
	if err != nil {
		return err
	}
	routingKey := "outcome." + string(outcome.Status)
	return p.link.publish(ctx, routingKey, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

func (p *OutcomePublisher) Close() {
	p.link.close()
}
