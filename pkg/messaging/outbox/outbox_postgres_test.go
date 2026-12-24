//go:build integration

package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

func TestEnqueueWritesARealRow(t *testing.T) {
	ctx := context.Background()
	// outbox_events is a "metadata"-schema table referenced bare — search_path is set on every
	// pooled connection the same way Router.Begin does in the real deployment.
	pool := testkit.NewPostgres(t)

	aggregateID := uuid.New()
	err := Enqueue(ctx, pool, &Event{
		Topic:         "test.go.port.wave2",
		AggregateType: "test.entity",
		AggregateID:   aggregateID,
		Payload:       []byte(`{"hello":"world"}`),
	})
	require.NoError(t, err)

	var count int
	require.NoError(
		t,
		pool.QueryRow(ctx, "SELECT count(*) FROM meta_outbox_events WHERE aggregate_id = $1", aggregateID).
			Scan(&count),
	)
	require.Equal(t, 1, count, "got %d rows, want 1", count)
	_, _ = pool.Exec(ctx, "DELETE FROM meta_outbox_events WHERE aggregate_id = $1", aggregateID)
}

func TestRemoveOld(t *testing.T) {
	ctx := context.Background()
	pool := testkit.NewPostgres(t)
	add := func(name, topic, created, published string, lastError *string) {
		_, err := pool.Exec(ctx, `INSERT INTO meta_outbox_events
			(topic, aggregate_type, aggregate_id, payload, created_at, published_at, last_error)
			VALUES ($1, $2, gen_random_uuid(), '{}', now() - $3::interval, now() - $4::interval, $5)`,
			topic, name, created, published, lastError)
		require.NoError(t, err)
	}
	waiting := func(name, topic, created string) {
		_, err := pool.Exec(ctx, `INSERT INTO meta_outbox_events
			(topic, aggregate_type, aggregate_id, payload, created_at)
			VALUES ($1, $2, gen_random_uuid(), '{}', now() - $3::interval)`, topic, name, created)
		require.NoError(t, err)
	}
	left := func() []string {
		rows, err := pool.Query(ctx, `SELECT aggregate_type FROM meta_outbox_events ORDER BY 1`)
		require.NoError(t, err)
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return names
	}
	broken := "undecodable"
	add("done long ago", "a.b", "9 days", "8 days", nil)
	add("done just now", "a.b", "9 days", "1 day", nil)
	add("given up", AuditTopic, "9 days", "8 days", &broken)
	waiting("old event", "a.b", "8 days")
	waiting("new event", "a.b", "1 day")
	waiting("old audit entry", AuditTopic, "8 days")
	waiting("old job", JobTopic, "8 days")

	week := 7 * 24 * time.Hour
	removed, err := RemoveOld(ctx, pool, Removal{Keep: week})
	require.NoError(t, err)
	require.EqualValues(t, 1, removed)
	require.Equal(t, []string{
		"done just now", "given up", "new event", "old audit entry", "old event", "old job",
	}, left())

	removed, err = RemoveOld(ctx, pool, Removal{Keep: week, UnusedEvents: true})
	require.NoError(t, err)
	require.EqualValues(t, 1, removed)
	require.Equal(t, []string{
		"done just now", "given up", "new event", "old audit entry", "old job",
	}, left())

	// More than one batch.
	_, err = pool.Exec(
		ctx,
		`INSERT INTO meta_outbox_events (topic, aggregate_type, aggregate_id, payload, published_at)
		SELECT 'a.b', 'many', gen_random_uuid(), '{}', now() - interval '8 days' FROM generate_series(1, $1)`,
		removeBatch+1,
	)
	require.NoError(t, err)
	removed, err = RemoveOld(ctx, pool, Removal{Keep: week})
	require.NoError(t, err)
	require.EqualValues(t, removeBatch+1, removed)
}
