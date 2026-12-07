// A per-entity table holding rows a migration couldn't transform, moved out *before* the batch
// transform runs (so the transform never hits them and never fails mid-batch). OriginalData is
// kept verbatim for a human to inspect/fix later (Resolve).
package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type QuarantineOutcome struct {
	Quarantined int64
	// SkippedReferenced: a candidate row that also has an incoming ON DELETE RESTRICT FK from
	// another entity's table couldn't be deleted out of the main table — Postgres itself
	// refused it, which is exactly the "don't quarantine a row still being referenced (avoid a
	// new orphan)" rule, enforced by the database rather than by this package tracking the
	// cross-entity FK graph itself.
	SkippedReferenced int64
}

func QuarantineTableName(table string) string {
	return table + "_quarantine"
}

func EnsureQuarantineTable(ctx context.Context, pool *pgxpool.Pool, table string) error {
	name := quoteQualifiedIdent(QuarantineTableName(table))
	_, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s (
		 id uuid PRIMARY KEY,
		 original_data jsonb NOT NULL,
		 migration_id text NOT NULL,
		 reason text NOT NULL,
		 detail jsonb,
		 quarantined_at timestamptz NOT NULL DEFAULT now(),
		 resolved_at timestamptz)`, name))
	return err
}

// QuarantineBadRows: badPredicate is a raw SQL boolean expression over the main table (aliased
// t) selecting which rows to move out — callers pass the *same* predicate preflight used to
// count them, so "how many are bad" and "which ones get quarantined" can never drift apart.
// A database holds one tenant, so tenantID is not used in any statement.
func QuarantineBadRows(
	ctx context.Context,
	pool *pgxpool.Pool,
	tenantID uuid.UUID,
	table, badPredicate, migrationID, reason string,
) (QuarantineOutcome, error) {
	if err := EnsureQuarantineTable(ctx, pool, table); err != nil {
		return QuarantineOutcome{}, err
	}
	quotedTable := quoteQualifiedIdent(table)
	quotedQuarantine := quoteQualifiedIdent(QuarantineTableName(table))

	rows, err := pool.Query(ctx, fmt.Sprintf(
		"SELECT t.id FROM %s t WHERE (%s)", quotedTable, badPredicate))
	if err != nil {
		return QuarantineOutcome{}, err
	}
	candidateIDs, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return QuarantineOutcome{}, err
	}

	var outcome QuarantineOutcome
	move := quarantineMove{
		from:        quotedTable,
		to:          quotedQuarantine,
		migrationID: migrationID,
		reason:      reason,
	}
	for _, id := range candidateIDs {
		if err := move.row(ctx, pool, id, &outcome); err != nil {
			return outcome, err
		}
	}
	return outcome, nil
}

// quarantineMove is where bad rows go from and to, and why.
type quarantineMove struct {
	from, to, migrationID, reason string
}

// row moves one row in its own transaction and counts what happened. A row another table still
// refers to stays; one already gone (a concurrent write) is nothing to move.
func (m quarantineMove) row(
	ctx context.Context,
	pool *pgxpool.Pool,
	id uuid.UUID,
	outcome *QuarantineOutcome,
) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// The whole row as JSON (every native column), so nothing the migration could not
	// carry over is lost from the quarantine copy.
	var data json.RawMessage
	err = tx.QueryRow(ctx, fmt.Sprintf("SELECT to_jsonb(t) FROM %s t WHERE t.id = $1", m.from), id).
		Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE id = $1", m.from), id); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			outcome.SkippedReferenced++
			return nil
		}
		return err
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(
		"INSERT INTO %s (id, original_data, migration_id, reason) VALUES ($1, $2, $3, $4)",
		m.to), id, data, m.migrationID, m.reason)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	outcome.Quarantined++
	return nil
}

// Resolve: a human (or a support tool) has fixed correctedData outside this package —
// re-inserts the row into the main table at its original id and marks the quarantine
// row resolved. **Simplification**: this does not "replay the full transform chain" — this
// package has no persistent, queryable log of which MigrationOps have been applied historically
// to replay, so resolving means correctedData must already be valid for the table's *current*
// schema; the caller is responsible for that, not this function.
func Resolve(
	ctx context.Context,
	pool *pgxpool.Pool,
	table string,
	quarantineID uuid.UUID,
	correctedData json.RawMessage,
) error {
	quotedTable := quoteQualifiedIdent(table)
	quotedQuarantine := quoteQualifiedIdent(QuarantineTableName(table))
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var found uuid.UUID
	err = tx.QueryRow(ctx, fmt.Sprintf("SELECT id FROM %s WHERE id = $1 AND resolved_at IS NULL", quotedQuarantine), quarantineID).
		Scan(&found)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("quarantine row %s not found or already resolved", quarantineID)
		}
		return err
	}

	// correctedData is a JSON object keyed by column name (the shape original_data was stored
	// in); id is forced to the quarantined row's own.
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		"INSERT INTO %s SELECT r.* FROM jsonb_populate_record(NULL::%s, $1::jsonb || jsonb_build_object('id', $2::text)) r",
		quotedTable,
		quotedTable,
	), correctedData, quarantineID.String()); err != nil {
		return err
	}
	if _, err := tx.Exec(
		ctx,
		fmt.Sprintf("UPDATE %s SET resolved_at = now() WHERE id = $1", quotedQuarantine),
		quarantineID,
	); err != nil {
		return err
	}

	return tx.Commit(ctx)
}
