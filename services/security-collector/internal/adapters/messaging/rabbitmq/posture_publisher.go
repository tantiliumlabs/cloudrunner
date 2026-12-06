package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-collector/internal/core/ports"
)

type PublisherConfig struct {
	URL        string
	Exchange   string
	RoutingKey string
}

type PosturePublisher struct {
	link       *publisherLink
	routingKey string
}

func NewPosturePublisher(cfg PublisherConfig) (*PosturePublisher, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	if cfg.Exchange == "" {
		cfg.Exchange = "security.posture"
	}
	if cfg.RoutingKey == "" {
		cfg.RoutingKey = "posture.snapshot"
	}

	// A broker that's down isn't an error here: publishes reconnect.
	return &PosturePublisher{
		link:       newPublisherLink(cfg.URL, cfg.Exchange),
		routingKey: cfg.RoutingKey,
	}, nil
}

var _ ports.PostureSnapshotPublisher = (*PosturePublisher)(nil)

func (p *PosturePublisher) PublishPostureSnapshot(ctx context.Context, report *domain.SecurityPostureReport) error {
	if report == nil {
		return fmt.Errorf("report is nil")
	}

	payload, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("marshal posture report: %w", err)
	}

	return p.link.publish(ctx, p.routingKey, amqp.Publishing{
		ContentType:  "application/json",
		Body:         payload,
		DeliveryMode: amqp.Persistent,
		Timestamp:    time.Now(),
		Type:         "security.posture.snapshot",
		Headers: amqp.Table{
			"cluster_id": report.ClusterID,
			"report_id":  report.ID,
		},
	})
}

func (p *PosturePublisher) Close() error {
	p.link.close()
	return nil
}
