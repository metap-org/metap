//go:build integration

package app

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/messaging/outbox"
	"github.com/metap-org/metap/pkg/secrets"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/testkit"
)

// dsnByRef resolves a reference to the DSN of a test database.
type dsnByRef struct {
	secrets.EnvStore
	dsn map[string]string
}

func (d dsnByRef) DbCredentials(_ context.Context, ref string) (*secrets.DbCreds, error) {
	return &secrets.DbCreds{DSN: d.dsn[ref]}, nil
}

type tenantList []tenancy.TenantSummary

func (l tenantList) List(context.Context) ([]tenancy.TenantSummary, error) { return l, nil }

func TestTheAuditDrainOpensOnlyDatabasesThatNeedIt(t *testing.T) {
	ctx := context.Background()
	registry, dsns, tenants := tenancy.NewMemoryRegistry(), dsnByRef{
		dsn: map[string]string{},
	}, tenantList{}
	add := func(ref string, status tenancy.TenantStatus) uuid.UUID {
		id, strategy := uuid.New(), tenancy.DedicatedDbStrategy(ref)
		dsns.dsn[ref] = testkit.NewDatabaseURL(t)
		registry.Set(id, tenancy.TenantRouting{
			Status:   status,
			Strategy: strategy,
		})
		tenants = append(tenants, tenancy.TenantSummary{
			ID:       id,
			Status:   status,
			Strategy: strategy,
		})
		return id
	}
	add("idle", tenancy.StatusActive)
	add("suspended", tenancy.StatusSuspended)
	left := add("left", tenancy.StatusActive)
	router := tenancy.NewRouterForRegistry(testkit.NewPostgres(t), registry, dsns)

	// Another process wrote an entry to one of them.
	other, err := pgxpool.New(ctx, dsns.dsn["left"])
	require.NoError(t, err)
	defer other.Close()
	tx, err := other.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, audit.Enqueue(ctx, tx, audit.Entry{
		TenantID:   left,
		Entity:     "shop.things",
		RecordID:   uuid.New(),
		Action:     audit.ActionCreate,
		OccurredAt: time.Now(),
	}))
	require.NoError(t, tx.Commit(ctx))

	// Nobody opens this one, and its old rows go all the same.
	idle, err := pgxpool.New(ctx, dsns.dsn["idle"])
	require.NoError(t, err)
	defer idle.Close()
	_, err = idle.Exec(
		ctx,
		`INSERT INTO meta_outbox_events (topic, aggregate_type, aggregate_id, payload, published_at)
		VALUES ('x', 'x', gen_random_uuid(), '{}', now() - interval '8 days')`,
	)
	require.NoError(t, err)

	removal := outbox.Removal{Keep: 7 * 24 * time.Hour}
	require.NoError(t, sweepOutboxes(ctx, router, tenants, removal, true))
	var rows int
	require.NoError(t, idle.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events`).Scan(&rows))
	require.Zero(t, rows)
	require.Len(t, router.OpenDedicatedPools(), 1, "only the one with an entry")
	require.True(t, router.HasOpenPool(tenancy.DedicatedDbStrategy("left")))

	store := audit.NewTenantPostgresStore(router.PoolFor)
	require.NoError(t, audit.DrainAll(ctx, router.OpenDedicatedPools()[0], store))
	pending, err := audit.HasPending(ctx, other)
	require.NoError(t, err)
	require.False(t, pending)

	// An event is a reason to open it only for a service that sends events.
	require.NoError(t, outbox.Enqueue(ctx, idle, &outbox.Event{
		Topic:         "shop.things.record.created",
		AggregateType: "shop.things",
		AggregateID:   uuid.New(),
		Payload:       []byte("{}"),
	}))
	require.NoError(t, sweepOutboxes(ctx, router, tenants, removal, false))
	require.False(t, router.HasOpenPool(tenancy.DedicatedDbStrategy("idle")))
	require.NoError(t, sweepOutboxes(ctx, router, tenants, removal, true))
	require.True(t, router.HasOpenPool(tenancy.DedicatedDbStrategy("idle")))
}
