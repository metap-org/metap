package eventbus

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// RabbitEventBus is the only EventBus impl today.
type RabbitEventBus struct {
	conn    *amqp.Connection
	channel *amqp.Channel
}

// ConnectRabbitEventBus dials url and declares the shared topic exchange.
func ConnectRabbitEventBus(url string) (*RabbitEventBus, error) {
	conn, err := amqp.Dial(url)
	if err != nil {
		return nil, err
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := ch.ExchangeDeclare(
		exchange,
		amqp.ExchangeTopic,
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		_ = conn.Close()
		return nil, err
	}
	slog.Info("connected to rabbitmq", "exchange", exchange)
	return &RabbitEventBus{
		conn:    conn,
		channel: ch,
	}, nil
}

func (b *RabbitEventBus) Publish(ctx context.Context, topic string, payload json.RawMessage) error {
	err := b.channel.PublishWithContext(ctx, exchange, topic, false, false, amqp.Publishing{
		ContentType:  standard.MediaTypeJSON,
		MessageId:    messageIDFrom(ctx),
		DeliveryMode: amqp.Persistent,
		Body:         payload,
	})
	if err != nil {
		return err
	}
	slog.DebugContext(ctx, "published event", "topic", topic)
	return nil
}

// prefetchCount bounds how many unacked deliveries the broker will push ahead of the consumer.
const prefetchCount = 20

func (b *RabbitEventBus) Subscribe(
	ctx context.Context,
	queue, routingKey string,
	retryPolicy *RetryPolicy,
) (<-chan *ConsumedEvent, error) {
	// A dedicated channel per subscription — consuming holds a channel open for the stream's
	// whole lifetime, and sharing b.channel with Publish would let a slow consumer stall
	// publishes on the same connection.
	ch, err := b.conn.Channel()
	if err != nil {
		return nil, err
	}

	if err := declareQueues(ch, queue, routingKey, retryPolicy); err != nil {
		return nil, err
	}

	if err := ch.Qos(prefetchCount, 0, false); err != nil {
		return nil, err
	}

	deliveries, err := ch.Consume(queue, queue, false, false, false, false, nil)
	if err != nil {
		return nil, err
	}
	slog.InfoContext(
		ctx,
		"subscribed",
		standard.LogQueue,
		queue,
		standard.LogRoutingKey,
		routingKey,
	)

	out := make(chan *ConsumedEvent)
	go forward(ctx, ch, queue, deliveries, out)
	return out, nil
}

func (b *RabbitEventBus) Close() error {
	_ = b.channel.Close()
	return b.conn.Close()
}

// declareQueues declares the queue, its dead-letter queue and one retry tier per delay.
func declareQueues(ch *amqp.Channel, queue, routingKey string, retryPolicy *RetryPolicy) error {
	dlqName := queue + ".dlq"
	if _, err := ch.QueueDeclare(dlqName, true, false, false, false, nil); err != nil {
		return err
	}
	queueArgs := amqp.Table{
		"x-dead-letter-exchange":    "",
		"x-dead-letter-routing-key": dlqName,
	}
	if _, err := ch.QueueDeclare(queue, true, false, false, false, queueArgs); err != nil {
		return err
	}
	if err := ch.QueueBind(queue, routingKey, exchange, false, nil); err != nil {
		return err
	}
	if retryPolicy == nil {
		return nil
	}
	// Retry tiers: <queue>.retry.1, <queue>.retry.2, ... — a message sits there until its
	// x-message-ttl expires, at which point RabbitMQ dead-letters it back onto queue (the
	// classic TTL+DLX "delay queue" pattern).
	for i, delay := range retryPolicy.Delays {
		tierArgs := amqp.Table{
			"x-message-ttl":             delay.Milliseconds(),
			"x-dead-letter-exchange":    "",
			"x-dead-letter-routing-key": queue,
		}
		tier := queue + ".retry." + strconv.Itoa(i+1)
		if _, err := ch.QueueDeclare(tier, true, false, false, false, tierArgs); err != nil {
			return err
		}
	}
	return nil
}

// forward turns deliveries into events until the broker closes the stream or ctx ends.
func forward(
	ctx context.Context,
	ch *amqp.Channel,
	queue string,
	deliveries <-chan amqp.Delivery,
	out chan<- *ConsumedEvent,
) {
	defer close(out)
	for delivery := range deliveries {
		var payload json.RawMessage
		if err := json.Unmarshal(delivery.Body, &payload); err != nil {
			slog.WarnContext(
				ctx,
				"dropping malformed message, routed to dead-letter queue",
				standard.LogQueue,
				queue,
				standard.LogError,
				err,
			)
			_ = delivery.Nack(false, false)
			continue
		}
		rk := delivery.RoutingKey
		if orig, ok := delivery.Headers[originalRoutingKeyHeader].(string); ok {
			rk = orig
		}
		select {
		case out <- &ConsumedEvent{
			RoutingKey:   rk,
			Payload:      payload,
			delivery:     delivery,
			retryChannel: ch,
			queue:        queue,
		}:
		case <-ctx.Done():
			return
		}
	}
}
