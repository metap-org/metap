package events

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metap-org/metap/pkg/messaging/outbox"
)

// Tx is what an emit needs: the business transaction (or any executor that shares its
// search_path), so the event row commits or rolls back with the write that caused it.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Event is a custom domain event a service emits through the outbox. Payload is any
// JSON-marshalable value — prefer a named struct with json tags so consumers can Decode it.
type Event struct {
	// Topic like "billing.invoice.paid": namespaced, dot-separated, no wildcards, and not a
	// platform record/workflow topic (see ValidateTopic).
	Topic         string
	AggregateType string
	AggregateID   uuid.UUID
	Payload       any
}

// Emit validates and enqueues a custom event in tx. It is the supported way for a service's own
// handler to publish: never publish to RabbitMQ directly from a service (a crash after the
// business commit would lose the event), and never build an outbox.Event by hand.
func Emit(ctx context.Context, tx Tx, event Event) error {
	if err := ValidateTopic(event.Topic); err != nil {
		return err
	}
	if event.AggregateType == "" || event.AggregateID == uuid.Nil {
		return fmt.Errorf("event %q needs an aggregate type and id", event.Topic)
	}
	return EmitRaw(ctx, tx, event.Topic, event.AggregateType, event.AggregateID, event.Payload)
}

// fromContext is a payload that also says who asked for it, such as the request of a job.
type fromContext interface {
	FromContext(ctx context.Context) any
}

// EmitRaw enqueues without checking the topic: for the platform's own emitters, which use reserved
// topics Emit refuses (workflow and record events, the cron dispatcher).
func EmitRaw(
	ctx context.Context,
	tx Tx,
	topic, aggregateType string,
	aggregateID uuid.UUID,
	payload any,
) error {
	if !outbox.Wanted(topic) {
		return nil
	}
	if p, ok := payload.(fromContext); ok {
		payload = p.FromContext(ctx)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshaling %s payload: %w", topic, err)
	}
	return outbox.Enqueue(ctx, tx, &outbox.Event{
		Topic:         topic,
		AggregateType: aggregateType,
		AggregateID:   aggregateID,
		Payload:       raw,
	})
}

// EmitTransitioned enqueues <entity>.workflow.transitioned. Platform-internal: called from the
// workflow write path.
func EmitTransitioned(ctx context.Context, tx Tx, entity string, p Transitioned) error {
	p.Version = PayloadVersion
	return EmitRaw(ctx, tx, WorkflowTransitioned(entity), entity, p.RecordID, p)
}

// EmitRecord enqueues <entity>.record.<action>. Platform-internal: called from CRUD's write path.
func EmitRecord(
	ctx context.Context,
	tx Tx,
	entity string,
	action RecordAction,
	p RecordEvent,
) error {
	p.Version = PayloadVersion
	return EmitRaw(ctx, tx, Record(entity, action), entity, p.RecordID, p)
}
