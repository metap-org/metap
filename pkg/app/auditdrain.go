package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/outbox"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web"
)

// tenantListTTL is how long the list of tenants with a dedicated database is reused between polls.
const tenantListTTL = 30 * time.Second

// startOutboxDrains runs the audit drain and the drain of jobs (pkg/jobs/queue) in the background until
// ctx ends. A write puts its audit entry in the outbox in its own transaction; the audit drain moves the entries into each tenant's hash
// chain (a second or less later). It drains the shared database and the dedicated databases that are
// in use, since an entry lives where the write it describes was made.
//
// A tenant that nobody uses costs no connection. Its database can still hold entries, from another
// process or from before a restart, so sweepOutboxes looks at each at the start and then every
// AUDIT_DRAIN_SWEEP_SECONDS (default 300, 0 = never).
//
// With OUTBOX_IDLE_POLL_SECONDS a database in use is looked at every AUDIT_DRAIN_POLL_MS only for some seconds after
// this process wrote to it, and otherwise that often. By default it is looked at each time.
//
// Jobs take the same way, to the queue in the shared database.
//
// Rows that were handled go after OUTBOX_KEEP_DAYS (default 7, 0 = never). OUTBOX_EVENTS_UNUSED=true is for a
// deployment without cmd/outbox-publisher and Options.Events: events that nobody publishes then go after as long.
//
// AUDIT_DRAIN_DISABLED=true turns the audit drain off in a process when another one (cmd/outbox-publisher)
// drains instead. Running several is harmless: writing an entry is idempotent.
func startOutboxDrains(
	ctx context.Context,
	shared *pgxpool.Pool,
	router *tenancy.Router,
	registry tenancy.TenantRegistry,
	store *audit.PostgresStore,
	sendsEvents bool,
) {
	startAuditPartitions(ctx, shared, router)
	poll := env.Millis("AUDIT_DRAIN_POLL_MS", 500*time.Millisecond)
	batch := env.Int("AUDIT_DRAIN_BATCH_SIZE", 100)
	inUse := poolsInUse(shared, router)
	go queue.RunMove(ctx, watched(inUse), shared, poll, batch)
	if !env.Bool("AUDIT_DRAIN_DISABLED") {
		go audit.RunDrain(ctx, watched(inUse), store, poll, batch)
	}

	removal := outbox.Removal{
		Keep:         time.Duration(env.Int("OUTBOX_KEEP_DAYS", 7)) * 24 * time.Hour,
		UnusedEvents: env.Bool("OUTBOX_EVENTS_UNUSED") && !sendsEvents,
	}
	if removal.Keep > 0 {
		go cleanOutboxes(ctx, inUse, removal)
	}

	lister, _ := registry.(tenancy.TenantLister)
	every := time.Duration(env.Int("AUDIT_DRAIN_SWEEP_SECONDS", 300)) * time.Second
	if lister == nil || every <= 0 {
		return
	}
	go func() {
		for {
			if err := sweepOutboxes(
				ctx,
				router,
				lister,
				removal,
				sendsEvents,
			); err != nil &&
				ctx.Err() == nil {
				slog.ErrorContext(
					ctx,
					"looking into the outboxes of idle tenants",
					standard.LogError,
					err,
				)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
		}
	}()
}

// startEvents sends the events of the databases in use to the broker of the service, if it has one (Options.Events).
// Several processes can do it: one at a time sends those of a database.
func startEvents(
	ctx context.Context,
	state *web.State,
	opts Options,
	shared *pgxpool.Pool,
	router *tenancy.Router,
) error {
	if opts.Events == nil {
		return nil
	}
	sender, err := opts.Events(state)
	if err != nil {
		return fmt.Errorf("connecting events to a broker: %w", err)
	}
	poll := env.Millis("AUDIT_DRAIN_POLL_MS", 500*time.Millisecond)
	go outbox.RunSend(
		ctx,
		watched(poolsInUse(shared, router)),
		sender,
		poll,
		env.Int("EVENTS_BATCH_SIZE", 500),
	)
	return nil
}

type poolLister = func(context.Context) ([]*pgxpool.Pool, error)

// poolsInUse are the shared database and those of tenants that are open.
func poolsInUse(shared *pgxpool.Pool, router *tenancy.Router) poolLister {
	return func(context.Context) ([]*pgxpool.Pool, error) {
		return append([]*pgxpool.Pool{shared}, router.OpenDedicatedPools()...), nil
	}
}

// watched leaves out the databases that need no look now. Each drain has a watch of its own.
func watched(pools poolLister) poolLister {
	watch := outbox.Watch{Idle: env.Seconds("OUTBOX_IDLE_POLL_SECONDS", 0)}
	return func(ctx context.Context) ([]*pgxpool.Pool, error) {
		all, err := pools(ctx)
		return watch.Due(all), err
	}
}

// sweepOutboxes looks for audit entries, jobs and events to send in the dedicated database of each active tenant that is not in
// use, over one connection that it closes again. Where it finds some it opens the tenant's pool, and
// the drain does the rest. It also removes the old rows there.
func sweepOutboxes(
	ctx context.Context,
	router *tenancy.Router,
	registry tenancy.TenantLister,
	removal outbox.Removal,
	sendsEvents bool,
) error {
	tenants, err := registry.List(ctx)
	if err != nil {
		return err
	}
	// A server that does not answer costs the whole limit once, and not for each of its tenants.
	silent := map[string]bool{}
	for _, t := range tenants {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if t.Status != tenancy.StatusActive || t.Strategy.Kind != tenancy.StrategyDedicatedDb ||
			router.HasOpenPool(t.Strategy) {
			continue
		}
		server := ""
		if config, err := router.DedicatedConfig(ctx, t.Strategy); err == nil {
			server = outbox.Server(config)
		}
		if silent[server] {
			continue
		}
		pending, err := lookIntoOutbox(ctx, router, t.Strategy, removal, sendsEvents)
		if server != "" && errors.Is(err, context.DeadlineExceeded) {
			silent[server] = true
		}
		if err == nil && pending {
			_, err = router.PoolFor(ctx, t.ID)
		}
		if err != nil {
			slog.WarnContext(
				ctx,
				"cannot look into a tenant's outbox",
				"tenant_id",
				t.ID,
				standard.LogError,
				err,
			)
		}
	}
	return nil
}

// cleanOutboxes removes the old rows of the databases in use, now and then every hour.
func cleanOutboxes(
	ctx context.Context,
	inUse func(context.Context) ([]*pgxpool.Pool, error),
	removal outbox.Removal,
) {
	for {
		pools, err := inUse(ctx)
		for _, pool := range pools {
			if _, failed := outbox.RemoveOld(ctx, pool, removal); failed != nil {
				err = failed
			}
		}
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "removing old outbox rows", standard.LogError, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// lookIntoOutbox reports whether a database holds entries or jobs that wait, and removes its old rows.
func lookIntoOutbox(
	ctx context.Context,
	router *tenancy.Router,
	strategy tenancy.TenantStrategy,
	removal outbox.Removal,
	sendsEvents bool,
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := router.ConnectDedicated(ctx, strategy)
	if err != nil {
		return false, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if pending, err := audit.HasPending(ctx, conn); err != nil || pending {
		return pending, err
	}
	pending, err := queue.HasPending(ctx, conn)
	if err == nil && !pending && sendsEvents {
		pending, err = outbox.HasUnsent(ctx, conn)
	}
	if err != nil || pending || removal.Keep <= 0 {
		return pending, err
	}
	// What is left after the timeout goes at the next look.
	_, err = outbox.RemoveOld(ctx, conn, removal)
	return false, err
}

// startAuditPartitions keeps the audit table's month partitions created ahead (every day, three
// months ahead by default; AUDIT_PARTITION_INTERVAL_SECONDS=0 turns it off), so a service that does
// not run cmd/cron-scheduler never lets entries fall into the default partition. The dedicated databases
// of tenants in use are covered as well.
func startAuditPartitions(ctx context.Context, shared *pgxpool.Pool, router *tenancy.Router) {
	every := env.Int("AUDIT_PARTITION_INTERVAL_SECONDS", 86400)
	if every <= 0 {
		return
	}
	interval := time.Duration(every) * time.Second
	ahead := env.Int("AUDIT_PARTITION_MONTHS_AHEAD", 3)
	go audit.RunPartitionMaintenance(ctx, shared, interval, ahead)
	go audit.RunTenantPartitionMaintenance(ctx, router.OpenDedicatedPools, interval, ahead)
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
				slog.WarnContext(
					ctx,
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
