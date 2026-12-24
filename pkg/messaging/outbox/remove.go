package outbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// removeBatch bounds one DELETE, so the first run over a table that was never cleaned holds its locks
// briefly.
const removeBatch = 5_000

// Removal says which rows RemoveOld deletes.
type Removal struct {
	// Keep is how long a row stays after it was handled.
	Keep time.Duration
	// UnusedEvents also deletes events that nobody published for as long. It is for a deployment without
	// cmd/outbox-publisher, where they would wait forever. Audit entries and jobs that wait are never
	// deleted, as the service itself takes those.
	UnusedEvents bool
}

// RemoveOld deletes rows that have done their work and reports how many. An event holds a copy of the
// record, so without this the outbox keeps data that was changed or deleted long ago. A row that was given
// up on (last_error) stays: it can be the only copy of an audit entry.
func RemoveOld(ctx context.Context, db outboxExecutor, r Removal) (int64, error) {
	seconds := r.Keep.Seconds()
	removed, err := removeInBatches(ctx, db,
		`published_at < now() - $1 * interval '1 second' AND last_error IS NULL`, seconds)
	if err != nil || !r.UnusedEvents {
		return removed, err
	}
	unused, err := removeInBatches(
		ctx,
		db,
		`published_at IS NULL AND created_at < now() - $1 * interval '1 second' AND topic <> ALL($3)`,
		seconds,
		[]string{AuditTopic, JobTopic},
	)
	return removed + unused, err
}

func removeInBatches(
	ctx context.Context,
	db outboxExecutor,
	where string,
	seconds float64,
	more ...any,
) (int64, error) {
	var (
		total int64
		tag   pgconn.CommandTag
		err   error
	)
	for {
		// Another process that cleans the same table has the locked rows.
		tag, err = db.Exec(
			ctx,
			`DELETE FROM meta_outbox_events WHERE id = ANY(ARRAY(
				SELECT id FROM meta_outbox_events WHERE `+where+` LIMIT $2 FOR UPDATE SKIP LOCKED))`,
			append([]any{seconds, removeBatch}, more...)...,
		)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < removeBatch {
			return total, nil
		}
	}
}
