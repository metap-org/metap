// Package eventbus is the publish/subscribe trait + RabbitMQ impl. RabbitEventBus is the only impl
// today; the point of the interface is that a second one is a new implementation, not a rewrite of
// every call site.
package eventbus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/metap-org/metap/pkg/kit/standard"
)

const exchange = "metap.events"

// originalRoutingKeyHeader stamps the message's true original routing key onto a retry-tier
// publish.
const originalRoutingKeyHeader = "x-original-routing-key"

// RetryPolicy is a per-message retry-with-backoff schedule for ConsumedEvent.RetryOrGiveUp.
type RetryPolicy struct {
	Delays []time.Duration
}

// ConsumedEvent is a message received from EventBus.Subscribe, already parsed as JSON. Must be
// acked (or nacked) exactly once.
type ConsumedEvent struct {
	RoutingKey string
	Payload    json.RawMessage

	delivery     amqp.Delivery
	retryChannel *amqp.Channel
	queue        string
}

// MessageID is the identity the publisher gave this event (for an outbox event, the outbox row's id),
// or "" when it had none. It is the same on every delivery and every republish of the event, so a
// consumer that must not act twice on one event keys on it.
func (e *ConsumedEvent) MessageID() string { return e.delivery.MessageId }

func (e *ConsumedEvent) Ack() error {
	return e.delivery.Ack(false)
}

// Nack: requeue=true for a transient failure worth retrying, false for a message that will
// never succeed.
func (e *ConsumedEvent) Nack(requeue bool) error {
	return e.delivery.Nack(false, requeue)
}

// AckLogged acks and logs a failure instead of dropping it. A failed ack means the channel is
// gone and the broker will redeliver, so there is nothing more to do here — but it must be
// visible, because it is the sign of duplicate deliveries a handler should be idempotent against.
func (e *ConsumedEvent) AckLogged() {
	if err := e.Ack(); err != nil {
		slog.Warn(
			"event ack failed; the broker will redeliver it",
			standard.LogRoutingKey,
			e.RoutingKey,
			standard.LogError,
			err,
		)
	}
}

// NackLogged is Nack with the same failure logging as AckLogged.
func (e *ConsumedEvent) NackLogged(requeue bool) {
	if err := e.Nack(requeue); err != nil {
		slog.Warn(
			"event nack failed; the broker will redeliver it",
			standard.LogRoutingKey,
			e.RoutingKey,
			"requeue",
			requeue,
			standard.LogError,
			err,
		)
	}
}

// RetryCount reads straight from the AMQP x-death header RabbitMQ itself maintains (one entry
// per distinct queue a message has been dead-lettered from), so it stays correct even across a
// process restart mid-retry.
func (e *ConsumedEvent) RetryCount() uint32 {
	deaths, ok := e.delivery.Headers["x-death"].([]interface{})
	if !ok {
		return 0
	}
	return uint32(len(deaths))
}

// RetryOrGiveUp retries this message with backoff per policy, or gives up (final DLQ) once every
// delay in it is exhausted. Always resolves the original delivery one way or the other.
func (e *ConsumedEvent) RetryOrGiveUp(ctx context.Context, policy *RetryPolicy) error {
	attempt := int(e.RetryCount())
	if attempt >= len(policy.Delays) {
		slog.WarnContext(
			ctx,
			"retry attempts exhausted, routed to dead-letter queue",
			standard.LogQueue,
			e.queue,
			standard.LogAttempt,
			attempt,
		)
		return e.Nack(false)
	}

	return e.republishToTier(ctx, attempt+1)
}

// RetryOrGiveUpLogged is RetryOrGiveUp with the same failure logging as AckLogged. A failed retry
// or give-up means the broker will redeliver the original, so the handler must stay idempotent; the
// failure must not vanish, because it is the sign of a retry loop that is not making progress.
func (e *ConsumedEvent) RetryOrGiveUpLogged(ctx context.Context, policy *RetryPolicy) {
	if err := e.RetryOrGiveUp(ctx, policy); err != nil {
		slog.WarnContext(
			ctx,
			"event retry or give-up failed; the broker will redeliver it",
			standard.LogRoutingKey,
			e.RoutingKey,
			standard.LogQueue,
			e.queue,
			standard.LogError,
			err,
		)
	}
}

// Defer sends the message back after policy's first delay, however many times it has been deferred:
// for work that is not failing, only not this consumer's to do yet. Use it only where whatever it
// waits for must end by itself, as there is no giving up. Resolves the original delivery unless it
// returns an error.
func (e *ConsumedEvent) Defer(ctx context.Context, policy *RetryPolicy) error {
	if policy == nil || len(policy.Delays) == 0 {
		return fmt.Errorf("eventbus: Defer needs a retry policy with a delay")
	}
	return e.republishToTier(ctx, 1)
}

// republishToTier publishes the message to retry tier n (1-based) and acks the original.
func (e *ConsumedEvent) republishToTier(ctx context.Context, n int) error {
	retryQueue := fmt.Sprintf("%s.retry.%d", e.queue, n)
	headers := amqp.Table{}
	for k, v := range e.delivery.Headers {
		headers[k] = v
	}
	headers[originalRoutingKeyHeader] = e.RoutingKey
	sent, err := e.retryChannel.PublishWithDeferredConfirmWithContext(
		ctx,
		"",
		retryQueue,
		false,
		false,
		amqp.Publishing{
			MessageId:    e.delivery.MessageId, // the same event, so the same identity
			DeliveryMode: amqp.Persistent,
			Headers:      headers,
			Body:         e.Payload,
		},
	)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	if err := confirmed(ctx, sent); err != nil {
		return err
	}
	return e.Ack()
}

// Outgoing is one event of a batch. ID is its identity, as MessageID gives it to consumers.
type Outgoing struct {
	ID      string
	Topic   string
	Payload json.RawMessage
}

// BatchPublisher is an EventBus that takes many messages at once: one error, or nil, for each.
type BatchPublisher interface {
	PublishBatch(ctx context.Context, messages []Outgoing) []error
}

// EventBus is the backend-agnostic publish/subscribe trait.
type EventBus interface {
	Publish(ctx context.Context, topic string, payload json.RawMessage) error
	// Subscribe declares a durable queue named queue, binds it to the shared topic exchange
	// with routingKey (AMQP wildcards */# allowed), and returns a channel of deliveries.
	// retryPolicy, when non-nil, additionally declares one retry-tier queue per Delays entry.
	Subscribe(
		ctx context.Context,
		queue, routingKey string,
		retryPolicy *RetryPolicy,
	) (<-chan *ConsumedEvent, error)
	Close() error
}
