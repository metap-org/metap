//go:build integration

package action

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

func testSink(t *testing.T) (Sink, *pgxpool.Pool) {
	t.Helper()
	pool := testkit.NewPostgres(t)
	router := tenancy.NewSingleDatabaseRouter(pool, secrets.EnvStore{})
	return NewSink(router), pool
}

func countOutbox(t *testing.T, pool *pgxpool.Pool, aggregate uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(
		t,
		pool.QueryRow(context.Background(), "SELECT count(*) FROM meta_outbox_events WHERE aggregate_id = $1", aggregate).
			Scan(&n),
	)
	return n
}

func TestTheSinkEnqueuesEveryEventInOneTransaction(t *testing.T) {
	sink, pool := testSink(t)
	aggregate := uuid.New()
	evs := []events.Event{
		{
			Topic:         "waf.zone.verified",
			AggregateType: "waf.zones",
			AggregateID:   aggregate,
			Payload:       map[string]any{"ok": true},
		},
		{Topic: "waf.zone.activated", AggregateType: "waf.zones", AggregateID: aggregate},
	}
	err := sink.Atomic(context.Background(), uuid.New(), func(_ context.Context, w Writer) error {
		return w.Events(evs)
	})
	require.NoError(t, err)
	require.Equal(t, 2, countOutbox(t, pool, aggregate))
}

func TestOneBadEventInABatchLeavesNoneOfThemInTheOutbox(t *testing.T) {
	sink, pool := testSink(t)
	aggregate := uuid.New()
	err := sink.Atomic(context.Background(), uuid.New(), func(_ context.Context, w Writer) error {
		return w.Events([]events.Event{
			{Topic: "waf.zone.verified", AggregateType: "waf.zones", AggregateID: aggregate},
			{Topic: "NOT A TOPIC", AggregateType: "waf.zones", AggregateID: aggregate},
		})
	})
	require.Error(t, err)
	require.Equal(
		t,
		0,
		countOutbox(t, pool, aggregate),
		"the first event rolled back with the second",
	)
}

func TestAnErrorFromTheWorkRollsBackTheEventsAlreadyEnqueued(t *testing.T) {
	sink, pool := testSink(t)
	aggregate := uuid.New()
	boom := errors.New("the work failed after enqueuing")
	err := sink.Atomic(context.Background(), uuid.New(), func(_ context.Context, w Writer) error {
		if err := w.Events(
			[]events.Event{
				{Topic: "waf.zone.verified", AggregateType: "waf.zones", AggregateID: aggregate},
			},
		); err != nil {
			return err
		}
		return boom
	})
	require.ErrorIs(t, err, boom)
	require.Equal(t, 0, countOutbox(t, pool, aggregate))
}

func countAudit(t *testing.T, pool *pgxpool.Pool, record uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(
		t,
		pool.QueryRow(context.Background(), "SELECT count(*) FROM meta_outbox_events WHERE topic = $1 AND aggregate_id = $2", audit.Topic, record).
			Scan(&n),
	)
	return n
}

func TestTheSinkWritesAuditEntriesInTheSameTransactionAsTheEvents(t *testing.T) {
	sink, pool := testSink(t)
	tenant, record := uuid.New(), uuid.New()
	entry := audit.Entry{
		TenantID:   tenant,
		Entity:     "waf.zones",
		RecordID:   record,
		Action:     audit.ActionCustom,
		OccurredAt: time.Now().UTC(),
	}

	boom := errors.New("fails after both were written")
	err := sink.Atomic(context.Background(), tenant, func(_ context.Context, w Writer) error {
		if err := w.Audit([]audit.Entry{entry}); err != nil {
			return err
		}
		if err := w.Events(
			[]events.Event{
				{Topic: "waf.zone.verified", AggregateType: "waf.zones", AggregateID: record},
			},
		); err != nil {
			return err
		}
		return boom
	})
	require.ErrorIs(t, err, boom)
	require.Equal(t, 0, countAudit(t, pool, record), "a rolled-back unit leaves no audit entry")
	require.Equal(t, 0, countOutbox(t, pool, record))

	require.NoError(
		t,
		sink.Atomic(context.Background(), tenant, func(_ context.Context, w Writer) error {
			return w.Audit([]audit.Entry{entry})
		}),
	)
	require.Equal(t, 1, countAudit(t, pool, record), "a committed unit has its audit entry")
}

// A step that panics (a nil dereference in a handler) must not leave its transaction open: the HTTP
// layer recovers the panic and carries on, but the connection the unit holds would never go back to
// the pool and its locks would stay.
func TestAPanickingStepReleasesItsConnection(t *testing.T) {
	sink, pool := testSink(t)
	for name, run := range map[string]func(){
		"tenant": func() {
			_ = sink.Atomic(context.Background(), uuid.New(), func(context.Context, Writer) error { panic("boom") })
		},
		"shared": func() {
			_ = sink.(SharedSink).AtomicShared(context.Background(), func(context.Context, Writer) error { panic("boom") })
		},
	} {
		require.Panics(t, run, name)
		require.Eventually(
			t,
			func() bool { return pool.Stat().AcquiredConns() == 0 },
			2*time.Second,
			20*time.Millisecond,
			"%s: the panicking unit still holds a connection",
			name,
		)
	}
}
