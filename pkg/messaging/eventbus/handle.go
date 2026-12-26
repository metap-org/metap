package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/observe/spans"
)

// Message is what a consumer's handler sees of one delivery: the routing key, the JSON payload and
// the identity the publisher gave it. The handler never acks or nacks: it returns an error and
// Handle settles the delivery (like an HTTP handler returning an error instead of writing a status).
type Message struct {
	RoutingKey string
	Payload    json.RawMessage
	// ID is the publisher's message id (for an outbox event, the outbox row's id), or "". It is the same
	// on every redelivery, so a handler that must not act twice keys on it.
	ID string
	// Retries is how many times the broker has already dead-lettered this message.
	Retries uint32
}

// MessageHandler handles one message. Return nil when it is done, or when the message is not for it (a
// routing key it ignores is not an error). Return Permanent(err) for a message that will never succeed.
// Any other error is taken as transient (a dependency briefly down): the message goes back to the queue.
type MessageHandler func(ctx context.Context, msg Message) error

type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// Permanent marks err as one retrying cannot fix (a payload that does not parse, a record that is gone):
// the message is dropped, not requeued forever. nil stays nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent says whether err (or anything it wraps) was marked by Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// Handle adapts a MessageHandler to the Handler RunResilientConsumer takes: nil acks, Permanent drops,
// anything else requeues. A failed ack or nack is logged, never lost.
func Handle(h MessageHandler) Handler {
	return func(ctx context.Context, event *ConsumedEvent) {
		around, span := spans.Enter(ctx, spans.Consumer, "event "+event.RoutingKey,
			slog.String("event", event.MessageID()))
		err := h(around, Message{
			RoutingKey: event.RoutingKey,
			Payload:    event.Payload,
			ID:         event.MessageID(),
			Retries:    event.RetryCount(),
		})
		problem := ""
		if err != nil {
			problem = "not handled"
		}
		span.End(problem)
		settle(around, err, event.RoutingKey, event.AckLogged, event.NackLogged)
	}
}

func settle(
	ctx context.Context,
	err error,
	routingKey string,
	ack func(),
	nack func(requeue bool),
) {
	switch {
	case err == nil:
		ack()
	case IsPermanent(err):
		slog.ErrorContext(
			ctx,
			"event dropped: it can never be handled",
			standard.LogRoutingKey,
			routingKey,
			standard.LogError,
			err,
		)
		nack(false)
	default:
		slog.WarnContext(
			ctx,
			"event not handled, requeueing",
			standard.LogRoutingKey,
			routingKey,
			standard.LogError,
			err,
		)
		nack(true)
	}
}
