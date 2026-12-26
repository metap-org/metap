package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/observe/spans"
	"github.com/metap-org/metap/pkg/tenancy/tenantctx"
)

// Handler does the jobs of one kind.
type Handler struct {
	// Run does the job. An error lets it run again later, unless it is Permanent, and see WaitIfAway. ctx names the tenant
	// (tenantctx) and ends when another worker has taken the job or Timeout is over.
	Run func(ctx context.Context, job Job) error
	// RunMany, if set, does several waiting jobs of one tenant together, up to Most, where one of them costs much
	// less than alone. It must do all of them or none, in one transaction. When it returns an error, each of them runs
	// alone with Run, so one that is wrong does not hold up the others. It gets first attempts only.
	RunMany func(ctx context.Context, jobs []Job) error
	// Most is how many jobs RunMany gets at once (0 = 20).
	Most int
	// Failed, if set, is told when a job will not run again, to write that on its record. cause is what
	// Run last returned, or ErrStopped. When Failed returns an error it is called again later.
	Failed func(ctx context.Context, job Job, cause error) error
	// MaxAttempts is how often Run may start (0 = 3).
	MaxAttempts int
	// Timeout ends one attempt (0 = 5 minutes).
	Timeout time.Duration
}

// ErrStopped is the cause of a job whose workers all stopped without a word, for example because the
// machine had no memory left.
var ErrStopped = errors.New("the worker stopped during the job")

var (
	// ErrTenantClosed in the answer of Ready is a tenant that somebody closed and may open again: its jobs
	// wait however long that takes, and are looked at less often the older they are.
	ErrTenantClosed = errors.New("the tenant is closed")
	// ErrTenantGone in the answer of Ready is a tenant that does not come back: its jobs end as failed. Failed
	// is not told, as the record it would write to is gone too.
	ErrTenantGone = errors.New("the tenant is gone")
)

var errLeaseLost = errors.New("another worker has the job by now")

type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }

// Permanent marks an error that another attempt would only repeat.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// Worker does jobs from the queue in Pool. Zero values get the defaults below.
type Worker struct {
	Pool     *pgxpool.Pool
	Handlers map[string]Handler
	// Slots is how many jobs run at once (1).
	Slots int
	// Poll is the pause while there is nothing to do (1 second).
	Poll time.Duration
	// Lease is how long a job stays with a worker that stopped (1 minute). A live one renews it.
	Lease time.Duration
	// RetryPause is the pause after the first failure. It grows with each attempt (5 seconds).
	RetryPause time.Duration
	// Keep is how long finished jobs stay for a person to look at (7 days).
	Keep time.Duration
	// Ready, if set, says whether the data of a tenant can be reached now. If it returns an error the job waits
	// and that is no attempt, so an outage of the tenant's database, or its move to another server, does not use
	// up the attempts. A job that is a day old runs all the same, unless the error is ErrTenantClosed or
	// ErrTenantGone.
	Ready func(ctx context.Context, tenant uuid.UUID) error
	// Ended, if set, is told about every attempt, to count them: outcome is one of the Outcome constants.
	Ended func(job Job, outcome string, took time.Duration)

	mu sync.Mutex
	// away has the tenants that were not ready.
	away map[uuid.UUID]absence
}

// absence is why a tenant was not ready, and until when nobody asks again.
type absence struct {
	cause error
	pause time.Duration
	until time.Time
}

const (
	// awayPause is the longest that a tenant that is not ready is left alone. It is firstPause at first and then
	// doubles, so that a short outage is over soon for its jobs too.
	awayPause  = 15 * time.Second
	firstPause = time.Second
	// closedPause is the longest pause of a job whose tenant is closed.
	closedPause = 15 * time.Minute
	// readyLimit is how long Ready can take. It keeps a slot from the jobs of others.
	readyLimit = 5 * time.Second
	// waitsAtMost is the age at which a job no longer waits for Ready.
	waitsAtMost = 24 * time.Hour
)

// What became of an attempt.
const (
	OutcomeDone   = "done"
	OutcomeRetry  = "retry"
	OutcomeFailed = "failed"
	// OutcomeLost is an attempt whose job another worker has by now.
	OutcomeLost = "lost"
)

func orDefault[T int | time.Duration](value, otherwise T) T {
	if value <= 0 {
		return otherwise
	}
	return value
}

// Run works until ctx ends, and then gives the jobs it had back to the queue.
func (w *Worker) Run(ctx context.Context) {
	var group sync.WaitGroup
	for range orDefault(w.Slots, 1) {
		group.Go(func() {
			for ctx.Err() == nil {
				worked, err := w.RunOne(ctx)
				switch {
				case err != nil && ctx.Err() == nil:
					slog.ErrorContext(ctx, "the job queue failed", standard.LogError, err)
					sleep(ctx, 5*time.Second)
				case !worked:
					sleep(ctx, orDefault(w.Poll, time.Second))
				}
			}
		})
	}
	group.Go(func() {
		for {
			if err := w.removeOld(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "removing finished jobs", standard.LogError, err)
			}
			if !sleep(ctx, time.Hour) {
				return
			}
		}
	})
	group.Wait()
}

func (w *Worker) removeOld(ctx context.Context) error {
	_, err := w.Pool.Exec(
		ctx,
		`DELETE FROM meta_queue_jobs WHERE finished_at < now() - $1 * interval '1 second'`,
		orDefault(w.Keep, 7*24*time.Hour).Seconds(),
	)
	return err
}

// RunOne does the next job, if there is one, and reports whether there was. A job that fails is not an
// error here.
func (w *Worker) RunOne(ctx context.Context) (bool, error) {
	job, err := w.claim(ctx)
	if err != nil || job == nil {
		return false, err
	}
	handler := w.Handlers[job.Kind]
	log := slog.With(
		"job",
		job.ID,
		"kind",
		job.Kind,
		standard.LogTenantID,
		job.Tenant,
		standard.LogAttempt,
		job.Attempt,
	)
	if err := w.reachable(ctx, *job); err != nil && ctx.Err() == nil {
		if errors.Is(err, ErrTenantGone) {
			log.WarnContext(ctx, "job dropped", standard.LogError, err)
			if w.Ended != nil {
				w.Ended(*job, OutcomeFailed, 0)
			}
			return true, w.finish(ctx, *job, "failed", err)
		}
		return true, w.postpone(ctx, *job, err)
	}
	if handler.RunMany != nil && job.Attempt == 1 {
		more, err := w.claimMore(ctx, *job, orDefault(handler.Most, 20)-1)
		if err != nil {
			// The first one is ours all the same.
			slog.ErrorContext(ctx, "taking more jobs", standard.LogError, err)
		}
		if len(more) > 0 {
			return true, w.runMany(ctx, append([]Job{*job}, more...), handler)
		}
	}
	return true, w.runAlone(ctx, *job, handler)
}

// runMany does jobs together, and each alone when that fails.
func (w *Worker) runMany(ctx context.Context, jobs []Job, handler Handler) error {
	first := jobs[0]
	log := slog.With("kind", first.Kind, standard.LogTenantID, first.Tenant, "jobs", len(jobs))
	started := time.Now()
	// Several requests asked for them, so none of these is named.
	together := httpx.WithRequestIDs(ctx, httpx.RequestIDs{RequestID: first.ID.String()})
	together, span := spans.Enter(together, spans.Consumer, first.span(),
		slog.Int("jobs", len(jobs)), slog.String(standard.LogTenantID, first.Tenant.String()))
	cause := w.leased(together, jobs, handler, func(ctx context.Context) error {
		return handler.RunMany(ctx, jobs)
	})
	took := time.Since(started)
	problem := problemOf(cause)
	span.End(problem)
	if span != nil {
		// The trace of a request has its job, whether that ran alone or not.
		for _, job := range jobs {
			span.For(
				job.around(ctx),
				problem,
				append(job.fields(), slog.Int("together", len(jobs)))...)
		}
	}
	ended := func(outcome string) {
		if w.Ended != nil {
			for _, job := range jobs {
				w.Ended(job, outcome, took)
			}
		}
	}
	_, away := errors.AsType[awayError](cause)
	switch {
	case cause == nil:
		for _, job := range jobs {
			// One for each, as each belongs to another request.
			slog.InfoContext(
				job.around(ctx),
				"job done",
				"ms",
				took.Milliseconds(),
				"together",
				len(jobs),
			)
		}
		ended(OutcomeDone)
		return ignoreLost(w.updateAll(ctx, jobs, setFinished, "done", nil))
	case errors.Is(cause, errLeaseLost):
		// Those that we still have are free again when their lease is over.
		log.WarnContext(ctx, "jobs were taken over")
		ended(OutcomeLost)
		return nil
	case ctx.Err() != nil:
		return w.giveBack(context.WithoutCancel(ctx), jobs...)
	case away && time.Since(first.asked) <= waitsAtMost:
		log.WarnContext(ctx, "jobs wait for something that is away", standard.LogError, cause)
		ended(OutcomeRetry)
		return ignoreLost(
			w.updateAll(ctx, jobs, setWaiting, errorText(cause), w.awayFor(first).Seconds()),
		)
	}
	log.WarnContext(ctx, "jobs failed together, each runs alone now", standard.LogError, cause)
	for i, job := range jobs {
		// The jobs before it may have taken longer than the lease.
		if err := w.extend(ctx, jobs[i:i+1]); errors.Is(err, errLeaseLost) {
			continue
		}
		if err := w.runAlone(ctx, job, handler); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) runAlone(ctx context.Context, job Job, handler Handler) error {
	log := slog.With(
		"job",
		job.ID,
		"kind",
		job.Kind,
		standard.LogTenantID,
		job.Tenant,
		standard.LogAttempt,
		job.Attempt,
	)
	started := time.Now()
	// So that what it does can be found, such as a slow query.
	ctx = job.around(ctx)
	ctx, span := spans.Enter(ctx, spans.Consumer, job.span(), job.fields()...)
	cause := ErrStopped
	// Late, so that it also has the statement that ends the job.
	defer func() { span.End(problemOf(cause)) }()

	last := orDefault(handler.MaxAttempts, 3)
	if job.Attempt <= last {
		cause = w.leased(
			ctx,
			[]Job{job},
			handler,
			func(ctx context.Context) error { return handler.Run(ctx, job) },
		)
	}
	took := time.Since(started)
	log = log.With("ms", took.Milliseconds())
	ended := func(outcome string) {
		if w.Ended != nil {
			w.Ended(job, outcome, took)
		}
	}
	var permanent permanentError
	_, away := errors.AsType[awayError](cause)
	switch {
	case cause == nil:
		log.InfoContext(ctx, "job done")
		ended(OutcomeDone)
		return w.finish(ctx, job, "done", nil)
	case errors.Is(cause, errLeaseLost):
		log.WarnContext(ctx, "job was taken over")
		ended(OutcomeLost)
		return nil
	case ctx.Err() != nil:
		return w.giveBack(context.WithoutCancel(ctx), job)
	case away && time.Since(job.asked) <= waitsAtMost:
		log.WarnContext(ctx, "job waits for something that is away", standard.LogError, cause)
		ended(OutcomeRetry)
		return w.wait(
			ctx,
			job,
			cause,
			w.awayFor(job),
		)
	case job.Attempt < last && !errors.As(cause, &permanent):
		log.WarnContext(ctx, "job failed, it runs again later", standard.LogError, cause)
		ended(OutcomeRetry)
		return w.retry(ctx, job, cause)
	}
	log.ErrorContext(ctx, "job failed", standard.LogError, cause)
	ended(OutcomeFailed)
	if handler.Failed != nil {
		if err := w.leased(ctx, []Job{job}, handler, func(ctx context.Context) error {
			return handler.Failed(ctx, job, cause)
		}); err != nil {
			log.ErrorContext(
				ctx,
				"cannot tell that a job failed, trying again later",
				standard.LogError,
				err,
			)
			// Past its last attempt, so the next claim only calls Failed.
			job.Attempt = max(job.Attempt, last)
			return w.retry(ctx, job, cause)
		}
	}
	return w.finish(ctx, job, "failed", cause)
}

// problemOf is what a span says about an attempt. The error itself is in the log.
func problemOf(cause error) string {
	switch {
	case cause == nil:
		return ""
	case errors.Is(cause, errLeaseLost):
		return "another worker has it"
	}
	if _, away := errors.AsType[awayError](cause); away {
		return "something is away"
	}
	return "failed"
}

// awayFor is the pause of a job that waits for something that is away.
func (w *Worker) awayFor(job Job) time.Duration {
	return min(
		max(time.Since(job.asked)/10, orDefault(w.RetryPause, 5*time.Second)),
		time.Minute,
	)
}

// reachable is why the job cannot run now, nil if it can or has waited long enough.
func (w *Worker) reachable(ctx context.Context, job Job) error {
	if w.Ready == nil {
		return nil
	}
	err := w.absent(ctx, job.Tenant)
	if errors.Is(err, ErrTenantClosed) || errors.Is(err, ErrTenantGone) ||
		time.Since(job.asked) <= waitsAtMost {
		return err
	}
	return nil
}

// absent asks Ready, and remembers a bad answer for a while.
func (w *Worker) absent(ctx context.Context, tenant uuid.UUID) error {
	w.mu.Lock()
	known := w.away[tenant]
	w.mu.Unlock()
	asked := time.Now()
	if asked.Before(known.until) {
		return known.cause
	}
	ctx, cancel := context.WithTimeout(ctx, readyLimit)
	defer cancel()
	err := w.Ready(ctx, tenant)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil {
		delete(w.away, tenant)
		return nil
	}
	if w.away == nil {
		w.away = map[uuid.UUID]absence{}
	}
	// Another slot may have asked at the same time, and that is one answer.
	if now := w.away[tenant]; now.until.After(asked) {
		return err
	}
	pause := min(max(2*known.pause, firstPause), awayPause)
	w.away[tenant] = absence{cause: err, pause: pause, until: time.Now().Add(pause)}
	slog.WarnContext(ctx, "the jobs of a tenant cannot run now",
		standard.LogTenantID, tenant, standard.LogError, err)
	return err
}

// postpone puts a job back whose tenant is not ready: the attempt does not count.
func (w *Worker) postpone(ctx context.Context, job Job, cause error) error {
	w.mu.Lock()
	pause := max(time.Until(w.away[job.Tenant].until), 100*time.Millisecond)
	w.mu.Unlock()
	if errors.Is(cause, ErrTenantClosed) {
		// It can stay closed for weeks, with many jobs.
		pause = min(max(time.Since(job.asked)/10, awayPause), closedPause)
	}
	return w.wait(ctx, job, cause, pause)
}

// wait puts a job back, and the attempt does not count.
func (w *Worker) wait(ctx context.Context, job Job, cause error, pause time.Duration) error {
	return ignoreLost(w.update(
		ctx,
		job,
		setWaiting,
		errorText(cause),
		pause.Seconds(),
	))
}

// leased runs fn for jobs of one tenant and keeps their lease meanwhile.
func (w *Worker) leased(
	ctx context.Context, jobs []Job, handler Handler, fn func(context.Context) error,
) (err error) {
	ctx, cancelTimeout := context.WithTimeout(
		tenantctx.With(ctx, jobs[0].Tenant),
		orDefault(handler.Timeout, 5*time.Minute),
	)
	defer cancelTimeout()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go w.renew(ctx, jobs, cancel)
	// One bad input must not stop the process.
	defer func() {
		if cause := recover(); cause != nil {
			slog.ErrorContext(
				ctx,
				"a job panicked",
				"job",
				jobs[0].ID,
				"kind",
				jobs[0].Kind,
				"jobs",
				len(jobs),
				"panic",
				cause,
				"stack",
				string(debug.Stack()),
			)
			err = fmt.Errorf("panic: %v", cause)
		}
	}()
	err = fn(ctx)
	if errors.Is(context.Cause(ctx), errLeaseLost) {
		return errLeaseLost
	}
	return err
}

func (w *Worker) renew(ctx context.Context, jobs []Job, cancel context.CancelCauseFunc) {
	lease := orDefault(w.Lease, time.Minute)
	for sleep(ctx, lease/3) {
		if err := w.extend(ctx, jobs); errors.Is(err, errLeaseLost) {
			cancel(errLeaseLost)
			return
		}
	}
}

// extend keeps jobs for another lease.
func (w *Worker) extend(ctx context.Context, jobs []Job) error {
	return w.updateAll(
		ctx,
		jobs,
		`available_at = now() + $3 * interval '1 second'`,
		orDefault(w.Lease, time.Minute).Seconds(),
	)
}

const readySQL = `status IN ('queued', 'running') AND available_at <= now() AND kind = ANY($1)`

// claimSQL takes the job that waits longest from the tenant whose last start is the longest ago. It steps
// from tenant to tenant in queue_jobs_open_idx, so it costs by the tenants that wait and not by the jobs.
// A plain DISTINCT and join reads all waiting jobs for each claim, and all of them for each of them while
// the statistics are from before a peak: with 2,000 jobs that took 0.3 s.
const claimSQL = `
	WITH RECURSIVE waiting AS (
		(SELECT tenant_id, available_at FROM meta_queue_jobs WHERE ` + readySQL + `
			ORDER BY tenant_id, available_at LIMIT 1)
		UNION ALL
		SELECT next.* FROM waiting CROSS JOIN LATERAL (
			SELECT tenant_id, available_at FROM meta_queue_jobs
			WHERE ` + readySQL + ` AND tenant_id > waiting.tenant_id
			ORDER BY tenant_id, available_at LIMIT 1
		) next
	), turns AS MATERIALIZED (
		SELECT tenant_id FROM waiting ORDER BY (
			SELECT max(started_at) FROM meta_queue_jobs past WHERE past.tenant_id = waiting.tenant_id
		) NULLS FIRST, available_at, tenant_id
	)
	UPDATE meta_queue_jobs SET status = 'running', attempts = attempts + 1, lease_token = $2,
		started_at = clock_timestamp(), available_at = now() + $3 * interval '1 second'
	WHERE id = (
		SELECT job.id FROM turns CROSS JOIN LATERAL (
			SELECT id FROM meta_queue_jobs WHERE ` + readySQL + ` AND tenant_id = turns.tenant_id
			ORDER BY available_at, created_at, id LIMIT 1 FOR UPDATE SKIP LOCKED
		) job LIMIT 1
	)
	RETURNING id, tenant_id, kind, payload, attempts, lease_token, created_at,
		coalesce(request_id, ''), coalesce(traceparent, ''), about`

// claim takes the next job, nil when none is ready. Tenants take turns: the one whose last job started
// longest ago comes first, so many jobs of one do not hold up another.
func (w *Worker) claim(ctx context.Context) (*Job, error) {
	kinds := make([]string, 0, len(w.Handlers))
	for kind := range w.Handlers {
		kinds = append(kinds, kind)
	}
	rows, err := w.Pool.Query(ctx, claimSQL,
		kinds, uuid.New(), orDefault(w.Lease, time.Minute).Seconds())
	if err != nil {
		return nil, err
	}
	job, err := pgx.CollectExactlyOneRow(rows, scanJob)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// claimMoreSQL takes jobs like one that this worker has, with the same lease. Only those that never ran: after a failure
// a job runs alone.
const claimMoreSQL = `
	WITH more AS MATERIALIZED (
		SELECT id FROM meta_queue_jobs
		WHERE status = 'queued' AND available_at <= now() AND kind = $1 AND tenant_id = $2 AND attempts = 0
		ORDER BY available_at, created_at, id LIMIT $5 FOR UPDATE SKIP LOCKED
	)
	UPDATE meta_queue_jobs AS job SET status = 'running', attempts = 1, lease_token = $3,
		started_at = clock_timestamp(), available_at = now() + $4 * interval '1 second'
	FROM more WHERE job.id = more.id
	RETURNING job.id, job.tenant_id, job.kind, job.payload, job.attempts, job.lease_token, job.created_at,
		coalesce(job.request_id, ''), coalesce(job.traceparent, ''), job.about`

func (w *Worker) claimMore(ctx context.Context, like Job, most int) ([]Job, error) {
	if most <= 0 {
		return nil, nil
	}
	rows, err := w.Pool.Query(ctx, claimMoreSQL,
		like.Kind, like.Tenant, like.lease, orDefault(w.Lease, time.Minute).Seconds(), most)
	if err != nil {
		return nil, err
	}
	more, err := pgx.CollectRows(rows, scanJob)
	slices.SortFunc(more, func(a, b Job) int { return a.asked.Compare(b.asked) })
	return more, err
}

func scanJob(row pgx.CollectableRow) (Job, error) {
	var j Job
	err := row.Scan(&j.ID, &j.Tenant, &j.Kind, &j.Payload, &j.Attempt, &j.lease, &j.asked,
		&j.requestID, &j.traceparent, &j.about)
	return j, err
}

const (
	setFinished = `status = $3, last_error = $4, lease_token = NULL, finished_at = now()`
	// setWaiting puts a job back, and the attempt does not count.
	setWaiting = `status = 'queued', last_error = $3, lease_token = NULL, attempts = attempts - 1,
		available_at = now() + $4 * interval '1 second'`
)

func (w *Worker) finish(ctx context.Context, job Job, status string, cause error) error {
	return ignoreLost(w.update(
		ctx,
		job,
		setFinished,
		status,
		errorText(cause),
	))
}

func (w *Worker) retry(ctx context.Context, job Job, cause error) error {
	pause := time.Duration(job.Attempt) * orDefault(w.RetryPause, 5*time.Second)
	return ignoreLost(w.update(
		ctx,
		job,
		`status = 'queued', last_error = $3, lease_token = NULL, attempts = $4,
			available_at = now() + $5 * interval '1 second'`,
		errorText(cause),
		job.Attempt,
		pause.Seconds(),
	))
}

// giveBack is for a worker that stops: the attempt does not count.
func (w *Worker) giveBack(ctx context.Context, jobs ...Job) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return ignoreLost(w.updateAll(
		ctx,
		jobs,
		`status = 'queued', lease_token = NULL, attempts = attempts - 1, available_at = now()`,
	))
}

// update changes a job that is still this worker's.
func (w *Worker) update(ctx context.Context, job Job, set string, args ...any) error {
	return w.updateAll(ctx, []Job{job}, set, args...)
}

// updateAll changes those jobs of one claim that are still this worker's. It is errLeaseLost when some are not.
func (w *Worker) updateAll(ctx context.Context, jobs []Job, set string, args ...any) error {
	ids := make([]uuid.UUID, 0, len(jobs))
	for _, job := range jobs {
		ids = append(ids, job.ID)
	}
	tag, err := w.Pool.Exec(
		ctx,
		`UPDATE meta_queue_jobs SET `+set+` WHERE id = ANY($1) AND lease_token = $2`,
		append([]any{ids, jobs[0].lease}, args...)...,
	)
	if err == nil && tag.RowsAffected() < int64(len(jobs)) {
		return errLeaseLost
	}
	return err
}

func ignoreLost(err error) error {
	if errors.Is(err, errLeaseLost) {
		return nil
	}
	return err
}

func errorText(err error) *string {
	if err == nil {
		return nil
	}
	text := err.Error()
	return &text
}
