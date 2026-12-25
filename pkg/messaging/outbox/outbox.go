package outbox

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// AuditTopic is the topic of an audit-trail entry written to the outbox in its business
// transaction. It is never published to the broker: the audit drain (pkg/audit) takes those rows
// into the tenant's hash chain, and the publisher leaves them alone.
const AuditTopic = "audit.entry"

// JobTopic is the topic of a job for the service's own queue (pkg/jobs/queue), written in the transaction
// that asked for it. Like an audit entry it is never published to the broker.
const JobTopic = "job.queued"

type Event struct {
	Topic         string
	AggregateType string
	AggregateID   uuid.UUID
	Payload       json.RawMessage
}

// wanted is nil when each event is written.
var wanted atomic.Pointer[func(topic string) bool]

// Only says which events this process writes from now on, by their topic. An event that nobody reads costs as much as
// a small record: it is written, marked and deleted. nil writes all of them, as before the first call. Audit entries
// and jobs are always written.
func Only(want func(topic string) bool) {
	if want == nil {
		wanted.Store(nil)
		return
	}
	wanted.Store(&want)
}

// Wanted reports whether a row with this topic is written.
func Wanted(topic string) bool {
	want := wanted.Load()
	return want == nil || topic == AuditTopic || topic == JobTopic || (*want)(topic)
}

type outboxExecutor interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Enqueue writes one outbox row in the same transaction as the business write — the
// write half of the outbox pattern. The drain/publish half is a separate worker.
// An event that Only leaves out is not written.
func Enqueue(ctx context.Context, executor outboxExecutor, event *Event) error {
	if !Wanted(event.Topic) {
		return nil
	}
	// Bare table name, deliberately not schema-qualified — relies on the caller's connection
	// search_path already including "metadata" (Router.Begin's convention).
	// An id that grows with the time puts rows next to each other in the indexes of this table and of the history. It
	// also keeps the rows of one transaction in their order, as they have the same created_at.
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	_, err = executor.Exec(
		ctx,
		"INSERT INTO meta_outbox_events (topic, aggregate_type, aggregate_id, payload, id) VALUES ($1, $2, $3, $4, $5)",
		event.Topic,
		event.AggregateType,
		event.AggregateID,
		event.Payload,
		id,
	)
	if err != nil {
		return err
	}
	noteWritten(executor)
	slog.DebugContext(
		ctx,
		"outbox event enqueued",
		"topic",
		event.Topic,
		"aggregate_id",
		event.AggregateID,
	)
	return nil
}

// MarkDone marks rows as handled. Several processes may do it for the same rows at the same time: whoever comes second
// leaves a row alone, and nobody waits for the other.
func MarkDone(ctx context.Context, db outboxExecutor, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := db.Exec(ctx, `
		UPDATE meta_outbox_events SET published_at = now(), last_error = NULL WHERE id = ANY(ARRAY(
			SELECT id FROM meta_outbox_events WHERE id = ANY($1) AND published_at IS NULL
			FOR UPDATE SKIP LOCKED))`, ids)
	return err
}
