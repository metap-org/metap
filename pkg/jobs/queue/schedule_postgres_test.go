//go:build integration

package queue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/testkit"
)

func list(ids ...uuid.UUID) func(context.Context) ([]uuid.UUID, error) {
	return func(context.Context) ([]uuid.UUID, error) { return ids, nil }
}

func several(n int) []uuid.UUID {
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.New()
	}
	return ids
}

func countJobs(t *testing.T, db *pgxpool.Pool, where string) (n int) {
	t.Helper()
	require.NoError(
		t,
		db.QueryRow(context.Background(), `SELECT count(*) FROM meta_queue_jobs WHERE `+where).
			Scan(&n),
	)
	return n
}

func TestEachTenantGetsOneJobForATime(t *testing.T) {
	ctx := context.Background()
	db := testkit.NewPostgres(t)
	s, tenants := Schedule{Kind: "k", Cron: "0 2 * * *"}, several(50)
	start := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	next, err := s.fire(ctx, db, start, list(tenants...))
	require.NoError(t, err)
	require.Equal(t, start.Add(14*time.Hour), next.UTC())
	require.Zero(t, countJobs(t, db, "true"), "a new schedule waits for its next time")

	// Eight processes at once, three days later.
	var group sync.WaitGroup
	failures := make(chan error, 8)
	for range 8 {
		group.Go(func() {
			_, err := s.fire(ctx, db, start.AddDate(0, 0, 3), list(tenants...))
			failures <- err
		})
	}
	group.Wait()
	close(failures)
	for err := range failures {
		require.NoError(t, err)
	}
	require.Equal(t, 50, countJobs(t, db, `payload->>'at' = '2030-01-04T02:00:00Z'`))
	require.Equal(
		t,
		50,
		countJobs(t, db, "true"),
		"of the times that nobody saw only the last one counts",
	)

	// One tenant has not done its job by the next day.
	_, err = db.Exec(
		ctx,
		`UPDATE meta_queue_jobs SET status = 'done', finished_at = now() WHERE tenant_id <> $1`,
		tenants[0],
	)
	require.NoError(t, err)
	_, err = s.fire(ctx, db, start.AddDate(0, 0, 4), list(tenants...))
	require.NoError(t, err)
	require.Equal(t, 50, countJobs(t, db, "status = 'queued'"), "nobody has two that wait")
}

func TestATimeIsMadeUpForWhenTheTenantsCannotBeListed(t *testing.T) {
	ctx := context.Background()
	db := testkit.NewPostgres(t)
	s, now := Schedule{Kind: "k", Cron: "* * * * *"}, time.Now()
	_, err := s.fire(ctx, db, now, nil)
	require.NoError(t, err)
	_, err = s.fire(ctx, db, now.Add(time.Minute), func(context.Context) ([]uuid.UUID, error) {
		return nil, errors.New("away")
	})
	require.ErrorContains(t, err, "away")
	_, err = s.fire(ctx, db, now.Add(time.Minute), list(several(3)...))
	require.NoError(t, err)
	require.Equal(t, 3, countJobs(t, db, "true"))
}

func TestStartsAreSpread(t *testing.T) {
	ctx := context.Background()
	db := testkit.NewPostgres(t)
	s, now := Schedule{Kind: "k", Cron: "* * * * *", Over: time.Hour}, time.Now()
	_, err := s.fire(ctx, db, now, nil)
	require.NoError(t, err)
	_, err = s.fire(ctx, db, now.Add(time.Minute), list(several(1000)...))
	require.NoError(t, err)
	require.Zero(
		t,
		countJobs(
			t,
			db,
			"available_at > now() + interval '1 hour' OR available_at < now() - interval '1 minute'",
		),
	)
	for _, quarter := range []string{"0", "15", "30", "45"} {
		n := countJobs(
			t,
			db,
			"available_at - now() BETWEEN interval '"+quarter+" min' AND interval '"+quarter+" min' + interval '15 min'",
		)
		require.InDelta(t, 250, n, 70, quarter)
	}
}

func TestRunSchedulesWakesInTime(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	db := testkit.NewPostgres(t)
	_, err := db.Exec(
		ctx,
		`INSERT INTO meta_queue_schedules VALUES ('k', now() - interval '2 minutes')`,
	)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunSchedules(ctx, db, []Schedule{{Kind: "k", Cron: "* * * * *"}}, list(uuid.New()))
	}()
	require.Eventually(
		t,
		func() bool { return countJobs(t, db, "true") == 1 },
		5*time.Second,
		20*time.Millisecond,
	)
	cancel()
	<-done
}
