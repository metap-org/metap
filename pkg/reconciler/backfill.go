// Checkpointed batch backfill, shared by two callers: executor (populating a newly promoted
// storage:column field from data ->> sourceField) and migration (transforming data in place for
// a widen_type op). Keyset pagination (id > cursor, no OFFSET); the checkpoint is saved in the
// *same transaction* as the batch update (atomic — a crash between them is impossible, so resume
// is always exactly where the last committed batch left off); a small sleep between batches so
// this never starves autovacuum/replication; cancellable is left to the caller.
package reconciler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const backfillBatchSize = 5000
const backfillThrottle = 20 * time.Millisecond

// BackfillScope once chose between one tenant's rows and every tenant's. A database holds one
// tenant (roadmap 128), so it changes nothing: every row of the table is backfilled either way. It
// stays only because ReconcileWithScope and ExecuteWithScope take it.
type BackfillScope int

const (
	ScopeSingleTenant BackfillScope = iota
	ScopeAllTenants
)

// Job names one resumable piece of work on a table. ID is the checkpoint key in
// meta_reconciler_backfill_progress: the same across retries of the same logical work.
type Job struct {
	TenantID uuid.UUID
	Entity   string
	Table    string
	ID       string
}

// RunHeavyBackfill copies one field of the legacy data column into its own column.
func RunHeavyBackfill(
	ctx context.Context,
	pool *pgxpool.Pool,
	job Job,
	column, sourceField, sqlType string,
) error {
	quotedCol := quoteIdent(column)
	fieldLiteral := quoteLiteral(sourceField)
	// jsonb is copied as jsonb (->), everything else through its text form (->>) so the cast
	// applies to the stored scalar, not to a JSON string literal.
	setClause := fmt.Sprintf("%s = (t.data ->> %s)::%s", quotedCol, fieldLiteral, sqlType)
	if sqlType == "jsonb" {
		setClause = fmt.Sprintf("%s = t.data -> %s", quotedCol, fieldLiteral)
	}
	return RunBatchedUpdate(ctx, pool, job, setClause, "")
}

// RunBatchedUpdate: setClause is a raw "SET ..." fragment (already valid SQL — callers build it
// from server-authored metadata only). whereExtra, if non-empty, further restricts which rows a
// batch picks up — used by migration's widenType with an idempotent predicate so a resumed/re-run
// pass only touches rows that still need the transform.
func RunBatchedUpdate(
	ctx context.Context,
	pool *pgxpool.Pool,
	job Job,
	setClause, whereExtra string,
) error {
	cursor, err := LoadBackfillCursor(ctx, pool, job.TenantID, job.Entity, job.ID)
	if err != nil {
		return err
	}

	quotedTable := quoteQualifiedIdent(job.Table)
	extra := ""
	if whereExtra != "" {
		extra = fmt.Sprintf(" AND (%s)", whereExtra)
	}
	sql := fmt.Sprintf(
		`WITH batch AS (SELECT id FROM %s t WHERE id > $1%s ORDER BY id LIMIT %d)
		 UPDATE %s t SET %s FROM batch WHERE t.id = batch.id RETURNING t.id`,
		quotedTable, extra, backfillBatchSize, quotedTable, setClause)

	for {
		next, more, err := runBatch(ctx, pool, job, sql, cursor)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		cursor = next
		time.Sleep(backfillThrottle)
	}

	return CompleteBackfill(ctx, pool, job.TenantID, job.Entity, job.ID)
}

// runBatch updates the rows after cursor and saves the checkpoint in the same transaction. more is
// false once there are none left.
func runBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	job Job,
	sql string,
	cursor uuid.UUID,
) (uuid.UUID, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return cursor, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	rows, err := tx.Query(ctx, sql, cursor)
	if err != nil {
		return cursor, false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return cursor, false, err
	}
	if len(ids) == 0 {
		return cursor, false, tx.Commit(ctx)
	}
	cursor = maxUUID(ids)
	if err := SaveBackfillCursor(ctx, tx, job.TenantID, job.Entity, job.ID, cursor); err != nil {
		return cursor, false, err
	}
	return cursor, true, tx.Commit(ctx)
}

// maxUUID returns the largest UUID by byte order.
func maxUUID(ids []uuid.UUID) uuid.UUID {
	highest := ids[0]
	for _, id := range ids[1:] {
		if bytes.Compare(id[:], highest[:]) > 0 {
			highest = id
		}
	}
	return highest
}

// The checkpoint ledger (meta_reconciler_backfill_progress). It is exported for a batch job
// outside this package that checkpoints the same way, so one package owns what the table means: load
// the cursor, save it in the same transaction as each batch, mark the op completed at the end.

// LoadBackfillCursor is the last id (tenantID, entityName, opID) has committed; uuid.Nil to start.
func LoadBackfillCursor(
	ctx context.Context,
	pool *pgxpool.Pool,
	tenantID uuid.UUID,
	entityName, opID string,
) (uuid.UUID, error) {
	var cursor *uuid.UUID
	err := pool.QueryRow(
		ctx,
		"SELECT cursor_id FROM meta_reconciler_backfill_progress WHERE entity_name = $1 AND op_id = $2",
		entityName,
		opID,
	).Scan(&cursor)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, nil
		}
		return uuid.Nil, err
	}
	if cursor == nil {
		return uuid.Nil, nil
	}
	return *cursor, nil
}

// SaveBackfillCursor records cursor in tx, the transaction of the batch that reached it.
func SaveBackfillCursor(
	ctx context.Context,
	tx pgx.Tx,
	tenantID uuid.UUID,
	entityName, opID string,
	cursor uuid.UUID,
) error {
	_, err := tx.Exec(
		ctx,
		`INSERT INTO meta_reconciler_backfill_progress (entity_name, op_id, cursor_id, completed, updated_at)
		 VALUES ($1, $2, $3, false, now())
		 ON CONFLICT (entity_name, op_id) DO UPDATE
		 SET cursor_id = EXCLUDED.cursor_id, completed = EXCLUDED.completed, updated_at = now()`,
		entityName,
		opID,
		cursor,
	)
	return err
}

// CompleteBackfill marks (tenantID, entityName, opID) done.
func CompleteBackfill(
	ctx context.Context,
	pool *pgxpool.Pool,
	tenantID uuid.UUID,
	entityName, opID string,
) error {
	_, err := pool.Exec(ctx,
		`INSERT INTO meta_reconciler_backfill_progress (entity_name, op_id, completed, updated_at)
		 VALUES ($1, $2, true, now())
		 ON CONFLICT (entity_name, op_id) DO UPDATE SET completed = true, updated_at = now()`,
		entityName, opID)
	return err
}
