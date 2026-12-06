package rabbitmq

import (
	"context"
	"encoding/json"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/domain"
)

type DecisionPublisher struct {
	link *publisherLink
}

type InsightPublisher struct {
	link *publisherLink
}

// NewDecisionPublisher never fails on a broker that's down: publishes reconnect.
func NewDecisionPublisher(url string) (*DecisionPublisher, error) {
	return &DecisionPublisher{link: newPublisherLink(url, "analysis.decisions")}, nil
}

// NewInsightPublisher never fails on a broker that's down: publishes reconnect.
func NewInsightPublisher(url string) (*InsightPublisher, error) {
	return &InsightPublisher{link: newPublisherLink(url, "analysis.insights")}, nil
}

func publish(link *publisherLink, routingKey string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return link.publish(context.Background(), routingKey, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

func (p *DecisionPublisher) Publish(ctx context.Context, msg *domain.DecisionPublishMessage) error {
	return publish(p.link, "decision.generated", msg)
}

func (p *DecisionPublisher) Close() {
	p.link.close()
}

func (p *InsightPublisher) Publish(ctx context.Context, msg *domain.InsightPublishMessage) error {
	return publish(p.link, "insight.generated", msg)
}

func (p *InsightPublisher) Close() {
	p.link.close()
}
