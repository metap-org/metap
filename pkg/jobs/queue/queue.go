// Package queue runs long jobs outside the request that asked for them, such as rendering an image, with
// retries and over all tenants of a service.
//
// An action asks for a job with Unit.Emit(queue.Event(...)) in the Step that writes the records the job is
// about, so a rolled back change leaves no job. The job waits in the tenant's outbox until RunMove takes it
// to one table in the service's own database (meta_queue_jobs). A Worker therefore asks one database, not
// that of every tenant.
//
// A job can run more than once: its worker may stop after the work and before it says so. Handlers must
// give the same result when they do.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/messaging/outbox"
)

// Job is one piece of work.
type Job struct {
	ID      uuid.UUID
	Tenant  uuid.UUID
	Kind    string
	Payload json.RawMessage
	// Attempt counts from 1.
	Attempt int

	lease uuid.UUID
}

// Decode reads the payload into out.
func (j Job) Decode(out any) error {
	if err := json.Unmarshal(j.Payload, out); err != nil {
		return Permanent(fmt.Errorf("decoding the payload of a %s job: %w", j.Kind, err))
	}
	return nil
}

// request is a job as it travels through the outbox. The id of the row becomes the id of the job.
type request struct {
	Tenant  uuid.UUID       `json:"tenantId"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

// Event asks for a job of tenant, about the record with id about. payload is any JSON-marshalable value;
// keep it to ids, since the record may have changed when the job runs.
func Event(tenant uuid.UUID, kind string, about uuid.UUID, payload any) (events.Event, error) {
	if tenant == uuid.Nil || kind == "" || len(kind) > 120 {
		return events.Event{}, errors.New(
			"a job needs a tenant and a kind of at most 120 characters",
		)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return events.Event{}, fmt.Errorf("marshaling the payload of a %s job: %w", kind, err)
	}
	return events.Event{
		Topic:         outbox.JobTopic,
		AggregateType: kind,
		AggregateID:   about,
		Payload: request{
			Tenant:  tenant,
			Kind:    kind,
			Payload: raw,
		},
	}, nil
}

// RunMove takes jobs from the outbox of every database that pools lists to the queue in to, every poll,
// until ctx ends.
func RunMove(
	ctx context.Context,
	pools func(context.Context) ([]*pgxpool.Pool, error),
	to *pgxpool.Pool,
	poll time.Duration,
	batch int,
) {
	for {
		list, err := pools(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("listing the databases to take jobs from", standard.LogError, err)
		}
		busy := false
		for _, from := range list {
			n, err := Move(ctx, from, to, batch)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Error("taking jobs from an outbox", standard.LogError, err)
			}
			if n > 0 {
				outbox.Found(from)
			}
			busy = busy || n >= batch
		}
		if busy {
			continue
		}
		if !sleep(ctx, poll) {
			return
		}
	}
}

// Move takes up to batch jobs from the outbox behind from to the queue in to, and reports how many it
// took. The two may be the same database. A crash in between moves a job twice, which changes nothing: it
// keeps its id.
func Move(ctx context.Context, from, to *pgxpool.Pool, batch int) (int, error) {
	rows, err := from.Query(
		ctx,
		`SELECT id, payload FROM meta_outbox_events WHERE published_at IS NULL AND topic = $1 ORDER BY created_at, id LIMIT $2`,
		outbox.JobTopic,
		batch,
	)
	if err != nil {
		return 0, err
	}
	type pending struct {
		ID      uuid.UUID
		Payload json.RawMessage
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pending])
	if err != nil {
		return 0, err
	}
	for i, p := range found {
		var (
			r    request
			lost *string
		)
		if err := json.Unmarshal(
			p.Payload,
			&r,
		); err != nil || r.Tenant == uuid.Nil ||
			r.Kind == "" {
			slog.Error(
				"dropping a job that cannot be read",
				"outbox_id",
				p.ID,
				standard.LogError,
				err,
			)
			text := "not a job"
			lost = &text
		} else if _, err := to.Exec(
			ctx,
			`INSERT INTO meta_queue_jobs (id, tenant_id, kind, payload) VALUES ($1, $2, $3, $4) ON CONFLICT (id) DO NOTHING`,
			p.ID,
			r.Tenant,
			r.Kind,
			r.Payload,
		); err != nil {
			return i, err
		}
		if _, err := from.Exec(
			ctx,
			`UPDATE meta_outbox_events SET published_at = now(), last_error = $2 WHERE id = $1`,
			p.ID,
			lost,
		); err != nil {
			return i, err
		}
	}
	return len(found), nil
}

// HasPending reports whether the outbox behind db holds jobs for Move.
func HasPending(ctx context.Context, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
},
) (bool, error) {
	var pending bool
	err := db.QueryRow(
		ctx,
		`SELECT EXISTS (SELECT 1 FROM meta_outbox_events WHERE published_at IS NULL AND topic = $1)`,
		outbox.JobTopic,
	).Scan(&pending)
	return pending, err
}

// sleep reports whether ctx is still alive after pause.
func sleep(ctx context.Context, pause time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(pause):
		return true
	}
}
