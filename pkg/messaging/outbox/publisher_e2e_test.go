//go:build integration

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/metap-org/metap/pkg/testkit"
	"github.com/stretchr/testify/require"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/metap-org/metap/pkg/messaging/eventbus/eventbusmock"
	"github.com/stretchr/testify/mock"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testkit.NewPostgres(t)
	return pool
}

// publishRecorder is a MockEventBus that accepts every topic except failTopic and remembers
// the ones it was given; the test only exercises the Postgres side of publishPending.
func publishRecorder(t *testing.T, failTopic string) (*eventbusmock.EventBus, *[]string) {
	var published []string
	bus := eventbusmock.NewEventBus(t)
	bus.EXPECT().Publish(mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, topic string, _ json.RawMessage) error {
			if topic == failTopic {
				return errors.New("simulated publish failure")
			}
			published = append(published, topic)
			return nil
		}).Maybe()
	return bus, &published
}

func insertOutboxRow(t *testing.T, pool *pgxpool.Pool, topic string) uuid.UUID {
	id := uuid.New()
	_, err := pool.Exec(
		context.Background(),
		"INSERT INTO meta_outbox_events (id, topic, aggregate_type, aggregate_id, payload) VALUES ($1, $2, $3, $4, $5)",
		id,
		topic,
		"test.entity",
		uuid.New(),
		[]byte(`{"hello":"world"}`),
	)
	require.NoError(t, err)
	t.Cleanup(
		func() { _, _ = pool.Exec(context.Background(), "DELETE FROM meta_outbox_events WHERE id = $1", id) },
	)
	return id
}

func TestPublishPendingPublishesAnUnpublishedRowAndMarksItDone(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	topic := "test.go.port.outbox." + uuid.NewString()
	id := insertOutboxRow(t, pool, topic)

	bus, published := publishRecorder(t, "")
	allPublished, err := publishPending(ctx, pool, bus, 100)
	require.NoError(t, err)
	require.True(t, allPublished, "expected all rows published")
	found := false
	for _, p := range *published {
		if p == topic {
			found = true
		}
	}
	require.True(t, found, "expected %q to have been published, got %v", topic, *published)

	var publishedAt *string
	require.NoError(
		t,
		pool.QueryRow(ctx, "SELECT published_at::text FROM meta_outbox_events WHERE id = $1", id).
			Scan(&publishedAt),
	)
	require.NotNil(t, publishedAt, "expected published_at to be set")
}

func TestPublishPendingLeavesAFailedRowUnpublishedAndRecordsTheError(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	topic := "test.go.port.outbox.fail." + uuid.NewString()
	id := insertOutboxRow(t, pool, topic)

	bus, _ := publishRecorder(t, topic)
	allPublished, err := publishPending(ctx, pool, bus, 100)
	require.NoError(t, err)
	require.False(t, allPublished, "expected allPublished = false")

	var publishedAt *string
	var attempts int
	var lastError *string
	require.NoError(
		t,
		pool.QueryRow(ctx, "SELECT published_at::text, attempts, last_error FROM meta_outbox_events WHERE id = $1", id).
			Scan(&publishedAt, &attempts, &lastError),
	)
	require.Nil(t, publishedAt, "expected published_at to stay NULL after a publish failure")
	require.Equal(t, 1, attempts, "expected attempts = 1, got %d", attempts)
	require.NotNil(t, lastError, "expected last_error to be recorded")
	require.NotEqual(t, "", *lastError, "expected last_error to be recorded")
}

func TestPublishPendingDoesNotRepublishAnAlreadyPublishedRow(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	topic := "test.go.port.outbox.already." + uuid.NewString()
	id := insertOutboxRow(t, pool, topic)
	_, err := pool.Exec(ctx, "UPDATE meta_outbox_events SET published_at = now() WHERE id = $1", id)
	require.NoError(t, err)

	bus, published := publishRecorder(t, "")
	_, err = publishPending(ctx, pool, bus, 100)
	require.NoError(t, err)
	for _, p := range *published {
		require.NotEqual(t, topic, p, "an already-published row must not be republished")
	}
}

// An audit entry in the outbox is the audit drain's: the publisher never sends it to the broker and
// leaves it pending.
func TestPublishPendingLeavesAuditEntriesToTheAuditDrain(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	id := insertOutboxRow(t, pool, AuditTopic)

	bus, published := publishRecorder(t, "")
	allPublished, err := publishPending(ctx, pool, bus, 100)
	require.NoError(t, err)
	require.True(t, allPublished)
	require.NotContains(t, *published, AuditTopic)

	var publishedAt *string
	require.NoError(
		t,
		pool.QueryRow(ctx, "SELECT published_at::text FROM meta_outbox_events WHERE id = $1", id).
			Scan(&publishedAt),
	)
	require.Nil(t, publishedAt, "the row is still pending for the drain")
}
