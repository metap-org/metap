//go:build integration

package queue_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
	"github.com/metap-org/metap/pkg/testkit"
)

type picture struct {
	Name string `json:"name"`
}

// ask asks for a job in tenant's database, as a Step does, and moves it to the queue.
func ask(t *testing.T, tenantDB, service *pgxpool.Pool, tenant uuid.UUID, name string) {
	t.Helper()
	ctx := context.Background()
	event, err := queue.Event(tenant, "render", uuid.New(), picture{Name: name})
	require.NoError(t, err)
	tx, err := tenantDB.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, events.Emit(ctx, tx, event))
	require.NoError(t, tx.Commit(ctx))
	n, err := queue.Move(ctx, tenantDB, service, 10)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func stateOf(t *testing.T, service *pgxpool.Pool) (status string, attempts int, lastError string) {
	t.Helper()
	require.NoError(t, service.QueryRow(
		context.Background(),
		`SELECT status, attempts, coalesce(last_error, '') FROM meta_queue_jobs`,
	).Scan(&status, &attempts, &lastError))
	return status, attempts, lastError
}

func ready(t *testing.T, service *pgxpool.Pool) {
	t.Helper()
	_, err := service.Exec(context.Background(), `UPDATE meta_queue_jobs SET available_at = now()`)
	require.NoError(t, err)
}

func runOne(t *testing.T, w *queue.Worker, want bool) {
	t.Helper()
	worked, err := w.RunOne(context.Background())
	require.NoError(t, err)
	require.Equal(t, want, worked)
}

func TestAJobGoesFromTheTenantToTheHandler(t *testing.T) {
	tenantDB, service := testkit.NewPostgres(t), testkit.NewPostgres(t)
	tenant := uuid.New()
	ask(t, tenantDB, service, tenant, "tee")
	pending, err := queue.HasPending(context.Background(), tenantDB)
	require.NoError(t, err)
	require.False(t, pending)

	var got picture
	w := &queue.Worker{Pool: service, Handlers: map[string]queue.Handler{
		"render": {Run: func(ctx context.Context, job queue.Job) error {
			require.Equal(t, tenant, tenantctx.From(ctx))
			require.Equal(t, 1, job.Attempt)
			return job.Decode(&got)
		}},
	}}
	runOne(t, w, true)
	require.Equal(t, "tee", got.Name)
	status, _, _ := stateOf(t, service)
	require.Equal(t, "done", status)
	runOne(t, w, false)
}

func TestARolledBackChangeAsksForNothing(t *testing.T) {
	ctx := context.Background()
	db := testkit.NewPostgres(t)
	event, err := queue.Event(uuid.New(), "render", uuid.New(), picture{})
	require.NoError(t, err)
	tx, err := db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, events.Emit(ctx, tx, event))
	require.NoError(t, tx.Rollback(ctx))
	n, err := queue.Move(ctx, db, db, 10)
	require.NoError(t, err)
	require.Zero(t, n)
}

func TestAJobForLaterWaitsUntilThen(t *testing.T) {
	ctx, db := t.Context(), testkit.NewPostgres(t)
	for name, at := range map[string]time.Time{
		"late": time.Now().Add(-time.Hour), "later": time.Now().Add(time.Hour),
	} {
		event, err := queue.EventAt(uuid.New(), "render", uuid.New(), picture{Name: name}, at)
		require.NoError(t, err)
		tx, err := db.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, events.Emit(ctx, tx, event))
		require.NoError(t, tx.Commit(ctx))
	}
	n, err := queue.Move(ctx, db, db, 10)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	var done []string
	w := &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{
		"render": {Run: func(_ context.Context, job queue.Job) error {
			var got picture
			err := job.Decode(&got)
			done = append(done, got.Name)
			return err
		}},
	}}
	runOne(t, w, true)
	runOne(t, w, false)
	require.Equal(t, []string{"late"}, done)
	ready(t, db)
	runOne(t, w, true)
	require.Equal(t, []string{"late", "later"}, done)
}

func TestAFailedJobRunsAgainAndThenTellsItsRecord(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	runs, told := 0, 0
	w := &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{"render": {
		Run: func(context.Context, queue.Job) error {
			if runs++; runs == 2 {
				panic("a bad file")
			}
			return errors.New("no paper")
		},
		Failed: func(_ context.Context, _ queue.Job, cause error) error {
			require.EqualError(
				t,
				cause,
				map[int]string{1: "no paper", 2: queue.ErrStopped.Error()}[told+1],
			)
			if told++; told == 1 {
				return errors.New("the database is away")
			}
			return nil
		},
		MaxAttempts: 3,
	}}}
	runOne(t, w, true)
	status, attempts, last := stateOf(t, db)
	require.Equal(t, []any{"queued", 1, "no paper"}, []any{status, attempts, last})
	runOne(t, w, false) // It waits before the next attempt.

	ready(t, db)
	runOne(t, w, true)
	_, _, last = stateOf(t, db)
	require.Equal(t, "panic: a bad file", last)

	ready(t, db)
	runOne(t, w, true) // The third failure. Failed cannot write.
	ready(t, db)
	runOne(t, w, true) // Only Failed runs again.
	status, _, _ = stateOf(t, db)
	require.Equal(t, "failed", status)
	require.Equal(t, 3, runs)
	require.Equal(t, 2, told)
}

func TestAPermanentErrorIsNotTriedAgain(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	w := &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{"render": {
		Run: func(context.Context, queue.Job) error { return queue.Permanent(errors.New("not a picture")) },
	}}}
	runOne(t, w, true)
	status, attempts, last := stateOf(t, db)
	require.Equal(t, []any{"failed", 1, "not a picture"}, []any{status, attempts, last})
}

func TestTenantsTakeTurns(t *testing.T) {
	db := testkit.NewPostgres(t)
	busy, small := uuid.New(), uuid.New()
	for range 4 {
		ask(t, db, db, busy, "many")
	}
	ask(t, db, db, small, "one")
	var order []uuid.UUID
	w := &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{"render": {
		Run: func(_ context.Context, job queue.Job) error { order = append(order, job.Tenant); return nil },
	}}}
	for range 5 {
		runOne(t, w, true)
	}
	require.Equal(t, []uuid.UUID{busy, small, busy, busy, busy}, order)
}

func TestAJobOfAStoppedWorkerIsTakenOver(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	var runs atomic.Int32
	taken, lost := make(chan struct{}), make(chan error, 1)
	first := &queue.Worker{
		Pool:  db,
		Lease: 300 * time.Millisecond,
		Handlers: map[string]queue.Handler{"render": {
			Run: func(ctx context.Context, _ queue.Job) error {
				runs.Add(1)
				close(taken)
				<-ctx.Done()
				lost <- context.Cause(ctx)
				return ctx.Err()
			},
		}},
	}
	done := make(chan struct{})
	go func() { defer close(done); runOne(t, first, true) }()
	<-taken
	second := &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{"render": {
		Run: func(context.Context, queue.Job) error { runs.Add(1); return nil },
	}}}
	// The first renews its lease, so the job stays with it.
	time.Sleep(600 * time.Millisecond)
	runOne(t, second, false)
	// As if it had stopped renewing. It has not, so it can renew once more before the second one asks.
	require.Eventually(t, func() bool {
		ready(t, db)
		worked, err := second.RunOne(t.Context())
		return err == nil && worked
	}, 10*time.Second, time.Millisecond)
	require.ErrorContains(t, <-lost, "another worker")
	<-done
	require.EqualValues(t, 2, runs.Load())
	status, _, _ := stateOf(t, db)
	require.Equal(t, "done", status)
}

func TestAWorkerThatStopsGivesItsJobBack(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	ctx, stop := context.WithCancel(context.Background())
	w := &queue.Worker{
		Pool:  db,
		Slots: 2,
		Poll:  10 * time.Millisecond,
		Handlers: map[string]queue.Handler{"render": {
			Run: func(ctx context.Context, _ queue.Job) error { stop(); <-ctx.Done(); return ctx.Err() },
		}},
	}
	w.Run(ctx)
	status, attempts, _ := stateOf(t, db)
	require.Equal(t, []any{"queued", 0}, []any{status, attempts})
}

func TestEveryAttemptIsCounted(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	var outcomes []string
	result := errors.New("not yet")
	w := &queue.Worker{
		Pool: db,
		Handlers: map[string]queue.Handler{"render": {
			Run:         func(context.Context, queue.Job) error { return result },
			MaxAttempts: 2,
		}},
		Ended: func(job queue.Job, outcome string, _ time.Duration) {
			require.Equal(t, "render", job.Kind)
			outcomes = append(outcomes, outcome)
		},
	}
	runOne(t, w, true)
	ready(t, db)
	runOne(t, w, true)
	ask(t, db, db, uuid.New(), "mug")
	result = nil
	runOne(t, w, true)
	require.Equal(t, []string{queue.OutcomeRetry, queue.OutcomeFailed, queue.OutcomeDone}, outcomes)
}

func TestAJobWaitsForItsTenant(t *testing.T) {
	db, away, fine := testkit.NewPostgres(t), uuid.New(), uuid.New()
	ask(t, db, db, away, "one")
	ask(t, db, db, away, "two")
	ask(t, db, db, fine, "other")
	var (
		asked int
		done  []uuid.UUID
		gone  = errors.New("no database")
	)
	w := &queue.Worker{
		Pool: db,
		Handlers: map[string]queue.Handler{"render": {
			MaxAttempts: 1,
			Run: func(_ context.Context, job queue.Job) error {
				require.Equal(t, 1, job.Attempt, "waiting is no attempt")
				done = append(done, job.Tenant)
				return nil
			},
		}},
		Ready: func(ctx context.Context, tenant uuid.UUID) error {
			_, limited := ctx.Deadline()
			require.True(t, limited)
			if tenant == away {
				asked++
				return gone
			}
			return nil
		},
	}
	for range 3 {
		runOne(t, w, true)
	}
	runOne(t, w, false)
	require.Equal(t, []uuid.UUID{fine}, done)
	require.Equal(t, 1, asked, "the second job did not ask again")
	waits := func() (count int, longest float64) {
		require.NoError(
			t,
			db.QueryRow(t.Context(), `SELECT count(*), extract(epoch FROM max(available_at) - now())::float8
			FROM meta_queue_jobs WHERE status = 'queued' AND attempts = 0 AND last_error <> ''`).
				Scan(&count, &longest),
		)
		return count, longest
	}
	waiting, longest := waits()
	require.Equal(t, 2, waiting)
	require.LessOrEqual(t, longest, 1.0, "a short outage is over soon")
	time.Sleep(1100 * time.Millisecond)
	runOne(t, w, true)
	runOne(t, w, true)
	require.Equal(t, 2, asked)
	_, longest = waits()
	require.Greater(t, longest, 1.0, "the pause grows")

	// After a day it is the handler's turn to say what is wrong.
	_, err := db.Exec(t.Context(),
		`UPDATE meta_queue_jobs SET available_at = now(), created_at = now() - interval '25 hours'`)
	require.NoError(t, err)
	runOne(t, w, true)
	runOne(t, w, true)
	require.Equal(t, []uuid.UUID{fine, away, away}, done)
}

func TestAJobWaitsForWhatIsAway(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	var ran int
	w := &queue.Worker{
		Pool: db,
		Handlers: map[string]queue.Handler{"render": {
			MaxAttempts: 1,
			Run: func(_ context.Context, job queue.Job) error {
				ran++
				require.Equal(t, 1, job.Attempt, "waiting is no attempt")
				return queue.WaitIfAway(io.ErrUnexpectedEOF)
			},
		}},
	}
	for range 3 {
		ready(t, db)
		runOne(t, w, true)
		status, attempts, _ := stateOf(t, db)
		require.Equal(t, []any{"queued", 0}, []any{status, attempts})
	}
	// Not for ever.
	_, err := db.Exec(t.Context(),
		`UPDATE meta_queue_jobs SET available_at = now(), created_at = now() - interval '25 hours'`)
	require.NoError(t, err)
	runOne(t, w, true)
	status, _, _ := stateOf(t, db)
	require.Equal(t, "failed", status)
	require.Equal(t, 4, ran)
}

func TestJobsOfAClosedTenantWaitUntilItOpens(t *testing.T) {
	db, tenant := testkit.NewPostgres(t), uuid.New()
	ask(t, db, db, tenant, "tee")
	var (
		ran    int
		answer = fmt.Errorf("%w: not paid", queue.ErrTenantClosed)
	)
	// A new worker each time, as one remembers the answer for a while.
	work := func() {
		runOne(t, &queue.Worker{
			Pool: db,
			Handlers: map[string]queue.Handler{"render": {
				MaxAttempts: 1,
				Run: func(_ context.Context, job queue.Job) error {
					require.Equal(t, 1, job.Attempt, "waiting is no attempt")
					ran++
					return nil
				},
			}},
			Ready: func(context.Context, uuid.UUID) error { return answer },
		}, true)
	}
	for age, pause := range map[string]float64{
		"0 seconds":  15,
		"20 minutes": 120,
		"30 days":    900,
	} {
		_, err := db.Exec(
			t.Context(),
			`UPDATE meta_queue_jobs SET available_at = now(), created_at = now() - $1::text::interval`,
			age,
		)
		require.NoError(t, err)
		work()
		status, attempts, lastError := stateOf(t, db)
		require.Equal(t, []any{"queued", 0}, []any{status, attempts}, age)
		require.Contains(t, lastError, "not paid")
		var waits float64
		require.NoError(t, db.QueryRow(
			t.Context(),
			`SELECT extract(epoch FROM available_at - now())::float8 FROM meta_queue_jobs`,
		).Scan(&waits))
		require.InDelta(t, pause, waits, 5, age)
	}
	require.Zero(t, ran)
	answer = nil
	ready(t, db)
	work()
	require.Equal(t, 1, ran)
}

func TestJobsOfATenantThatIsGoneEnd(t *testing.T) {
	db := testkit.NewPostgres(t)
	ask(t, db, db, uuid.New(), "tee")
	var outcomes []string
	never := func() error { t.Error("nobody can do this job"); return nil }
	w := &queue.Worker{
		Pool: db,
		Handlers: map[string]queue.Handler{"render": {
			Run:    func(context.Context, queue.Job) error { return never() },
			Failed: func(context.Context, queue.Job, error) error { return never() },
		}},
		Ready: func(context.Context, uuid.UUID) error { return queue.ErrTenantGone },
		Ended: func(_ queue.Job, outcome string, _ time.Duration) { outcomes = append(outcomes, outcome) },
	}
	runOne(t, w, true)
	runOne(t, w, false)
	status, _, lastError := stateOf(t, db)
	require.Equal(t, []string{"failed", queue.ErrTenantGone.Error()}, []string{status, lastError})
	require.Equal(t, []string{queue.OutcomeFailed}, outcomes)
}
