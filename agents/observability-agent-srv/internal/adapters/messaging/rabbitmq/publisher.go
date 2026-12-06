package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/domain"
)

const (
	TelemetryExchange   = "observability.telemetry"
	TelemetryRoutingKey = "telemetry.snapshot"
)

type Publisher struct {
	link *publisherLink
}

// NewPublisher prepares the publisher. A broker that's down isn't an error:
// publishes reconnect.
func NewPublisher(url string) (*Publisher, error) {
	if url == "" {
		return nil, fmt.Errorf("rabbitmq URL is required")
	}
	return &Publisher{link: newPublisherLink(url, TelemetryExchange)}, nil
}

func (p *Publisher) Publish(_ context.Context, msg *domain.TelemetryPublishMessage) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	return p.link.publish(context.Background(), TelemetryRoutingKey, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

func (p *Publisher) Close() error {
	p.link.close()
	return nil
}
