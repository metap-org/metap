package scheduler

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/audit"
)

// RunAuditPartitionMaintenance is audit.RunPartitionMaintenance, kept as the scheduler's loop
// entry point; it blocks until ctx ends like the other loops here.
func RunAuditPartitionMaintenance(
	ctx context.Context,
	pool *pgxpool.Pool,
	interval time.Duration,
	monthsAhead int,
) {
	audit.RunPartitionMaintenance(ctx, pool, interval, monthsAhead)
	<-ctx.Done()
}
