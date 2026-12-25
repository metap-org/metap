//go:build integration

package audit

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pendingCount(t *testing.T, s *PostgresStore) int {
	t.Helper()
	var n int
	pool, err := s.poolFor(context.Background(), uuid.Nil)
	require.NoError(t, err)
	require.NoError(t, pool.QueryRow(
		context.Background(),
		`SELECT count(*) FROM meta_outbox_events WHERE topic = $1 AND published_at IS NULL`,
		Topic,
	).Scan(&n))
	return n
}

func sampleEntry(tenant uuid.UUID, action AuditAction) Entry {
	name := "zone.verified"
	return Entry{
		TenantID:         tenant,
		Entity:           "waf.zones",
		RecordID:         uuid.New(),
		Action:           action,
		TransitionAction: &name,
		Diff:             JsonObject{"detail": json.RawMessage(`{"ok":true}`)},
		OccurredAt:       time.Now().UTC(),
	}
}

// An entry written to the outbox is not in the chain until the drain moves it, and then lands
// once, in the tenant's chain, which still verifies.
func TestAnEnqueuedEntryReachesTheChainThroughTheDrain(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant := uuid.New()
	e := sampleEntry(tenant, ActionCustom)
	require.NoError(t, Enqueue(ctx, pool, e))
	require.Equal(t, 1, pendingCount(t, s))

	rows, err := s.Search(ctx, tenant, SearchQuery{})
	require.NoError(t, err)
	require.Empty(t, rows, "not in the chain before the drain")

	require.NoError(t, DrainAll(ctx, pool, s))
	require.Equal(t, 0, pendingCount(t, s))
	rows, err = s.Search(ctx, tenant, SearchQuery{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "action", rows[0].Action)
	require.Equal(t, "zone.verified", *rows[0].TransitionAction)

	report, err := s.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	require.True(t, report.OK, "%+v", report)
}

// A row delivered twice (the drain died between writing the entry and marking the row) lands once.
func TestDrainingTheSameRowTwiceWritesItOnce(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant := uuid.New()
	require.NoError(t, Enqueue(ctx, pool, sampleEntry(tenant, ActionCustom)))

	var id uuid.UUID
	var payload []byte
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT id, payload FROM meta_outbox_events WHERE topic = $1 AND published_at IS NULL`, Topic).
			Scan(&id, &payload),
	)
	entry, err := decodePending(payload)
	require.NoError(t, err)
	require.NoError(t, s.RecordOnce(ctx, tenant, id, entry))
	// the crash: the entry is in the chain, the row is still pending
	require.Equal(t, 1, pendingCount(t, s))
	require.NoError(t, DrainAll(ctx, pool, s))

	rows, err := s.Search(ctx, tenant, SearchQuery{})
	require.NoError(t, err)
	require.Len(t, rows, 1, "the redelivered row did not write a second entry")
	require.Equal(t, id, rows[0].ID, "the entry carries the outbox row's id")
	report, err := s.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	require.True(t, report.OK)
}

// Entries keep the order they were enqueued in, in the database's one chain.
func TestTheDrainKeepsEntriesInOneVerifiedChain(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	a, b := uuid.New(), uuid.New()
	for i := 0; i < 5; i++ {
		require.NoError(t, Enqueue(ctx, pool, sampleEntry(a, ActionCustom)))
		require.NoError(t, Enqueue(ctx, pool, sampleEntry(b, ActionCustom)))
	}
	require.NoError(t, DrainAll(ctx, pool, s))
	report, err := s.VerifyChain(ctx, a)
	require.NoError(t, err)
	require.True(t, report.OK)
	require.EqualValues(t, 10, report.Checked)
}

// A row that cannot be decoded is set aside with its error, not retried forever and not blocking
// the entries behind it.
func TestAnUndecodableRowIsSetAsideAndDoesNotBlockTheOthers(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant := uuid.New()
	_, err := pool.Exec(
		ctx,
		`INSERT INTO meta_outbox_events (topic, aggregate_type, aggregate_id, payload) VALUES ($1, 'x', $2, '{"v":1,"entry":{"action":"nonsense"}}')`,
		Topic,
		uuid.New(),
	)
	require.NoError(t, err)
	require.NoError(t, Enqueue(ctx, pool, sampleEntry(tenant, ActionCustom)))

	require.NoError(t, DrainAll(ctx, pool, s))
	require.Equal(t, 0, pendingCount(t, s))
	var failed int
	require.NoError(
		t,
		pool.QueryRow(ctx, `SELECT count(*) FROM meta_outbox_events WHERE topic = $1 AND last_error LIKE 'undecodable%'`, Topic).
			Scan(&failed),
	)
	require.Equal(t, 1, failed)
	rows, err := s.Search(ctx, tenant, SearchQuery{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
}

// One entry that the database refuses stays behind alone, though entries are written many at a time.
func TestAnEntryThatCannotBeWrittenHoldsUpNoOther(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant := uuid.New()
	for i := range 6 {
		e := sampleEntry(tenant, ActionCustom)
		if i == 2 {
			tooLong := strings.Repeat("x", 500)
			e.TransitionAction = &tooLong
		}
		require.NoError(t, Enqueue(ctx, pool, e))
	}
	n, err := Drain(ctx, pool, s, 100)
	require.NoError(t, err)
	require.Equal(t, 5, n)
	require.Equal(t, 1, pendingCount(t, s))
	var attempts int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT attempts FROM meta_outbox_events WHERE last_error IS NOT NULL`).Scan(&attempts))
	require.Equal(t, 1, attempts)
	report, err := s.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	require.True(t, report.OK, "%+v", report)
	require.EqualValues(t, 5, report.Checked)
}

// Several processes drain the same database, and each entry is in the chain once.
func TestDrainsOfTheSameDatabaseWriteEachEntryOnce(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant := uuid.New()
	const entries = 250
	for range entries {
		require.NoError(t, Enqueue(ctx, pool, sampleEntry(tenant, ActionUpdate)))
	}
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() { assert.NoError(t, DrainAll(ctx, pool, s)) })
	}
	group.Wait()
	require.Equal(t, 0, pendingCount(t, s))
	report, err := s.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	require.True(t, report.OK, "%+v", report)
	require.EqualValues(t, entries, report.Checked)
}

// Whoever finds another process at the chain leaves the entries to it, and a chain without a head is not busy.
func TestADrainDoesNotWaitForTheChain(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant := uuid.New()
	drainOnce := func() int {
		n, err := drain(ctx, pool, s, 10, tryGroup)
		require.NoError(t, err)
		return n
	}
	require.NoError(t, Enqueue(ctx, pool, sampleEntry(tenant, ActionUpdate)))
	require.Equal(t, 1, drainOnce())
	require.Zero(t, pendingCount(t, s))

	require.NoError(t, Enqueue(ctx, pool, sampleEntry(tenant, ActionUpdate)))
	other, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	require.NoError(t, err)
	defer other.Close(ctx)
	_, err = other.Exec(ctx, "BEGIN; "+lockHead)
	require.NoError(t, err)
	require.Zero(t, drainOnce())
	require.Equal(t, 1, pendingCount(t, s))
	_, err = other.Exec(ctx, "ROLLBACK")
	require.NoError(t, err)
	require.Equal(t, 1, drainOnce())

	report, err := s.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	require.True(t, report.OK, "%+v", report)
	require.EqualValues(t, 2, report.Checked)
}

// One statement writes a whole batch, so what it hashes and stores has to be what one entry at a time gives.
func TestABatchKeepsEveryFieldAndItsOrder(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant, actor, parent := uuid.New(), uuid.New(), uuid.New()
	name, reason, above, version := "approve", "a 'quoted', {odd} \\ reason\nNULL", "waf.zones", int32(
		7,
	)
	full := sampleEntry(tenant, ActionCustom)
	full.TransitionAction, full.Reason, full.ActorUserID = &name, &reason, &actor
	full.ParentEntity, full.ParentID, full.VersionAfter = &above, &parent, &version
	full.Diff = JsonObject{"note": json.RawMessage(`{"before":null,"after":"NULL, \"x\" 1.50"}`)}
	empty := sampleEntry(tenant, ActionDelete)
	empty.Diff, empty.ActorUserID, empty.VersionAfter, empty.Reason = nil, nil, nil, nil
	for _, e := range []Entry{full, empty, sampleEntry(tenant, ActionCreate)} {
		require.NoError(t, Enqueue(ctx, pool, e))
	}

	n, err := Drain(ctx, pool, s, 100)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Zero(t, pendingCount(t, s))
	rep, err := s.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	assert.True(t, rep.OK, "%+v", rep)
	assert.EqualValues(t, 3, rep.HeadSeq)

	rows, err := s.Search(ctx, tenant, SearchQuery{})
	require.NoError(t, err)
	bySeq := map[int64]Row{}
	for _, row := range rows {
		bySeq[*row.Seq] = row
	}
	got := bySeq[1]
	assert.Equal(t, "action", got.Action)
	assert.Equal(t, []any{name, reason, actor, above, parent, version}, []any{
		*got.TransitionAction,
		*got.Reason,
		*got.ActorUserID,
		*got.ParentEntity,
		*got.ParentID,
		*got.VersionAfter,
	})
	assert.JSONEq(t, string(full.Diff["note"]), string(diffField(t, got, "note")))
	assert.Equal(t, "delete", bySeq[2].Action)
	assert.Nil(t, bySeq[2].ActorUserID)
	assert.Equal(t, "create", bySeq[3].Action)
}

func diffField(t *testing.T, row Row, field string) json.RawMessage {
	t.Helper()
	var diff JsonObject
	require.NoError(t, json.Unmarshal(row.Diff, &diff))
	return diff[field]
}

// Two drains that took the same rows: whoever comes second finds them marked.
func TestMovingEntriesThatSomebodyElseMovedChangesNothing(t *testing.T) {
	pool := testPool(t)
	s := NewPostgresStore(pool)
	ctx := context.Background()
	tenant := uuid.New()
	for range 3 {
		require.NoError(t, Enqueue(ctx, pool, sampleEntry(tenant, ActionUpdate)))
	}
	taken, err := takePending(ctx, pool, 10)
	require.NoError(t, err)
	require.Len(t, taken, 3)
	for range 2 {
		moved, err := s.Move(ctx, pool, tenant, taken, true)
		require.NoError(t, err)
		assert.True(t, moved)
	}
	rep, err := s.VerifyChain(ctx, tenant)
	require.NoError(t, err)
	assert.True(t, rep.OK, "%+v", rep)
	assert.EqualValues(t, 3, rep.HeadSeq)
}
