package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/tenancy"
	"github.com/metap-org/metap/pkg/web"
)

// startJobs does the service's jobs in the background until ctx ends. wait returns when the last one has
// stopped, so the process does not leave before its jobs are back in the queue.
func startJobs(
	ctx context.Context,
	state *web.State,
	opts Options,
	pool *pgxpool.Pool,
	metrics *serviceMetrics,
) (wait func(), err error) {
	slots := env.Int("JOBS_SLOTS", 1)
	if err := queue.CheckSchedules(opts.Schedules); err != nil {
		return nil, err
	}
	if opts.Jobs == nil && len(opts.Schedules) > 0 {
		return nil, errors.New("Options.Schedules needs Options.Jobs, which does the jobs")
	}
	if opts.Jobs == nil || slots <= 0 {
		return func() {}, nil
	}
	handlers, err := opts.Jobs(state)
	if err != nil {
		return nil, fmt.Errorf("building the job handlers: %w", err)
	}
	for _, s := range opts.Schedules {
		if _, ok := handlers[s.Kind]; !ok {
			return nil, fmt.Errorf("the schedule of %q: no job of this service", s.Kind)
		}
	}
	if handlers, err = chosenJobs(handlers, env.String("JOBS_KINDS", "")); err != nil {
		return nil, fmt.Errorf("JOBS_KINDS: %w", err)
	}
	metrics.expectJobs(slices.Collect(maps.Keys(handlers)))
	schedules := slices.DeleteFunc(slices.Clone(opts.Schedules), func(s queue.Schedule) bool {
		_, here := handlers[s.Kind]
		return !here
	})
	tenants, err := scheduledTenants(opts.Registry, state.DefaultTenant)
	if err != nil && len(schedules) > 0 {
		return nil, err
	}
	ready := state.Router.Reachable
	if opts.KeepJobsOfClosedTenants {
		ready = openAndReachable(state.Router)
	}
	ctx, cancel := context.WithCancel(ctx)
	worker, done := &queue.Worker{
		Pool:     pool,
		Handlers: handlers,
		Slots:    slots,
		Ended:    metrics.jobEnded,
		Ready:    ready,
		Lease:    time.Duration(env.Int("JOBS_LEASE_SECONDS", 60)) * time.Second,
	}, make(chan struct{})
	if len(schedules) > 0 {
		go queue.RunSchedules(ctx, pool, schedules, tenants)
	}
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()
	return func() { cancel(); <-done }, nil
}

// scheduledTenants lists who gets the jobs of Options.Schedules. The jobs of a tenant that moves wait until it is there.
func scheduledTenants(
	registry tenancy.TenantRegistry,
	single uuid.UUID,
) (func(context.Context) ([]uuid.UUID, error), error) {
	if registry == nil {
		return func(context.Context) ([]uuid.UUID, error) { return []uuid.UUID{single}, nil }, nil
	}
	lister, ok := registry.(tenancy.TenantLister)
	if !ok {
		return nil, errors.New("Options.Schedules needs a Registry that lists its tenants")
	}
	return func(ctx context.Context) ([]uuid.UUID, error) {
		all, err := lister.List(ctx)
		if err != nil {
			return nil, err
		}
		var open []uuid.UUID
		for _, t := range all {
			if t.Status == tenancy.StatusActive || t.Status == tenancy.StatusMigrating {
				open = append(open, t.ID)
			}
		}
		return open, nil
	}, nil
}

// openAndReachable is queue.Worker.Ready for Options.KeepJobsOfClosedTenants.
func openAndReachable(router *tenancy.Router) func(context.Context, uuid.UUID) error {
	return func(ctx context.Context, tenant uuid.UUID) error {
		_, err := router.PoolFor(ctx, tenant)
		if refused, ok := errors.AsType[*tenancy.RouterError](err); ok {
			switch refused.Kind {
			case tenancy.ErrTenantSuspended, tenancy.ErrTenantExpired:
				return fmt.Errorf("%w: %w", queue.ErrTenantClosed, err)
			case tenancy.ErrTenantDeleted:
				return fmt.Errorf("%w: %w", queue.ErrTenantGone, err)
			}
		}
		if err != nil {
			return err
		}
		return router.Reachable(ctx, tenant)
	}
}

// chosenJobs keeps the handlers that JOBS_KINDS names: "a,b" is only these kinds, and "-a,-b" all but
// these. A kind that the service does not know is an error, because its jobs would wait without a word.
func chosenJobs(handlers map[string]queue.Handler, kinds string) (map[string]queue.Handler, error) {
	if strings.TrimSpace(kinds) == "" {
		return handlers, nil
	}
	named, without := map[string]queue.Handler{}, maps.Clone(handlers)
	excluded := 0
	names := strings.Split(kinds, ",")
	for _, name := range names {
		kind, exclude := strings.CutPrefix(strings.TrimSpace(name), "-")
		handler, known := handlers[kind]
		if !known {
			return nil, fmt.Errorf("%q is no job of this service", kind)
		}
		if exclude {
			excluded++
		}
		named[kind] = handler
		delete(without, kind)
	}
	switch excluded {
	case 0:
		return named, nil
	case len(names):
		return without, nil
	}
	return nil, errors.New("name either the kinds to do or, each with a -, those not to do")
}
