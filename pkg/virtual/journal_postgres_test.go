//go:build integration

package virtual_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/testkit"
	"github.com/metap-org/metap/pkg/virtual"
)

type poolTx struct{ pool *pgxpool.Pool }

func (p poolTx) Begin(ctx context.Context, _ uuid.UUID) (pgx.Tx, error) { return p.pool.Begin(ctx) }

func TestPgJournalQueuesTheAuditEntryAndTheRecordEvent(t *testing.T) {
	pool := testkit.NewPostgres(t)
	ctx := context.Background()
	tenant, id := uuid.New(), uuid.New()

	err := virtual.PgJournal{Tx: poolTx{pool}}.Record(ctx, virtual.Written{
		Tenant: tenant,
		Entity: "ext.events",
		Action: audit.ActionCreate,
		Event:  events.RecordCreated,
		After:  map[string]any{"kind": "login"},
		Record: virtual.Record{
			ID:      id,
			Version: 1,
		},
		Version: 1,
	})
	require.NoError(t, err)

	var auditRows, eventRows int
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events WHERE topic = $1 AND aggregate_id = $2`, audit.Topic, id).
			Scan(&auditRows),
	)
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events WHERE topic = $1 AND aggregate_id = $2`, events.Record("ext.events", events.RecordCreated), id).
			Scan(&eventRows),
	)
	require.Equal(t, 1, auditRows)
	require.Equal(t, 1, eventRows)
}
