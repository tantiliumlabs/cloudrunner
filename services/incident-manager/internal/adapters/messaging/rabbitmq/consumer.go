package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// AnomalyMessage is the payload from the k8s.anomalies/k8s.selfheal exchanges.
type AnomalyMessage struct {
	ClusterID  string    `json:"cluster_id"`
	Metric     string    `json:"metric"`
	Value      float64   `json:"value"`
	ZScore     float64   `json:"z_score"`
	Severity   string    `json:"severity"`
	Namespace  string    `json:"namespace,omitempty"`
	Resource   string    `json:"resource,omitempty"`
	Message    string    `json:"message"`
	DetectedAt time.Time `json:"detected_at"`
}

// SecurityPostureMessage is the payload from the security.posture exchange --
// a point-in-time snapshot published by security-collector (see
// security-collector's PosturePublisher / security-api's SecurityPostureReport).
// Only the fields this consumer actually needs are decoded.
type SecurityPostureMessage struct {
	ID              string    `json:"id"`
	ClusterID       string    `json:"cluster_id"`
	Timestamp       time.Time `json:"timestamp"`
	OverallScore    float64   `json:"overall_score"`
	Vulnerabilities struct {
		CriticalCount int `json:"critical_count"`
		HighCount     int `json:"high_count"`
	} `json:"vulnerabilities"`
	Compliance struct {
		FailingWorkloads int `json:"failing_workloads"`
	} `json:"compliance"`
}

// AppSignalMessage is kubeopera-api's app.signal on the apps.events
// exchange: one tenant app went bad or recovered.
type AppSignalMessage struct {
	Type         string    `json:"type"`
	SignalID     string    `json:"signal_id"`
	DetectedAt   time.Time `json:"detected_at"`
	TenantID     string    `json:"tenant_id"`
	CloudSpaceID string    `json:"cloud_space_id"`
	AppID        string    `json:"app_id"`
	AppName      string    `json:"app_name"`
	Namespace    string    `json:"namespace"`
	Kind         string    `json:"kind"`
	Severity     string    `json:"severity"`
	Summary      string    `json:"summary"`
	Evidence     []struct {
		Kind  string `json:"kind"`
		Label string `json:"label"`
		Ref   string `json:"ref"`
	} `json:"evidence"`
}

// AppDeployedMessage is kubeopera-api's app.deployed: one change to a
// tenant app. Only the fields this consumer needs are decoded.
type AppDeployedMessage struct {
	EventID      string    `json:"event_id"`
	OccurredAt   time.Time `json:"occurred_at"`
	TenantID     string    `json:"tenant_id"`
	CloudSpaceID string    `json:"cloud_space_id"`
	AppID        string    `json:"app_id"`
	AppName      string    `json:"app_name"`
	Kind         string    `json:"kind"`
	Version      string    `json:"version"`
	Image        string    `json:"image"`
	Commit       string    `json:"commit"`
	Actor        struct {
		Email string `json:"email"`
	} `json:"actor"`
}

// AppHandlers process apps.events messages. A nil *AppHandlers leaves the
// exchange unbound.
type AppHandlers struct {
	Signal   func(ctx context.Context, msg AppSignalMessage) error
	Deployed func(ctx context.Context, msg AppDeployedMessage) error
}

const appsExchange = "apps.events"

// HandlerFunc processes a single anomaly/self-heal message.
type HandlerFunc func(ctx context.Context, msg AnomalyMessage) error

// PostureHandlerFunc processes a single security posture snapshot.
type PostureHandlerFunc func(ctx context.Context, msg SecurityPostureMessage) error

// Consumer reads from the k8s.anomalies, k8s.selfheal, and security.posture exchanges.
type Consumer struct {
	conn           *amqp.Connection
	channel        *amqp.Channel
	handler        HandlerFunc
	postureHandler PostureHandlerFunc
	appHandlers    *AppHandlers
}

// NewConsumer connects to RabbitMQ and sets up the bindings.
func NewConsumer(amqpURL string, handler HandlerFunc, postureHandler PostureHandlerFunc, appHandlers *AppHandlers) (*Consumer, error) {
	conn, err := amqp.Dial(amqpURL)
	if err != nil {
		return nil, fmt.Errorf("dial rabbitmq: %w", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("open channel: %w", err)
	}

	// Without a prefetch limit, the broker pushes every ready message down
	// the channel as fast as the network allows, regardless of how fast
	// Start's single-goroutine loop can process them -- confirmed live as
	// an OOM: draining an 8k-message backlog against this service's 128Mi
	// limit crashed the pod immediately. Bounding in-flight unacked
	// messages keeps memory bounded no matter how large the backlog gets.
	const prefetchCount = 20
	if err := ch.Qos(prefetchCount, 0, false); err != nil {
		ch.Close()
		conn.Close()
		return nil, fmt.Errorf("set qos: %w", err)
	}

	for _, exchange := range []string{"k8s.anomalies", "k8s.selfheal", "security.posture", appsExchange} {
		if err := ch.ExchangeDeclare(exchange, "topic", true, false, false, false, nil); err != nil {
			ch.Close()
			conn.Close()
			return nil, fmt.Errorf("declare exchange %s: %w", exchange, err)
		}
	}

	q, err := ch.QueueDeclare("incident-manager.events", true, false, false, false, nil)
	if err != nil {
		ch.Close()
		conn.Close()
		return nil, fmt.Errorf("declare queue: %w", err)
	}

	for _, binding := range []struct{ exchange, key string }{
		{"k8s.anomalies", "anomaly.#"},
		{"k8s.selfheal", "heal.#"},
		{"security.posture", "posture.#"},
	} {
		if err := ch.QueueBind(q.Name, binding.key, binding.exchange, false, nil); err != nil {
			ch.Close()
			conn.Close()
			return nil, fmt.Errorf("bind %s/%s: %w", binding.exchange, binding.key, err)
		}
	}

	// Bindings outlive the process on this durable queue, so turning app
	// incidents off has to unbind, not just skip binding.
	for _, key := range []string{"app.signal", "app.deployed"} {
		bind := ch.QueueBind
		if appHandlers == nil {
			bind = func(name, key, exchange string, noWait bool, args amqp.Table) error {
				return ch.QueueUnbind(name, key, exchange, args)
			}
		}
		if err := bind(q.Name, key, appsExchange, false, nil); err != nil {
			_ = ch.Close()
			_ = conn.Close()
			return nil, fmt.Errorf("bind %s/%s: %w", appsExchange, key, err)
		}
	}

	return &Consumer{conn: conn, channel: ch, handler: handler, postureHandler: postureHandler, appHandlers: appHandlers}, nil
}

// Start begins consuming messages. Blocks until ctx is cancelled.
func (c *Consumer) Start(ctx context.Context) error {
	deliveries, err := c.channel.Consume("incident-manager.events", "incident-manager", false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("consume: %w", err)
	}

	log.Println("[consumer] incident-manager listening on k8s.anomalies + k8s.selfheal + security.posture")

	for {
		select {
		case <-ctx.Done():
			return nil
		case d, ok := <-deliveries:
			if !ok {
				return fmt.Errorf("delivery channel closed")
			}

			var err error
			if d.Exchange == appsExchange {
				handlerCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				err = c.handleApps(handlerCtx, d)
				cancel()
			} else if d.Exchange == "security.posture" {
				var msg SecurityPostureMessage
				if jsonErr := json.Unmarshal(d.Body, &msg); jsonErr != nil {
					_ = d.Nack(false, false)
					continue
				}
				if c.postureHandler == nil {
					_ = d.Ack(false)
					continue
				}
				handlerCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				err = c.postureHandler(handlerCtx, msg)
				cancel()
			} else if d.Exchange == "k8s.selfheal" {
				// A remediation report, not an anomaly. anomaly-detector sends
				// one for every anomaly, so decoding these as anomalies opened
				// a second, blank incident each time.
				_ = d.Ack(false)
				continue
			} else {
				var msg AnomalyMessage
				if jsonErr := json.Unmarshal(d.Body, &msg); jsonErr != nil {
					_ = d.Nack(false, false)
					continue
				}
				handlerCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				err = c.handler(handlerCtx, msg)
				cancel()
			}

			if err != nil {
				if d.Redelivered {
					// Already retried once and failed again -- almost
					// certainly a permanent error (bad data, a bug), not a
					// transient one. Requeuing again would spin forever,
					// redelivering the same message instantly: confirmed
					// live as the mechanism behind a real crash loop, a
					// backlog of malformed messages pegged the consumer in
					// a tight nack/redeliver loop on every single one.
					log.Printf("[consumer] handler error (giving up after retry): %v", err)
					_ = d.Nack(false, false)
				} else {
					log.Printf("[consumer] handler error (will retry once): %v", err)
					_ = d.Nack(false, true)
				}
			} else {
				_ = d.Ack(false)
			}
		}
	}
}

// handleApps dispatches an apps.events delivery by routing key. Malformed
// messages are acked and dropped: retrying cannot fix them.
func (c *Consumer) handleApps(ctx context.Context, d amqp.Delivery) error {
	if c.appHandlers == nil {
		return nil // still queued from before the binding was removed
	}
	switch d.RoutingKey {
	case "app.signal":
		var msg AppSignalMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil || c.appHandlers.Signal == nil {
			return nil
		}
		return c.appHandlers.Signal(ctx, msg)
	case "app.deployed":
		var msg AppDeployedMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil || c.appHandlers.Deployed == nil {
			return nil
		}
		return c.appHandlers.Deployed(ctx, msg)
	}
	return nil
}

// Close shuts down the consumer connection.
func (c *Consumer) Close() {
	if c.channel != nil {
		c.channel.Close()
	}
	if c.conn != nil {
		c.conn.Close()
	}
}
