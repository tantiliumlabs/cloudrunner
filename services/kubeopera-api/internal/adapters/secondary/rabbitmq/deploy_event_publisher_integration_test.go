package rabbitmq

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"go.uber.org/zap"
)

// Runs against a real RabbitMQ: TEST_RABBITMQ_URL=amqp://guest:guest@localhost:5672/
// Skipped otherwise. Proves a consumer bound the way the platform's other
// consumers bind (topic exchange + routing key) receives app.deployed.
func TestAppDeployedReachesABoundConsumer(t *testing.T) {
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("TEST_RABBITMQ_URL not set")
	}
	exchange := "apps.events.test." + time.Now().Format("150405.000000")

	conn, err := amqp.Dial(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ch, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ch.Close() }()
	// Same arguments the publisher declares with (durable, not auto-delete):
	// RabbitMQ rejects a re-declaration with different ones.
	if err := ch.ExchangeDeclare(exchange, "topic", true, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ch.ExchangeDelete(exchange, false, false) }()
	q, err := ch.QueueDeclare("", false, true, true, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.QueueBind(q.Name, "app.#", exchange, false, nil); err != nil {
		t.Fatal(err)
	}
	deliveries, err := ch.Consume(q.Name, "", true, true, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}

	p := NewDeployEventPublisher(url, exchange, zap.NewNop())
	p.Start()
	p.PublishDeployed(context.Background(), event("evt-live"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p.Close(ctx)

	select {
	case d := <-deliveries:
		var m AppDeployedMessage
		if err := json.Unmarshal(d.Body, &m); err != nil {
			t.Fatal(err)
		}
		if d.RoutingKey != "app.deployed" || d.MessageId != "evt-live" || m.EventID != "evt-live" || m.AppName != "api" {
			t.Fatalf("unexpected delivery: key=%s id=%s %+v", d.RoutingKey, d.MessageId, m)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no app.deployed delivered")
	}
}
