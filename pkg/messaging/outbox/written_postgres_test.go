//go:build integration

package outbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

func TestOnlyDatabasesWithNewRowsAreLookedAtOften(t *testing.T) {
	ctx := context.Background()
	one, two := testkit.NewPostgres(t), testkit.NewPostgres(t)
	pools := []*pgxpool.Pool{one, two}
	enqueue := func(topic string) {
		tx, err := one.Begin(ctx)
		require.NoError(t, err)
		// A savepoint, as the write path has.
		inner, err := tx.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, Enqueue(ctx, inner, &Event{
			Topic:         topic,
			AggregateType: "x",
			AggregateID:   uuid.New(),
			Payload:       []byte("{}"),
		}))
		require.NoError(t, inner.Commit(ctx))
		require.NoError(t, tx.Commit(ctx))
	}

	always := Watch{}
	require.Equal(t, pools, always.Due(pools))
	require.Equal(t, pools, always.Due(pools))

	w := Watch{Idle: time.Hour}
	require.Equal(t, pools, w.Due(pools), "what was there before")
	require.Empty(t, w.Due(pools))
	enqueue("shop.order.record.created")
	require.Equal(t, []*pgxpool.Pool{one}, w.Due(pools))
	require.Equal(t, []*pgxpool.Pool{one}, w.Due(pools), "the transaction may commit later")

	// As if all of this was a while ago.
	written.mu.Lock()
	for name := range written.last {
		written.last[name] = time.Now().Add(-writtenLately)
	}
	written.mu.Unlock()
	require.Empty(t, w.Due(pools))
	Looked(two, 1, nil)
	require.Equal(t, []*pgxpool.Pool{two}, w.Due(pools))

	// One that cannot be read is looked at again soon, also by the other drains.
	written.mu.Lock()
	clear(written.last)
	written.mu.Unlock()
	other := Watch{Idle: time.Hour}
	other.Due(pools)
	Looked(two, 0, errors.New("no database"))
	require.Empty(t, w.Due(pools))
	time.Sleep(firstPause)
	require.Equal(t, []*pgxpool.Pool{two}, w.Due(pools))
	Looked(two, 0, errors.New("no database"))
	time.Sleep(firstPause)
	require.Empty(t, w.Due(pools), "the pause grows")
	time.Sleep(firstPause)
	require.Equal(t, []*pgxpool.Pool{two}, w.Due(pools))
	Looked(two, 0, nil)
	require.Equal(t, []*pgxpool.Pool{two}, other.Due(pools))

	// A pool that was closed and opened again is looked at once.
	written.mu.Lock()
	clear(written.last)
	written.mu.Unlock()
	require.Empty(t, w.Due([]*pgxpool.Pool{two}))
	require.Equal(t, []*pgxpool.Pool{one}, w.Due(pools))
}

// The drains ask this all the time, also when many events wait that nobody publishes.
func TestWhatWaitsIsFoundByAnIndex(t *testing.T) {
	ctx, pool := context.Background(), testkit.NewPostgres(t)
	_, err := pool.Exec(
		ctx,
		`INSERT INTO meta_outbox_events (topic, aggregate_type, aggregate_id, payload)
		SELECT 'shop.order.record.created', 'x', gen_random_uuid(), '{}' FROM generate_series(1, 5000)`,
	)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `ANALYZE meta_outbox_events`)
	require.NoError(t, err)
	rows, err := pool.Query(ctx, `EXPLAIN SELECT id, payload FROM meta_outbox_events
		WHERE published_at IS NULL AND topic = 'job.queued' ORDER BY created_at, id LIMIT 100`)
	require.NoError(t, err)
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		plan += line + "\n"
	}
	require.NoError(t, rows.Err())
	require.Contains(t, plan, "meta_outbox_events_waiting_idx")
	require.NotContains(t, plan, "Sort", "the index has the order too")
}
