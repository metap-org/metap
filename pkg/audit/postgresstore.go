package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MaxPageSize caps one page of Query, the same bound QueryPlanner enforces per list view: a
// record with a long edit history must not turn one response into an unbounded payload.
const MaxPageSize = 200

// PostgresStore is the default Store — one shared table (meta_audit_trail_entries), matching
// this codebase's own convention for every other framework-level append-only log (workflow_events,
// outbox_events are all single shared tables too — table-per-entity is reserved for
// business-entity data, a different concept).
type PostgresStore struct {
	poolFor func(ctx context.Context, tenant uuid.UUID) (*pgxpool.Pool, error)
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return NewTenantPostgresStore(
		func(context.Context, uuid.UUID) (*pgxpool.Pool, error) { return pool, nil },
	)
}

// NewTenantPostgresStore keeps each tenant's trail in the tenant's own database (tenancy.Router.IdentityPool).
// The rows do not name their tenant, so trails of two tenants must never share a table.
func NewTenantPostgresStore(
	poolFor func(ctx context.Context, tenant uuid.UUID) (*pgxpool.Pool, error),
) *PostgresStore {
	return &PostgresStore{poolFor: poolFor}
}

func (s *PostgresStore) Record(ctx context.Context, tenantID uuid.UUID, entry Entry) error {
	return s.record(ctx, tenantID, []Pending{{
		ID:    uuid.New(),
		Entry: entry,
	}}, true)
}

// RecordOnce writes entry under id, or does nothing when an entry with that id (and time) is
// already in the chain: the drain calls it with the id of the outbox row the entry arrived in, so
// a row delivered twice (a crash between the write and marking the row done) lands once. The check
// runs under the tenant's chain lock, so two drains of the same row cannot both pass it.
func (s *PostgresStore) RecordOnce(ctx context.Context, tenantID, id uuid.UUID, entry Entry) error {
	return s.record(ctx, tenantID, []Pending{{
		ID:    id,
		Entry: entry,
	}}, true)
}

// RecordAllOnce is RecordOnce for several entries of one tenant, in their order and in one transaction: all of
// them are in the chain afterwards, or none.
func (s *PostgresStore) RecordAllOnce(
	ctx context.Context,
	tenantID uuid.UUID,
	entries []Pending,
) error {
	return s.record(ctx, tenantID, entries, true)
}

// TryRecordAllOnce is RecordAllOnce, or ErrChainBusy when another transaction writes to the chain.
func (s *PostgresStore) TryRecordAllOnce(
	ctx context.Context,
	tenantID uuid.UUID,
	entries []Pending,
) error {
	return s.record(ctx, tenantID, entries, false)
}

const lockHead = `SELECT FROM meta_audit_chain_heads FOR UPDATE`

// appendEntry puts one entry at the end of the chain, whose head the transaction has locked. One that is there already
// changes nothing.
const appendEntry = `WITH head AS (SELECT seq + 1 AS seq, hash AS prev FROM meta_audit_chain_heads),
	added AS (
		INSERT INTO meta_audit_trail_entries
		(id, entity, record_id, action, transition_action, actor_user_id, reason, diff, version_after, occurred_at,
		 parent_entity, parent_id, seq, prev_hash, hash)
		SELECT $1::uuid, $2::varchar, $3::uuid, $4::varchar, $5::varchar, $6::uuid, $7::text, $8::jsonb, $9::integer,
		 $10::timestamptz, $11::varchar, $12::uuid, seq, prev,
		 meta_audit_entry_hash(prev, seq, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		FROM head
		ON CONFLICT (id, occurred_at) DO NOTHING
		RETURNING seq, hash)
	UPDATE meta_audit_chain_heads SET seq = added.seq, hash = added.hash FROM added`

func (s *PostgresStore) record(
	ctx context.Context,
	tenantID uuid.UUID,
	entries []Pending,
	wait bool,
) error {
	times, diffs := make([]time.Time, len(entries)), make([][]byte, len(entries))
	for i, e := range entries {
		if tenantID != e.Entry.TenantID {
			return fmt.Errorf(
				"audit.Store.Record called with tenantID %s but entry.TenantID is %s",
				tenantID,
				e.Entry.TenantID,
			)
		}
		var err error
		if diffs[i], err = json.Marshal(e.Entry.Diff); err != nil {
			return err
		}
		// Postgres stores microseconds; hash what is stored, not the nanoseconds Go carries.
		times[i] = e.Entry.OccurredAt.UTC().Truncate(time.Microsecond)
	}

	pool, err := s.poolFor(ctx, tenantID)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the head: a database has one chain, written by one transaction at a time (see migrations 0050 and 0064).
	lock := lockHead
	if !wait {
		lock += " SKIP LOCKED"
	}
	locked, err := tx.Exec(ctx, lock)
	if err != nil {
		return err
	}
	if locked.RowsAffected() == 0 {
		// The first entry of all, or somebody else has the head. Two can come here with their first entries, and then
		// one waits for the other.
		made, err := tx.Exec(ctx,
			`INSERT INTO meta_audit_chain_heads (seq, hash) VALUES (0, '\x00')
			 ON CONFLICT DO NOTHING`)
		if err != nil {
			return err
		}
		if !wait && made.RowsAffected() == 0 {
			return ErrChainBusy
		}
		if _, err := tx.Exec(ctx, lockHead); err != nil {
			return err
		}
	}
	added := &pgx.Batch{}
	for i, e := range entries {
		added.Queue(
			appendEntry,
			e.ID,
			e.Entry.Entity,
			e.Entry.RecordID,
			e.Entry.Action.String(),
			e.Entry.TransitionAction,
			e.Entry.ActorUserID,
			e.Entry.Reason,
			diffs[i],
			e.Entry.VersionAfter,
			times[i],
			e.Entry.ParentEntity,
			e.Entry.ParentID,
		)
	}
	if err := tx.SendBatch(ctx, added).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) Query(ctx context.Context, tenantID uuid.UUID, q Query) ([]Row, error) {
	limit := q.Limit
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	args := []any{q.Entity, q.RecordID}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	owner := "(entity = $1 AND record_id = $2)"
	if len(q.ChildEntities) > 0 {
		owner = fmt.Sprintf(
			"(%s OR (parent_entity = $1 AND parent_id = $2 AND entity = ANY(%s)))",
			owner,
			arg(q.ChildEntities),
		)
	}
	where := []string{owner}
	if len(q.Entities) > 0 {
		where = append(where, "entity = ANY("+arg(q.Entities)+")")
	}
	if len(q.Actions) > 0 {
		where = append(where, "action = ANY("+arg(q.Actions)+")")
	}
	if q.ActorUserID != nil {
		where = append(where, "actor_user_id = "+arg(*q.ActorUserID))
	}
	if q.From != nil {
		where = append(where, "occurred_at >= "+arg(*q.From))
	}
	if q.To != nil {
		where = append(where, "occurred_at < "+arg(*q.To))
	}
	if q.After != nil {
		at, id := arg(q.After.OccurredAt), arg(q.After.ID)
		where = append(where, fmt.Sprintf("(occurred_at, id) < (%s, %s)", at, id))
	}

	sql := `SELECT id, entity, record_id, action, transition_action, actor_user_id,
		 reason, diff, version_after, occurred_at, parent_entity, parent_id
		 FROM meta_audit_trail_entries
		 WHERE ` + strings.Join(where, " AND ") + `
		 ORDER BY occurred_at DESC, id DESC LIMIT ` + arg(limit+1)
	pool, err := s.poolFor(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// make(..., 0), not var out []Row — see peripherals.ListTenantUsers's own comment on why
	// this matters for the wire shape of an empty result.
	out := make([]Row, 0)
	for rows.Next() {
		var r Row
		if err := rows.Scan(
			&r.ID,
			&r.Entity,
			&r.RecordID,
			&r.Action,
			&r.TransitionAction,
			&r.ActorUserID,
			&r.Reason,
			&r.Diff,
			&r.VersionAfter,
			&r.OccurredAt,
			&r.ParentEntity,
			&r.ParentID,
		); err != nil {
			return nil, err
		}
		r.TenantID = tenantID
		r.normalizeDiff()
		out = append(out, r)
	}
	return out, rows.Err()
}
