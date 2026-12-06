package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
)

// Publisher sends remediation events to the k8s.selfheal exchange.
type Publisher struct {
	link *publisherLink
}

// NewPublisher connects and declares the k8s.selfheal exchange. A broker that's
// down isn't an error: publishes reconnect.
// Returns nil (not error) when amqpURL is empty — callers should check for nil.
func NewPublisher(amqpURL string) (*Publisher, error) {
	if amqpURL == "" {
		return nil, nil
	}
	return &Publisher{link: newPublisherLink(amqpURL, "k8s.selfheal")}, nil
}

// PublishRemediation sends a remediation log event for downstream consumers (e.g. incident-manager).
func (p *Publisher) PublishRemediation(_ context.Context, log *domain.RemediationLog) error {
	if p == nil {
		return nil
	}
	body, err := json.Marshal(log)
	if err != nil {
		return fmt.Errorf("marshal remediation: %w", err)
	}
	routingKey := fmt.Sprintf("heal.%s", log.ActionType)
	return p.link.publish(context.Background(), routingKey, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

// Close shuts down the publisher connection.
func (p *Publisher) Close() {
	if p == nil {
		return
	}
	p.link.close()
}
