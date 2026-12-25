//go:build integration

package queue_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/metap-org/metap/pkg/jobs/queue"
	"github.com/metap-org/metap/pkg/testkit"
)

// seen has the names of the pictures of each call.
type seen struct{ together, alone [][]string }

func names(jobs ...queue.Job) []string {
	out := []string{}
	for _, job := range jobs {
		var p picture
		if job.Decode(&p) == nil {
			out = append(out, p.Name)
		}
	}
	return out
}

func together(
	db *pgxpool.Pool,
	calls *seen,
	many func([]queue.Job) error,
	one func(queue.Job) error,
) *queue.Worker {
	return &queue.Worker{Pool: db, Handlers: map[string]queue.Handler{"render": {
		Most: 3, MaxAttempts: 2,
		RunMany: func(_ context.Context, jobs []queue.Job) error {
			calls.together = append(calls.together, names(jobs...))
			return many(jobs)
		},
		Run: func(_ context.Context, job queue.Job) error {
			calls.alone = append(calls.alone, names(job))
			return one(job)
		},
	}}}
}

func count(t *testing.T, db *pgxpool.Pool, where string) (n int) {
	t.Helper()
	require.NoError(
		t,
		db.QueryRow(t.Context(), `SELECT count(*) FROM meta_queue_jobs WHERE `+where).Scan(&n),
	)
	return n
}

func TestJobsOfOneTenantRunTogether(t *testing.T) {
	db, a, b := testkit.NewPostgres(t), uuid.New(), uuid.New()
	for i := range 4 {
		ask(t, db, db, a, fmt.Sprintf("a%d", i))
	}
	ask(t, db, db, b, "b0")
	calls := &seen{}
	w := together(
		db,
		calls,
		func([]queue.Job) error { return nil },
		func(queue.Job) error { return nil },
	)
	for range 3 {
		runOne(t, w, true)
	}
	runOne(t, w, false)
	// The other tenant has its turn between, and what is alone runs alone.
	require.Equal(t, [][]string{{"a0", "a1", "a2"}}, calls.together)
	require.Equal(t, [][]string{{"b0"}, {"a3"}}, calls.alone)
	require.Equal(t, 5, count(t, db, `status = 'done' AND attempts = 1 AND lease_token IS NULL`))
}

func TestOneWrongJobDoesNotHoldUpTheOthers(t *testing.T) {
	db, tenant := testkit.NewPostgres(t), uuid.New()
	for _, name := range []string{"good", "wrong", "fine"} {
		ask(t, db, db, tenant, name)
	}
	calls := &seen{}
	wrong := errors.New("no such picture")
	w := together(db, calls, func(jobs []queue.Job) error {
		if slices.Contains(names(jobs...), "wrong") {
			return wrong
		}
		return nil
	}, func(job queue.Job) error {
		if names(job)[0] == "wrong" {
			return wrong
		}
		return nil
	})
	runOne(t, w, true)
	require.Equal(t, [][]string{{"good"}, {"wrong"}, {"fine"}}, calls.alone)
	require.Equal(t, 2, count(t, db, `status = 'done'`))
	require.Equal(
		t,
		1,
		count(t, db, `status = 'queued' AND attempts = 1 AND last_error = 'no such picture'`),
	)

	// It gets no company any more.
	ask(t, db, db, tenant, "new")
	ready(t, db)
	runOne(t, w, true)
	runOne(t, w, true)
	require.Len(t, calls.together, 1)
	require.Equal(t, 1, count(t, db, `status = 'failed'`))
	require.Equal(t, 3, count(t, db, `status = 'done'`))
}

func TestJobsTogetherWaitForWhatIsAway(t *testing.T) {
	db, tenant := testkit.NewPostgres(t), uuid.New()
	ask(t, db, db, tenant, "a")
	ask(t, db, db, tenant, "b")
	calls := &seen{}
	w := together(db, calls, func([]queue.Job) error {
		return queue.WaitIfAway(io.ErrUnexpectedEOF)
	}, func(queue.Job) error { return nil })
	runOne(t, w, true)
	require.Empty(t, calls.alone)
	require.Equal(t, 2, count(t, db, `status = 'queued' AND attempts = 0 AND available_at > now()`))
}

func TestJobsTogetherGoBackWhenTheWorkerStops(t *testing.T) {
	db, tenant := testkit.NewPostgres(t), uuid.New()
	ask(t, db, db, tenant, "a")
	ask(t, db, db, tenant, "b")
	ctx, stop := context.WithCancel(t.Context())
	w := together(db, &seen{}, func([]queue.Job) error { stop(); return ctx.Err() }, nil)
	_, err := w.RunOne(ctx)
	require.NoError(t, err)
	require.Equal(
		t,
		2,
		count(t, db, `status = 'queued' AND attempts = 0 AND available_at <= now()`),
	)
}

func TestAWorkerThatLostOneOfItsJobsSaysNothingAboutIt(t *testing.T) {
	db, tenant := testkit.NewPostgres(t), uuid.New()
	ask(t, db, db, tenant, "a")
	ask(t, db, db, tenant, "b")
	w := together(db, &seen{}, func(jobs []queue.Job) error {
		_, err := db.Exec(
			t.Context(),
			`UPDATE meta_queue_jobs SET lease_token = gen_random_uuid() WHERE id = $1`,
			jobs[1].ID,
		)
		return err
	}, nil)
	runOne(t, w, true)
	require.Equal(t, 1, count(t, db, `status = 'done'`))
	require.Equal(t, 1, count(t, db, `status = 'running'`))
}
