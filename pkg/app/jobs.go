package app

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/kit/env"
	"github.com/metap-org/metap/pkg/web"
)

// startJobs does the service's jobs in the background until ctx ends. wait returns when the last one has
// stopped, so the process does not leave before its jobs are back in the queue.
func startJobs(
	ctx context.Context,
	state *web.State,
	opts Options,
	pool *pgxpool.Pool,
	ended func(job queue.Job, outcome string, took time.Duration),
) (wait func(), err error) {
	slots := env.Int("JOBS_SLOTS", 1)
	if opts.Jobs == nil || slots <= 0 {
		return func() {}, nil
	}
	handlers, err := opts.Jobs(state)
	if err != nil {
		return nil, fmt.Errorf("building the job handlers: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	worker, done := &queue.Worker{
		Pool:     pool,
		Handlers: handlers,
		Slots:    slots,
		Ended:    ended,
		Ready:    state.Router.Reachable,
	}, make(chan struct{})
	go func() {
		defer close(done)
		worker.Run(ctx)
	}()
	return func() { cancel(); <-done }, nil
}
