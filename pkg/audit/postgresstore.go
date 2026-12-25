package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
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

// appendEntries puts entries at the end of the chain, whose head the transaction has locked, and leaves out those that
// are there already. One statement for all of them costs a fraction of one for each.
const appendEntries = `WITH RECURSIVE %s given AS (
		SELECT * FROM unnest($1::uuid[], $2::text[], $3::uuid[], $4::text[], $5::text[], $6::uuid[], $7::text[],
		 $8::text[], $9::integer[], $10::timestamptz[], $11::text[], $12::uuid[]) WITH ORDINALITY AS g(id, entity,
		 record_id, action, transition_action, actor_user_id, reason, diff, version_after, occurred_at, parent_entity,
		 parent_id, place)
	), new AS (
		SELECT row_number() OVER (ORDER BY place) AS n, id, entity::varchar, record_id, action::varchar,
		 transition_action::varchar, actor_user_id, reason, diff::jsonb, version_after, occurred_at,
		 parent_entity::varchar, parent_id
		FROM given g
		WHERE NOT EXISTS (SELECT FROM meta_audit_trail_entries e WHERE e.id = g.id AND e.occurred_at = g.occurred_at) %s
	), chain AS (
		SELECT 0::bigint AS n, seq, hash AS prev, hash FROM meta_audit_chain_heads
		UNION ALL
		SELECT new.n, c.seq + 1, c.hash, meta_audit_entry_hash(c.hash, c.seq + 1, new.id, new.entity, new.record_id,
		 new.action, new.transition_action, new.actor_user_id, new.reason, new.diff, new.version_after, new.occurred_at,
		 new.parent_entity, new.parent_id)
		FROM chain c JOIN new ON new.n = c.n + 1
	), added AS (
		INSERT INTO meta_audit_trail_entries
		(id, entity, record_id, action, transition_action, actor_user_id, reason, diff, version_after, occurred_at,
		 parent_entity, parent_id, seq, prev_hash, hash)
		SELECT id, entity, record_id, action, transition_action, actor_user_id, reason, diff, version_after, occurred_at,
		 parent_entity, parent_id, seq, prev, hash
		FROM new JOIN chain USING (n))
	UPDATE meta_audit_chain_heads SET seq = last.seq, hash = last.hash
	FROM (SELECT n, seq, hash FROM chain ORDER BY n DESC LIMIT 1) AS last WHERE last.n > 0`

var (
	appendGiven = fmt.Sprintf(appendEntries, "", "")
	// appendPending also removes the rows of the outbox that the entries wait in, and leaves out those that somebody else
	// has removed or marked. Nobody needs a row whose entry is in the chain, and to mark it first would be another write.
	appendPending = fmt.Sprintf(appendEntries, `mine AS (
		DELETE FROM meta_outbox_events
		WHERE id = ANY($1::uuid[]) AND published_at IS NULL RETURNING id AS mine_id
	), `, "AND id IN (SELECT mine_id FROM mine)")
)

// Move takes entries of one tenant out of the outbox in from into the chain, all of them or none, and removes them there
// in the same transaction. It reports false, and has done nothing, when the tenant's trail is not in that database.
// With wait false it returns ErrChainBusy when another transaction writes to the chain.
func (s *PostgresStore) Move(
	ctx context.Context,
	from *pgxpool.Pool,
	tenantID uuid.UUID,
	entries []Pending,
	wait bool,
) (bool, error) {
	pool, err := s.poolFor(ctx, tenantID)
	if err != nil || pool != from {
		return false, err
	}
	return true, s.append(ctx, tenantID, entries, wait, appendPending)
}

func (s *PostgresStore) record(
	ctx context.Context,
	tenantID uuid.UUID,
	entries []Pending,
	wait bool,
) error {
	return s.append(ctx, tenantID, entries, wait, appendGiven)
}

func (s *PostgresStore) append(
	ctx context.Context,
	tenantID uuid.UUID,
	entries []Pending,
	wait bool,
	statement string,
) error {
	columns := newColumns(len(entries))
	for _, e := range entries {
		if tenantID != e.Entry.TenantID {
			return fmt.Errorf(
				"audit.Store.Record called with tenantID %s but entry.TenantID is %s",
				tenantID,
				e.Entry.TenantID,
			)
		}
		if err := columns.add(e); err != nil {
			return err
		}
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
	if _, err := tx.Exec(ctx, statement, columns.args()...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// columns has entries as one list for each column.
type columns struct {
	ids         []uuid.UUID
	entities    []string
	records     []uuid.UUID
	actions     []string
	transitions []*string
	actors      []*uuid.UUID
	reasons     []*string
	diffs       []string
	versions    []*int32
	times       []time.Time
	parents     []*string
	parentIDs   []*uuid.UUID
}

func newColumns(n int) *columns {
	return &columns{
		ids:         make([]uuid.UUID, 0, n),
		entities:    make([]string, 0, n),
		records:     make([]uuid.UUID, 0, n),
		actions:     make([]string, 0, n),
		transitions: make([]*string, 0, n),
		actors:      make([]*uuid.UUID, 0, n),
		reasons:     make([]*string, 0, n),
		diffs:       make([]string, 0, n),
		versions:    make([]*int32, 0, n),
		times:       make([]time.Time, 0, n),
		parents:     make([]*string, 0, n),
		parentIDs:   make([]*uuid.UUID, 0, n),
	}
}

func (c *columns) add(e Pending) error {
	diff, err := json.Marshal(e.Entry.Diff)
	if err != nil {
		return err
	}
	c.ids = append(c.ids, e.ID)
	c.entities = append(c.entities, e.Entry.Entity)
	c.records = append(c.records, e.Entry.RecordID)
	c.actions = append(c.actions, e.Entry.Action.String())
	c.transitions = append(c.transitions, e.Entry.TransitionAction)
	c.actors = append(c.actors, e.Entry.ActorUserID)
	c.reasons = append(c.reasons, e.Entry.Reason)
	c.diffs = append(c.diffs, string(diff))
	c.versions = append(c.versions, e.Entry.VersionAfter)
	// Postgres stores microseconds; hash what is stored, not the nanoseconds Go carries.
	c.times = append(c.times, e.Entry.OccurredAt.UTC().Truncate(time.Microsecond))
	c.parents = append(c.parents, e.Entry.ParentEntity)
	c.parentIDs = append(c.parentIDs, e.Entry.ParentID)
	return nil
}

func (c *columns) args() []any {
	return []any{
		c.ids,
		c.entities,
		c.records,
		c.actions,
		c.transitions,
		c.actors,
		c.reasons,
		c.diffs,
		c.versions,
		c.times,
		c.parents,
		c.parentIDs,
	}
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
