package rabbitmq

import (
	"context"
	"encoding/json"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/feedback-agent-srv/internal/core/domain"
)

type FeedbackPublisher struct {
	link *publisherLink
}

// NewFeedbackPublisher never fails on a broker that's down: publishes reconnect.
func NewFeedbackPublisher(url string) (*FeedbackPublisher, error) {
	return &FeedbackPublisher{link: newPublisherLink(url, "feedback.signals")}, nil
}

func (p *FeedbackPublisher) Publish(ctx context.Context, sig *domain.FeedbackSignal) error {
	body, err := json.Marshal(sig)
	if err != nil {
		return err
	}
	return p.link.publish(ctx, "signal."+sig.Signal, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

func (p *FeedbackPublisher) Close() {
	p.link.close()
}
