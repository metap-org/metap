package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/tenancy"
)

// tenantListTTL is how long the list of tenants with a dedicated database is reused between polls.
const tenantListTTL = 30 * time.Second

// startAuditDrain runs the audit drain in the background until ctx ends. A write puts its audit
// entry in the outbox in its own transaction; this loop moves the entries into each tenant's hash
// chain (a second or less later). It drains the shared database and the dedicated databases that are
// in use, since an entry lives where the write it describes was made.
//
// A tenant that nobody uses costs no connection. Its database can still hold entries, from another
// process or from before a restart, so sweepAuditOutboxes looks at each at the start and then every
// AUDIT_DRAIN_SWEEP_SECONDS (default 300, 0 = never).
//
// AUDIT_DRAIN_DISABLED=true turns it off in a process when another one (cmd/outbox-publisher)
// drains instead. Running several is harmless: writing an entry is idempotent.
func startAuditDrain(
	ctx context.Context,
	shared *pgxpool.Pool,
	router *tenancy.Router,
	registry tenancy.TenantRegistry,
	store *audit.PostgresStore,
) {
	startAuditPartitions(ctx, shared)
	if env.Bool("AUDIT_DRAIN_DISABLED") {
		return
	}
	poll := env.Millis("AUDIT_DRAIN_POLL_MS", 500*time.Millisecond)
	batch := env.Int("AUDIT_DRAIN_BATCH_SIZE", 100)
	inUse := func(context.Context) ([]*pgxpool.Pool, error) {
		return append([]*pgxpool.Pool{shared}, router.OpenDedicatedPools()...), nil
	}
	go audit.RunDrain(ctx, inUse, store, poll, batch)

	lister, _ := registry.(tenancy.TenantLister)
	every := time.Duration(env.Int("AUDIT_DRAIN_SWEEP_SECONDS", 300)) * time.Second
	if lister == nil || every <= 0 {
		return
	}
	go func() {
		for {
			if err := sweepAuditOutboxes(ctx, router, lister); err != nil && ctx.Err() == nil {
				slog.Error("looking for audit entries of idle tenants", standard.LogError, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
		}
	}()
}

// sweepAuditOutboxes looks for entries in the dedicated database of each active tenant that is not in
// use, over one connection that it closes again. Where it finds some it opens the tenant's pool, and
// the drain does the rest.
func sweepAuditOutboxes(
	ctx context.Context,
	router *tenancy.Router,
	registry tenancy.TenantLister,
) error {
	tenants, err := registry.List(ctx)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if t.Status != tenancy.StatusActive || t.Strategy.Kind != tenancy.StrategyDedicatedDb ||
			router.HasOpenPool(t.Strategy) {
			continue
		}
		pending, err := auditPending(ctx, router, t.Strategy)
		if err == nil && pending {
			_, err = router.PoolFor(ctx, t.ID)
		}
		if err != nil {
			slog.Warn(
				"cannot look for audit entries in a tenant's database",
				"tenant_id",
				t.ID,
				standard.LogError,
				err,
			)
		}
	}
	return nil
}

func auditPending(
	ctx context.Context,
	router *tenancy.Router,
	strategy tenancy.TenantStrategy,
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := router.ConnectDedicated(ctx, strategy)
	if err != nil {
		return false, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return audit.HasPending(ctx, conn)
}

// startAuditPartitions keeps the audit table's month partitions created ahead (every day, three
// months ahead by default; AUDIT_PARTITION_INTERVAL_SECONDS=0 turns it off), so a service that does
// not run cmd/cron-scheduler never lets entries fall into the default partition.
func startAuditPartitions(ctx context.Context, shared *pgxpool.Pool) {
	every := env.Int("AUDIT_PARTITION_INTERVAL_SECONDS", 86400)
	if every <= 0 {
		return
	}
	go audit.RunPartitionMaintenance(
		ctx,
		shared,
		time.Duration(every)*time.Second,
		env.Int("AUDIT_PARTITION_MONTHS_AHEAD", 3),
	)
}

// DrainPools lists the databases whose outbox holds audit entries: the shared one, and the dedicated
// database of each tenant that has one. A tenant whose database cannot be opened right now is
// skipped (logged) and tried again on the next listing.
//
// It keeps a pool open for every tenant. It is for a process that only drains; a service drains the
// databases it uses (startAuditDrain).
func DrainPools(
	shared *pgxpool.Pool,
	router *tenancy.Router,
	registry tenancy.TenantLister,
) func(context.Context) ([]*pgxpool.Pool, error) {
	var (
		mu      sync.Mutex
		fetched time.Time
		tenants []tenancy.TenantSummary
	)
	return func(ctx context.Context) ([]*pgxpool.Pool, error) {
		if registry == nil {
			return []*pgxpool.Pool{shared}, nil
		}
		mu.Lock()
		if time.Since(fetched) > tenantListTTL {
			list, err := registry.List(ctx)
			if err != nil {
				mu.Unlock()
				return []*pgxpool.Pool{shared}, err
			}
			tenants, fetched = list, time.Now()
		}
		current := tenants
		mu.Unlock()

		pools := []*pgxpool.Pool{shared}
		for _, t := range current {
			if t.Strategy.Kind != tenancy.StrategyDedicatedDb {
				continue
			}
			p, err := router.PoolFor(ctx, t.ID)
			if err != nil {
				slog.Warn(
					"cannot open a tenant's database to drain audit entries",
					"tenant_id",
					t.ID,
					standard.LogError,
					err,
				)
				continue
			}
			pools = append(pools, p)
		}
		return pools, nil
	}
}
