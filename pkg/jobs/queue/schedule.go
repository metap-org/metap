package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron/v3"

	"github.com/metap-org/metap/pkg/kit/standard"
)

// Schedule gives each tenant a job at the times of Cron. All jobs of one time carry that time (Slot), whenever
// they run, so tenants agree on the period although a worker cannot do all of them at once.
//
// Something that has to change for everybody in the same second, such as the start of a sale, is no job: keep
// the time in the record, and compare it with the clock when the record is read.
type Schedule struct {
	// Kind is the kind of the jobs. It names the schedule too, so a kind has one schedule.
	Kind string
	// Cron has five fields: "30 2 * * *" is each day at 02:30.
	Cron string
	// TimeZone is an IANA name ("" = UTC). In a zone with summer time, a time that a day skips has no jobs on it.
	TimeZone string
	// Over spreads the starts evenly over so long (0 = all may start at once). A tenant has the same place in it
	// each time. With thousands of tenants, set it: their databases share servers, and each claim of a job
	// looks at every tenant that waits.
	Over time.Duration
}

// Slot is the payload of a job that a Schedule made.
type Slot struct {
	// At is the time of the schedule. Work up to At, not up to the clock and not since the slot before: when no process
	// ran for some slots only the last one is made up for, and a tenant whose job still waits gets no second one.
	At time.Time `json:"at"`
}

// schedulesLook is how often a process looks at the schedules when nothing is due.
const schedulesLook = time.Minute

func (s Schedule) times() (cron.Schedule, error) {
	if s.Kind == "" || len(s.Kind) > 120 {
		return nil, errors.New("a schedule needs a kind of at most 120 characters")
	}
	zone, err := time.LoadLocation(s.TimeZone)
	if err != nil {
		return nil, fmt.Errorf("the schedule of %s: %w", s.Kind, err)
	}
	// The five fields and nothing else: "@every" counts from the start of a process.
	fields := cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow
	parsed, err := cron.NewParser(fields).Parse(s.Cron)
	if err != nil {
		return nil, fmt.Errorf("the schedule of %s: %w", s.Kind, err)
	}
	if spec, ok := parsed.(*cron.SpecSchedule); ok {
		spec.Location = zone
	}
	if parsed.Next(time.Now()).IsZero() {
		return nil, fmt.Errorf("the schedule of %s: %q never comes", s.Kind, s.Cron)
	}
	return parsed, nil
}

// CheckSchedules reports a schedule that cannot work.
func CheckSchedules(schedules []Schedule) error {
	seen := map[string]bool{}
	for _, s := range schedules {
		if _, err := s.times(); err != nil {
			return err
		}
		if seen[s.Kind] {
			return fmt.Errorf("%s has two schedules", s.Kind)
		}
		seen[s.Kind] = true
	}
	return nil
}

// RunSchedules puts the jobs of the schedules into the queue in pool until ctx ends. tenants lists who gets one.
// Many processes can do it: each time is done once.
func RunSchedules(
	ctx context.Context,
	pool *pgxpool.Pool,
	schedules []Schedule,
	tenants func(context.Context) ([]uuid.UUID, error),
) {
	for ctx.Err() == nil {
		wake := time.Now().Add(schedulesLook)
		for _, s := range schedules {
			next, err := s.fire(ctx, pool, time.Now(), tenants)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(
					ctx,
					"making the jobs of a schedule",
					"kind",
					s.Kind,
					standard.LogError,
					err,
				)
			}
			if err == nil && next.Before(wake) {
				wake = next
			}
		}
		// The clock of the wait may be a little ahead of the one that is compared.
		sleep(ctx, max(time.Until(wake), 0)+50*time.Millisecond)
	}
}

// fire makes the jobs of the last time that has come by now, if nobody did, and says when the next one is. A new
// schedule starts with the next time.
func (s Schedule) fire(
	ctx context.Context,
	pool *pgxpool.Pool,
	now time.Time,
	tenants func(context.Context) ([]uuid.UUID, error),
) (time.Time, error) {
	times, err := s.times()
	if err != nil {
		return time.Time{}, err
	}
	var last time.Time
	err = pool.QueryRow(ctx, `SELECT last_at FROM meta_queue_schedules WHERE kind = $1`, s.Kind).
		Scan(&last)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = pool.Exec(
			ctx,
			`INSERT INTO meta_queue_schedules (kind, last_at) VALUES ($1, $2) ON CONFLICT (kind) DO NOTHING`,
			s.Kind,
			now,
		)
		return times.Next(now), err
	}
	if err != nil {
		return time.Time{}, err
	}
	due := time.Time{}
	next := times.Next(last)
	for ; !next.IsZero() && !next.After(now); next = times.Next(next) {
		due = next
	}
	if due.IsZero() {
		return next, nil
	}
	all, err := tenants(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("listing the tenants: %w", err)
	}
	return next, s.enqueue(ctx, pool, last, due, all)
}

// enqueue moves the schedule from last to due together with the jobs, so a time has all of them or none.
func (s Schedule) enqueue(
	ctx context.Context,
	pool *pgxpool.Pool,
	last, due time.Time,
	tenants []uuid.UUID,
) error {
	payload, err := json.Marshal(Slot{At: due.UTC()})
	if err != nil {
		return err
	}
	waits := make([]float64, len(tenants))
	for i, tenant := range tenants {
		waits[i] = s.Over.Seconds() * float64(crc32.ChecksumIEEE(tenant[:])) / math.MaxUint32
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Of several processes one changes the row. The others wait here, and then find another time in it.
		moved, err := tx.Exec(
			ctx,
			`UPDATE meta_queue_schedules SET last_at = $3 WHERE kind = $1 AND last_at = $2`,
			s.Kind,
			last,
			due,
		)
		if err != nil || moved.RowsAffected() == 0 {
			return err
		}
		made, err := tx.Exec(ctx, `
			INSERT INTO meta_queue_jobs (id, tenant_id, kind, payload, created_at, available_at)
			SELECT gen_random_uuid(), tenant, $1::varchar, $2, at, at
			FROM unnest($3::uuid[], $4::float8[]) AS due (tenant, wait), LATERAL (SELECT now() + wait * interval '1 second' AS at) AS start
			WHERE NOT EXISTS (SELECT 1 FROM meta_queue_jobs
				WHERE tenant_id = tenant AND kind = $1::varchar AND status IN ('queued', 'running'))`,
			s.Kind, payload, tenants, waits)
		if err != nil {
			return err
		}
		slog.InfoContext(
			ctx,
			"made the jobs of a schedule",
			"kind",
			s.Kind,
			"at",
			due,
			"tenants",
			len(tenants),
			"jobs",
			made.RowsAffected(),
		)
		return nil
	})
}
