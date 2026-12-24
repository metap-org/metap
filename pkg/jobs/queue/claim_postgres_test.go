//go:build integration

package queue

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

const waitingJobs = `INSERT INTO meta_queue_jobs (id, tenant_id, kind, payload, available_at)
	SELECT gen_random_uuid(), md5((i % $1)::text)::uuid, 'k', '{}', now() - i * interval '1 ms'
	FROM generate_series(1, $2::int) i`

// A peak comes faster than Postgres renews its statistics, and that is when a claim must be cheap.
func TestAClaimCostsTheSameWithManyJobsWaiting(t *testing.T) {
	ctx := context.Background()
	db := testkit.NewPostgres(t)
	exec := func(sql string, args ...any) {
		_, err := db.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`ALTER TABLE meta_queue_jobs SET (autovacuum_enabled = false)`)
	exec(waitingJobs, 16, 3000)
	exec(`UPDATE meta_queue_jobs SET status = 'done', started_at = now(), finished_at = now()`)
	exec(`VACUUM ANALYZE meta_queue_jobs`)
	exec(waitingJobs, 16, 3000)

	blocks := func() int {
		tx, err := db.Begin(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx) //nolint:errcheck
		var plan []struct {
			Plan struct {
				Hit  int `json:"Shared Hit Blocks"`
				Read int `json:"Shared Read Blocks"`
			}
		}
		require.NoError(t, tx.QueryRow(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+claimSQL,
			[]string{"k"}, uuid.New(), 60.0).Scan(&plan))
		return plan[0].Plan.Hit + plan[0].Plan.Read
	}
	require.Less(t, blocks(), 1000, "with the statistics from before the peak")
	exec(`ANALYZE meta_queue_jobs`)
	require.Less(t, blocks(), 1000, "with new statistics")
}

func TestManySlotsTakeEachJobOnceAndInTurns(t *testing.T) {
	const tenants, jobs, slots = 5, 200, 8
	ctx := context.Background()
	db := testkit.NewPostgres(t)
	_, err := db.Exec(ctx, waitingJobs, tenants, jobs)
	require.NoError(t, err)
	// One tenant has many more, and must not hold up the others.
	_, err = db.Exec(ctx, waitingJobs, 1, jobs)
	require.NoError(t, err)

	var (
		mu    sync.Mutex
		order []uuid.UUID
		seen  = map[uuid.UUID]int{}
		group sync.WaitGroup
	)
	w := &Worker{
		Pool: db,
		Handlers: map[string]Handler{"k": {Run: func(_ context.Context, job Job) error {
			mu.Lock()
			defer mu.Unlock()
			seen[job.ID]++
			order = append(order, job.Tenant)
			return nil
		}}},
	}
	failures := make(chan error, slots)
	for range slots {
		group.Go(func() {
			for {
				worked, err := w.RunOne(ctx)
				if err != nil {
					failures <- err
					return
				}
				if !worked {
					return
				}
			}
		})
	}
	group.Wait()
	close(failures)
	for err := range failures {
		require.NoError(t, err)
	}
	require.Len(t, seen, 2*jobs)
	require.Len(t, order, 2*jobs, "a job ran twice")
	count := map[uuid.UUID]int{}
	for _, tenant := range order[:jobs/2] {
		count[tenant]++
	}
	require.Len(t, count, tenants)
	for tenant, n := range count {
		require.InDelta(t, jobs/2/tenants, n, 12, tenant)
	}
}
