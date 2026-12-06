package rabbitmq

import (
	"context"

	amqp "github.com/rabbitmq/amqp091-go"
)

// AnomalyExchange feeds the anomaly-detector and incident-manager pipeline.
const AnomalyExchange = "k8s.anomalies"

// AnomalyPublisher publishes health issues to the k8s.anomalies exchange.
type AnomalyPublisher struct {
	link *publisherLink
}

// NewAnomalyPublisher never fails on a broker that's down: publishes reconnect.
func NewAnomalyPublisher(url string) *AnomalyPublisher {
	return &AnomalyPublisher{link: newPublisherLink(url, AnomalyExchange)}
}

// Publish sends one JSON message with the given routing key.
func (p *AnomalyPublisher) Publish(ctx context.Context, routingKey string, body []byte) error {
	return p.link.publish(ctx, routingKey, amqp.Publishing{ContentType: "application/json", Body: body})
}

// Close releases the connection.
func (p *AnomalyPublisher) Close() {
	p.link.close()
}
