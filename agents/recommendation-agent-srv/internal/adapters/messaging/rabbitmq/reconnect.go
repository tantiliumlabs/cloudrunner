package rabbitmq

// Why this file exists: amqp091-go never reconnects by itself. When the broker
// restarts, a consumer's delivery channel just closes and a publisher's channel
// returns ErrClosed from then on, so without this a RabbitMQ restart silently
// stops the service's messaging until its pod is restarted. RabbitMQ on dev has
// no persistent storage, so exchanges and queues must be redeclared as well.
//
// Each service in this repo is its own module, so this file is copied into each
// one; keep the copies the same.

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	brokerDialTimeout = 5 * time.Second
	brokerHeartbeat   = 10 * time.Second
	consumeBackoffMin = time.Second
	consumeBackoffMax = 30 * time.Second
)

func dialBroker(url string) (*amqp.Connection, error) {
	return amqp.DialConfig(url, amqp.Config{
		Heartbeat: brokerHeartbeat,
		Locale:    "en_US",
		Dial:      amqp.DefaultDial(brokerDialTimeout),
	})
}

// consumeUntilCancelled keeps a consumer running for the life of ctx, redialling
// with backoff when the broker can't be reached or the connection drops. setup
// runs on every new channel and must redeclare what it needs. Blocks until ctx
// is cancelled.
func consumeUntilCancelled(
	ctx context.Context,
	url, name string,
	setup func(*amqp.Channel) (<-chan amqp.Delivery, error),
	handle func(amqp.Delivery),
) {
	backoff := consumeBackoffMin
	for ctx.Err() == nil {
		connected, err := consumeOnce(ctx, url, name, setup, handle)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = consumeBackoffMin
		}
		slog.Warn("rabbitmq consumer disconnected, reconnecting", "consumer", name, "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if !connected {
			backoff = min(backoff*2, consumeBackoffMax)
		}
	}
}

// consumeOnce runs one connection's lifetime. connected reports whether it got
// as far as consuming, so the caller knows whether to reset its backoff.
func consumeOnce(
	ctx context.Context,
	url, name string,
	setup func(*amqp.Channel) (<-chan amqp.Delivery, error),
	handle func(amqp.Delivery),
) (connected bool, err error) {
	conn, err := dialBroker(url)
	if err != nil {
		return false, fmt.Errorf("dial rabbitmq: %w", err)
	}
	defer conn.Close()

	ch, err := conn.Channel()
	if err != nil {
		return false, fmt.Errorf("open channel: %w", err)
	}
	deliveries, err := setup(ch)
	if err != nil {
		return false, err
	}
	slog.Info("rabbitmq consumer connected", "consumer", name)

	for {
		select {
		case <-ctx.Done():
			return true, nil
		case d, ok := <-deliveries:
			if !ok {
				return true, fmt.Errorf("delivery channel closed")
			}
			handle(d)
		}
	}
}
