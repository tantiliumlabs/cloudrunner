package rabbitmq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/domain"
)

const (
	telemetryConsumerExchange = "observability.telemetry"
	telemetryConsumerQueue    = "analysis-agent.telemetry"
)

// TelemetryConsumer consumes from observability.telemetry. Connecting happens in Start, which keeps
// reconnecting for as long as its context lives, so a broker that's down at
// startup or restarts later doesn't stop it.
type TelemetryConsumer struct {
	url string
}

func NewTelemetryConsumer(url string) (*TelemetryConsumer, error) {
	if url == "" {
		return nil, fmt.Errorf("rabbitmq url is required")
	}
	return &TelemetryConsumer{url: url}, nil
}

func (c *TelemetryConsumer) setup(ch *amqp.Channel) (<-chan amqp.Delivery, error) {
	if err := ch.ExchangeDeclare(telemetryConsumerExchange, "topic", true, false, false, false, nil); err != nil {
		return nil, fmt.Errorf("declare exchange: %w", err)
	}
	q, err := ch.QueueDeclare(telemetryConsumerQueue, true, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("declare queue: %w", err)
	}
	if err := ch.QueueBind(q.Name, "telemetry.#", telemetryConsumerExchange, false, nil); err != nil {
		return nil, fmt.Errorf("bind queue: %w", err)
	}
	deliveries, err := ch.Consume(q.Name, "analysis-agent", false, false, false, false, nil)
	if err != nil {
		return nil, fmt.Errorf("consume: %w", err)
	}
	return deliveries, nil
}

// Start consumes in the background until ctx is cancelled. It never fails:
// connection problems are logged and retried.
func (c *TelemetryConsumer) Start(ctx context.Context, handler func(ctx context.Context, clusterID string, metrics map[string]float64) error) error {
	go consumeUntilCancelled(ctx, c.url, "analysis-agent", c.setup, func(d amqp.Delivery) {
		var msg domain.TelemetryPublishMessage
		if err := json.Unmarshal(d.Body, &msg); err != nil {
			slog.Warn("unmarshal telemetry msg", "err", err)
			_ = d.Nack(false, false)
			return
		}
		metrics := telemetryToMetrics(msg)
		if err := handler(ctx, msg.ClusterID, metrics); err != nil {
			slog.Warn("handle telemetry", "err", err)
			_ = d.Nack(false, true)
			return
		}
		_ = d.Ack(false)
	})
	return nil
}

// Close is a no-op: the connection is closed when Start's context is cancelled.
func (c *TelemetryConsumer) Close() {}

func telemetryToMetrics(msg domain.TelemetryPublishMessage) map[string]float64 {
	s := msg.Snapshot
	return map[string]float64{
		"cpu_usage_pct":         s.CPUUsagePct,
		"memory_usage_pct":      s.MemoryUsagePct,
		"failed_pod_count":      float64(s.FailedPodCount),
		"crash_loop_count":      float64(s.CrashLoopCount),
		"health_score":          s.HealthScore,
		"security_score":        s.SecurityScore,
		"api_server_latency_ms": s.APIServerLatencyMs,
		"network_rx_bytes_ps":   s.NetworkRxBytesPS,
		"network_tx_bytes_ps":   s.NetworkTxBytesPS,
		"estimated_cost_usd_hr": s.EstimatedCostUSDHr,
		"pipeline_success_rate": s.PipelineSuccessRate,
		"active_incidents":      float64(s.ActiveIncidents),
	}
}
