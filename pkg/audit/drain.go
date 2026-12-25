package audit

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/outbox"
)

// Recorder is what the drain writes entries into; PostgresStore is the production one. RecordOnce
// must be idempotent per id: the drain may deliver a row twice.
type Recorder interface {
	RecordOnce(ctx context.Context, tenantID, id uuid.UUID, entry Entry) error
}

// Pending is an entry with the id of the outbox row that it waits in.
type Pending struct {
	ID    uuid.UUID
	Entry Entry
}

// batchRecorder is a Recorder that takes several entries of a tenant at once, and none of them when it fails. An
// entry on its own costs two transactions, which is too slow for a service that writes much.
type batchRecorder interface {
	RecordAllOnce(ctx context.Context, tenantID uuid.UUID, entries []Pending) error
}

// tryRecorder is a batchRecorder that can also leave the entries when another drain writes to the same chain just now.
// It mostly has the same ones, and whoever waits for it does all of them again for nothing.
type tryRecorder interface {
	TryRecordAllOnce(ctx context.Context, tenantID uuid.UUID, entries []Pending) error
}

// mover is a Recorder that may keep a tenant's trail in the database whose outbox is drained. It then writes entries and
// removes them there in one transaction, so two drains with the same rows write each once and neither does it for nothing.
type mover interface {
	Move(
		ctx context.Context,
		from *pgxpool.Pool,
		tenantID uuid.UUID,
		entries []Pending,
		wait bool,
	) (bool, error)
}

// ErrChainBusy is the answer of TryRecordAllOnce when somebody else writes to the chain. Nothing was written.
var ErrChainBusy = errors.New("audit: another process writes to the chain")

// Drain moves up to batch pending audit entries from pool's outbox into rec and marks them done,
// and reports how many it handled. It holds no database connection while rec writes (rec has its
// own transaction, usually on the same pool), so drains never wait on each other for one; two
// drains may both pick a row, and RecordOnce makes the second a no-op.
//
// A row that cannot be understood is marked done with its error kept in last_error rather than
// retried forever; a row rec fails on stays pending with attempts raised, and is retried.
func Drain(ctx context.Context, pool *pgxpool.Pool, rec Recorder, batch int) (int, error) {
	return drain(ctx, pool, rec, batch, recordGroup)
}

type groupRecorder = func(context.Context, *pgxpool.Pool, Recorder, []Pending) (int, error)

func drain(
	ctx context.Context,
	pool *pgxpool.Pool,
	rec Recorder,
	batch int,
	record groupRecorder,
) (int, error) {
	waiting, err := takePending(ctx, pool, batch)
	if err != nil {
		return 0, err
	}
	handled := 0
	for len(waiting) > 0 {
		// One tenant at a time. A shared database has the entries of many.
		n := 1
		for n < len(waiting) && waiting[n].Entry.TenantID == waiting[0].Entry.TenantID {
			n++
		}
		recorded, err := record(ctx, pool, rec, waiting[:n])
		handled += recorded
		if err != nil {
			return handled, err
		}
		waiting = waiting[n:]
	}
	return handled, nil
}

func takePending(ctx context.Context, pool *pgxpool.Pool, batch int) ([]Pending, error) {
	rows, err := pool.Query(
		ctx,
		`SELECT id, payload FROM meta_outbox_events WHERE published_at IS NULL AND topic = $1 ORDER BY created_at, id LIMIT $2`,
		Topic,
		batch,
	)
	if err != nil {
		return nil, err
	}
	type row struct {
		ID      uuid.UUID
		Payload []byte
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return nil, err
	}
	waiting := make([]Pending, 0, len(found))
	for _, r := range found {
		entry, err := decodePending(r.Payload)
		if err == nil {
			waiting = append(waiting, Pending{
				ID:    r.ID,
				Entry: entry,
			})
			continue
		}
		slog.ErrorContext(
			ctx,
			"dropping an audit entry that cannot be decoded",
			"outbox_id",
			r.ID,
			standard.LogError,
			err,
		)
		if _, err := pool.Exec(
			ctx,
			`UPDATE meta_outbox_events SET published_at = now(), last_error = $2 WHERE id = $1`,
			r.ID,
			"undecodable: "+err.Error(),
		); err != nil {
			return nil, err
		}
	}
	return waiting, nil
}

// tryGroup is recordGroup for a drain that comes again soon.
func tryGroup(
	ctx context.Context,
	pool *pgxpool.Pool,
	rec Recorder,
	entries []Pending,
) (int, error) {
	if to, ok := rec.(mover); ok {
		moved, err := to.Move(ctx, pool, entries[0].Entry.TenantID, entries, false)
		switch {
		case errors.Is(err, ErrChainBusy):
			return 0, nil
		case ctx.Err() != nil:
			return 0, ctx.Err()
		case err != nil:
			return recordGroup(ctx, pool, rec, entries)
		case moved:
			return len(entries), nil
		}
	}
	if try, ok := rec.(tryRecorder); ok {
		err := try.TryRecordAllOnce(ctx, entries[0].Entry.TenantID, entries)
		if err == nil {
			return len(entries), markDone(ctx, pool, entries)
		}
		if errors.Is(err, ErrChainBusy) {
			return 0, nil
		}
		if ctx.Err() != nil {
			return 0, err
		}
	}
	return recordGroup(ctx, pool, rec, entries)
}

// recordGroup writes entries of one tenant into rec, all at once if rec can do that. When it fails they go one by
// one, so that only the entry that cannot be written stays behind.
func recordGroup(
	ctx context.Context,
	pool *pgxpool.Pool,
	rec Recorder,
	entries []Pending,
) (int, error) {
	if to, ok := rec.(mover); ok {
		moved, err := to.Move(ctx, pool, entries[0].Entry.TenantID, entries, true)
		if moved && err == nil {
			return len(entries), nil
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		// What cannot be written is found below.
	}
	if all, ok := rec.(batchRecorder); ok && len(entries) > 1 {
		err := all.RecordAllOnce(ctx, entries[0].Entry.TenantID, entries)
		if err == nil {
			return len(entries), markDone(ctx, pool, entries)
		}
		if ctx.Err() != nil {
			return 0, err
		}
		slog.WarnContext(ctx, "failed to record audit entries together, trying each",
			"count", len(entries), standard.LogError, err)
	}
	handled := 0
	for i, e := range entries {
		if err := rec.RecordOnce(ctx, e.Entry.TenantID, e.ID, e.Entry); err != nil {
			slog.ErrorContext(
				ctx,
				"failed to record audit entry, will retry",
				"outbox_id",
				e.ID,
				"entity",
				e.Entry.Entity,
				standard.LogError,
				err,
			)
			if _, err := pool.Exec(
				ctx,
				`UPDATE meta_outbox_events SET attempts = attempts + 1, last_error = $2 WHERE id = $1`,
				e.ID,
				err.Error(),
			); err != nil {
				return handled, err
			}
			continue
		}
		if err := markDone(ctx, pool, entries[i:i+1]); err != nil {
			return handled, err
		}
		handled++
	}
	return handled, nil
}

func markDone(ctx context.Context, pool *pgxpool.Pool, entries []Pending) error {
	ids := make([]uuid.UUID, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	return outbox.MarkDone(ctx, pool, ids)
}

// HasPending reports whether the outbox behind db holds audit entries for the drain.
func HasPending(ctx context.Context, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
},
) (bool, error) {
	var pending bool
	err := db.QueryRow(
		ctx,
		`SELECT EXISTS (SELECT 1 FROM meta_outbox_events WHERE published_at IS NULL AND topic = $1)`,
		Topic,
	).Scan(&pending)
	return pending, err
}

// DrainAll drains pool until nothing is pending (or ctx ends); for tests and one-shot tools.
func DrainAll(ctx context.Context, pool *pgxpool.Pool, rec Recorder) error {
	for {
		n, err := Drain(ctx, pool, rec, 100)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
}

// RunDrain polls every pool pools returns (the shared one, plus a dedicated database per tenant
// that has one) until ctx ends. A full batch is followed soon by the next; otherwise it waits
// poll. A failure of one pool is logged and the others carry on. rec is called from several goroutines
// when the pools are of several servers, see outbox.Rounds.
func RunDrain(
	ctx context.Context,
	pools func(context.Context) ([]*pgxpool.Pool, error),
	rec Recorder,
	poll time.Duration,
	batch int,
) {
	outbox.Rounds(ctx, pools, poll, func(limited context.Context, p *pgxpool.Pool) bool {
		n, err := drain(limited, p, rec, batch, tryGroup)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			slog.ErrorContext(limited, "draining audit entries", standard.LogError, err)
		}
		outbox.Looked(p, n, err)
		return err == nil && n >= batch
	})
}
