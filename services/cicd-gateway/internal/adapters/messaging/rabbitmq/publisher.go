package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

// Publisher sends pipeline run events to a RabbitMQ topic exchange.
type Publisher struct {
	link *publisherLink
}

// NewPublisher prepares the publisher and declares the event exchange. A broker
// that's down isn't an error: publishes reconnect.
func NewPublisher(url, exchange string) (*Publisher, error) {
	if url == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	if exchange == "" {
		exchange = "cicd.events"
	}
	return &Publisher{link: newPublisherLink(url, exchange)}, nil
}

// PublishRunEvent sends a pipeline run event with routing key pipeline.run.{status}.
func (p *Publisher) PublishRunEvent(ctx context.Context, run *domain.PipelineRun) error {
	body, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("marshal run event: %w", err)
	}
	routingKey := fmt.Sprintf("pipeline.run.%s", string(run.Status))
	return p.link.publish(ctx, routingKey, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

// PublishEvent sends payload as JSON with the given routing key.
func (p *Publisher) PublishEvent(ctx context.Context, routingKey string, payload interface{}) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal %s event: %w", routingKey, err)
	}
	return p.link.publish(ctx, routingKey, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

// Close releases AMQP resources.
func (p *Publisher) Close() error {
	p.link.close()
	return nil
}
