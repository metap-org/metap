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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/kit/httpx"
	"github.com/metap-org/metap/pkg/kit/logs"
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
	// asked is when somebody asked for it.
	asked time.Time
	// requestID and traceparent are those of the request that asked for it, empty without one.
	requestID, traceparent string
	// about is the record that the job was asked for with, if any.
	about *uuid.UUID
}

// Age is how long ago the job came into the queue, or could first start if it was asked for later. Attempts before do not
// make it younger.
func (j Job) Age() time.Duration { return time.Since(j.asked) }

// around is ctx for the work on the job. Its lines in the log and the calls it makes have the ids of the request that asked for
// it, or without one the id of the job as that of the request.
func (j Job) around(ctx context.Context) context.Context {
	ctx = httpx.WithRequestIDs(ctx, httpx.RequestIDs{RequestID: cmp.Or(j.requestID, j.ID.String())})
	if trace, ok := httpx.ParseTraceContext(j.traceparent); ok {
		ctx = httpx.WithTraceContext(ctx, trace)
	}
	about := ""
	if j.about != nil {
		about = j.about.String()
	}
	return logs.With(
		ctx,
		slog.String("about", about),
		slog.String("job", j.ID.String()),
		slog.String("kind", j.Kind),
		slog.String(standard.LogTenantID, j.Tenant.String()),
	)
}

// span is the name of the job in a trace.
func (j Job) span() string { return "job " + j.Kind }

func (j Job) fields() []slog.Attr {
	return []slog.Attr{
		slog.String("job", j.ID.String()),
		slog.String(standard.LogTenantID, j.Tenant.String()),
		slog.Int(standard.LogAttempt, j.Attempt),
		slog.Int64("waited_ms", time.Since(j.asked).Milliseconds()),
	}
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
	// NotBefore is nil for a job that may start at once.
	NotBefore *time.Time `json:"notBefore,omitempty"`
	// RequestID and Traceparent are those of the request that asks.
	RequestID   string `json:"requestId,omitempty"`
	Traceparent string `json:"traceparent,omitempty"`
}

// FromContext is for events.Emit, which knows the request.
func (r request) FromContext(ctx context.Context) any {
	if ids, ok := httpx.CurrentRequestIDs(ctx); ok {
		r.RequestID = ids.RequestID
	}
	if trace, ok := httpx.CurrentTrace(ctx); ok {
		r.Traceparent = trace.ToTraceparentHeader()
	}
	return r
}

// EventAt is Event for a job that starts at the given time or soon after it, such as cleaning up what
// nobody has used by then. It cannot be taken back, so the job has to look whether it is still needed.
func EventAt(
	tenant uuid.UUID,
	kind string,
	about uuid.UUID,
	payload any,
	at time.Time,
) (events.Event, error) {
	event, err := Event(tenant, kind, about, payload)
	if err != nil {
		return event, err
	}
	asked, _ := event.Payload.(request)
	asked.NotBefore = &at
	event.Payload = asked
	return event, nil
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
	outbox.Rounds(ctx, pools, poll, func(limited context.Context, from *pgxpool.Pool) bool {
		n, err := Move(limited, from, to, batch)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(limited, "taking jobs from an outbox", standard.LogError, err)
		}
		if ctx.Err() == nil {
			outbox.Looked(from, n, err)
		}
		return n >= batch
	})
}

// Move takes up to batch jobs from the outbox behind from to the queue in to, and reports how many it
// took. The two may be the same database. A crash in between moves a job twice, which changes nothing: it
// keeps its id.
func Move(ctx context.Context, from, to *pgxpool.Pool, batch int) (int, error) {
	rows, err := from.Query(
		ctx,
		`SELECT id, payload, aggregate_id FROM meta_outbox_events WHERE published_at IS NULL AND topic = $1 ORDER BY created_at, id LIMIT $2`,
		outbox.JobTopic,
		batch,
	)
	if err != nil {
		return 0, err
	}
	type pending struct {
		ID      uuid.UUID
		Payload json.RawMessage
		About   *uuid.UUID
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pending])
	if err != nil {
		return 0, err
	}
	var ids, tenants []uuid.UUID
	var about []*uuid.UUID
	var kinds, payloads, requests, traces []string
	var starts []*time.Time
	for _, p := range found {
		var r request
		err := json.Unmarshal(p.Payload, &r)
		if err != nil || r.Tenant == uuid.Nil || r.Kind == "" {
			slog.ErrorContext(
				ctx,
				"dropping a job that cannot be read",
				"outbox_id",
				p.ID,
				standard.LogError,
				err,
			)
			if _, err := from.Exec(
				ctx,
				`UPDATE meta_outbox_events SET published_at = now(), last_error = $2 WHERE id = $1`,
				p.ID,
				"not a job",
			); err != nil {
				return 0, err
			}
			continue
		}
		ids, tenants = append(ids, p.ID), append(tenants, r.Tenant)
		kinds, payloads = append(kinds, r.Kind), append(payloads, string(r.Payload))
		starts, about = append(starts, r.NotBefore), append(about, p.About)
		requests, traces = append(requests, r.RequestID), append(traces, r.Traceparent)
	}
	if len(ids) == 0 {
		return len(found), nil
	}
	if _, err := to.Exec(
		ctx,
		// The age of a job counts from the time that it could start.
		`INSERT INTO meta_queue_jobs (id, tenant_id, kind, payload, created_at, available_at, request_id, traceparent, about)
		SELECT id, tenant, kind, payload::jsonb, greatest(now(), start), greatest(now(), start),
			nullif(request, ''), nullif(trace, ''), about
		FROM unnest($1::uuid[], $2::uuid[], $3::text[], $4::text[], $5::timestamptz[], $6::text[], $7::text[],
			$8::uuid[])
			WITH ORDINALITY AS asked (id, tenant, kind, payload, start, request, trace, about, position)
		ORDER BY position
		ON CONFLICT (id) DO NOTHING`,
		ids,
		tenants,
		kinds,
		payloads,
		starts,
		requests,
		traces,
		about,
	); err != nil {
		return 0, err
	}
	// If this fails they are moved again, which changes nothing.
	return len(found), outbox.MarkDone(ctx, from, ids)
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
