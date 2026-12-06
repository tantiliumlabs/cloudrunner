package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// AnomalyMessage is the payload published by k8s-monitor on the k8s.anomalies exchange.
type AnomalyMessage struct {
	ClusterID  string    `json:"cluster_id"`
	Metric     string    `json:"metric"`
	Value      float64   `json:"value"`
	ZScore     float64   `json:"z_score"`
	Baseline   float64   `json:"baseline"`
	Severity   string    `json:"severity"`
	Namespace  string    `json:"namespace,omitempty"`
	Resource   string    `json:"resource,omitempty"`
	Message    string    `json:"message"`
	DetectedAt time.Time `json:"detected_at"`
}

// HandlerFunc processes a single anomaly message.
type HandlerFunc func(ctx context.Context, msg AnomalyMessage) error

// Consumer reads from the k8s.anomalies exchange. Connecting happens in Start,
// which keeps reconnecting for as long as its context lives.
type Consumer struct {
	url     string
	handler HandlerFunc
}

// NewConsumer prepares a consumer of the k8s.anomalies exchange.
func NewConsumer(amqpURL string, handler HandlerFunc) (*Consumer, error) {
	if amqpURL == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	return &Consumer{url: amqpURL, handler: handler}, nil
}

func (c *Consumer) setup(ch *amqp.Channel) (<-chan amqp.Delivery, error) {
	if err := ch.ExchangeDeclare("k8s.anomalies", "topic", true, false, false, false, nil); err != nil {
		return nil, fmt.Errorf("declare exchange: %w", err)
	}
	q, err := ch.QueueDeclare("anomaly-detector.events", true, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("declare queue: %w", err)
	}
	if err := ch.QueueBind(q.Name, "anomaly.#", "k8s.anomalies", false, nil); err != nil {
		return nil, fmt.Errorf("bind queue: %w", err)
	}
	deliveries, err := ch.Consume(
		q.Name,
		"anomaly-detector",
		false, // manual ack
		false, false, false, nil,
	)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return deliveries, nil
}

// Start consumes messages. Blocks until ctx is cancelled; connection problems
// are logged and retried.
func (c *Consumer) Start(ctx context.Context) error {
	consumeUntilCancelled(ctx, c.url, "anomaly-detector", c.setup, func(d amqp.Delivery) {
		var msg AnomalyMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil {
			log.Printf("[consumer] unmarshal error: %v — nacking", err)
			_ = d.Nack(false, false)
			return
		}

		handlerCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := c.handler(handlerCtx, msg)
		cancel()

		if err != nil {
			log.Printf("[consumer] handler error for metric=%s cluster=%s: %v", msg.Metric, msg.ClusterID, err)
			_ = d.Nack(false, true) // requeue once
		} else {
			_ = d.Ack(false)
		}
	})
	return nil
}

// Close is a no-op: the connection is closed when Start's context is cancelled.
func (c *Consumer) Close() {}
