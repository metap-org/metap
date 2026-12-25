package audit

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// partitionLockKey is the advisory lock that lets only one process at a time create partitions;
// the others skip that round, since the one holding it creates the same months.
const partitionLockKey int64 = 0x6d65746170617564 // "metapaud"

// EnsurePartitions makes sure meta_audit_trail_entries has a month partition for the current
// month through monthsAhead months ahead (migration 0038). It only ever creates partitions and
// moves rows out of the default partition into their month; it never deletes audit history.
// Returns how many partitions it created (0 as well when another process holds the lock and
// is creating them). Safe to call repeatedly, and from several processes at once.
func EnsurePartitions(ctx context.Context, pool *pgxpool.Pool, monthsAhead int) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var got bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, partitionLockKey).
		Scan(&got); err != nil || !got {
		return 0, err
	}
	var created int
	err = tx.QueryRow(ctx,
		`SELECT meta_ensure_audit_partitions($1::date, $2)`,
		time.Now().UTC().Format("2006-01-02"), monthsAhead).Scan(&created)
	if err != nil {
		return 0, err
	}
	return created, tx.Commit(ctx)
}

// RunPartitionMaintenance runs EnsurePartitions once at start and then every interval until ctx
// ends, so a month's partition exists before its first entry and the default partition stays
// empty. Every process that drains audit entries runs it (app.Run, cmd/outbox-publisher,
// cmd/cron-scheduler): a product without the scheduler must not depend on it. Stays idle when the
// partitioned table is absent. Nothing here deletes audit history.
func RunPartitionMaintenance(
	ctx context.Context,
	pool *pgxpool.Pool,
	interval time.Duration,
	monthsAhead int,
) {
	present, err := PartitioningPresent(ctx, pool)
	switch {
	case err != nil:
		slog.WarnContext(
			ctx,
			"could not check for partitioned audit table, partition maintenance disabled",
			standard.LogError,
			err,
		)
		return
	case !present:
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if created, err := EnsurePartitions(ctx, pool, monthsAhead); err != nil {
			slog.ErrorContext(ctx, "audit partition maintenance failed", standard.LogError, err)
		} else if created > 0 {
			slog.InfoContext(ctx, "audit partitions created", "count", created)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// tenantPartitionPoll is how often RunTenantPartitionMaintenance looks for databases that came into
// use.
const tenantPartitionPoll = time.Minute

// RunTenantPartitionMaintenance does the same for the tenants' own databases, until ctx ends. It
// covers those that open returns, each once when it comes into use and then every interval. A
// database that nobody uses gets no entries, so it can wait.
func RunTenantPartitionMaintenance(
	ctx context.Context,
	open func() []*pgxpool.Pool,
	interval time.Duration,
	monthsAhead int,
) {
	done := map[*pgxpool.Pool]time.Time{}
	ticker := time.NewTicker(min(tenantPartitionPoll, interval))
	defer ticker.Stop()
	for {
		done = ensureTenantPartitions(ctx, open(), done, interval, monthsAhead)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ensureTenantPartitions handles the pools that are not in done, or were handled at least interval
// ago, and returns when each pool was handled last. A pool that failed waits for its next turn too,
// so that one broken database does not fill the log.
func ensureTenantPartitions(
	ctx context.Context,
	pools []*pgxpool.Pool,
	done map[*pgxpool.Pool]time.Time,
	interval time.Duration,
	monthsAhead int,
) map[*pgxpool.Pool]time.Time {
	next := make(map[*pgxpool.Pool]time.Time, len(pools))
	for _, pool := range pools {
		if at, ok := done[pool]; ok && time.Since(at) < interval {
			next[pool] = at
			continue
		}
		next[pool] = time.Now()
		present, err := PartitioningPresent(ctx, pool)
		if err == nil && present {
			_, err = EnsurePartitions(ctx, pool, monthsAhead)
		}
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(
				ctx,
				"audit partition maintenance failed",
				"database",
				pool.Config().ConnConfig.Database,
				standard.LogError,
				err,
			)
		}
	}
	return next
}

// PartitioningPresent reports whether this database has the partitioned audit table (migration
// 0038 applied), so a periodic caller can stay idle instead of failing every interval.
func PartitioningPresent(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var present bool
	err := pool.QueryRow(
		ctx,
		`SELECT to_regprocedure('meta_ensure_audit_partitions(date, integer)') IS NOT NULL`,
	).Scan(&present)
	return present, err
}

// BackfillParents fills parent_entity/parent_id on entries written before an entity declared
// EntityAuditConfig.Parent (or before migration 0039), from the parent reference column of each
// entry's record in table. Entries whose record no longer exists, or has no parent, stay NULL.
// Only touches rows with parent_id IS NULL, so it is safe to re-run. Returns rows updated.
func BackfillParents(
	ctx context.Context,
	pool *pgxpool.Pool,
	entity, table, parentField, parentEntity string,
) (int64, error) {
	tableIdent := pgx.Identifier(strings.Split(table, ".")).Sanitize()
	fieldIdent := pgx.Identifier{parentField}.Sanitize()
	tag, err := pool.Exec(ctx, `UPDATE meta_audit_trail_entries a
		SET parent_entity = $1, parent_id = t.`+fieldIdent+`
		FROM `+tableIdent+` t
		WHERE a.entity = $2 AND a.record_id = t.id
		  AND a.parent_id IS NULL AND t.`+fieldIdent+` IS NOT NULL`,
		parentEntity, entity)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
