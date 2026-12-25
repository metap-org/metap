// Consumes every event on the shared exchange (routing key "#") and dispatches any cron_jobs row
// whose trigger matches — trigger_type "on_transition" for a <entity>.workflow.transitioned event,
// or "on_record_event" for a <entity>.record.{created,updated,deleted} event. A routing key that
// matches neither shape (e.g. cron.job.due, meant for RunExecutor's own queue) is acked silently —
// receiving it is expected under a catch-all subscription, not a data error worth a dead-letter.
package scheduler

import (
	"context"
	"log/slog"
	"time"

	"github.com/metap-org/metap/pkg/messaging/events"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/metap-org/metap/pkg/jobs/cron"
	"github.com/metap-org/metap/pkg/kit/standard"
	"github.com/metap-org/metap/pkg/messaging/eventbus"
)

const (
	TriggerQueue      = "cron.workflow-trigger"
	TriggerRoutingKey = events.All
)

// triggerRetryPolicy: a trigger-match attempt failing is (almost always) a transient DB error,
// not a permanent one — worth a few backed-off retries before giving up. 5s/30s/2m: enough
// spacing that a brief DB hiccup clears well within the first tier, capped low enough that a
// genuinely broken DB doesn't sit retrying for hours before landing in the dead-letter queue.
var triggerRetryDelays = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}

func triggerRetryPolicy() *eventbus.RetryPolicy {
	return &eventbus.RetryPolicy{Delays: triggerRetryDelays}
}

// RunTriggerListener runs the consume-dispatch loop until ctx is canceled — a thin wrapper
// around eventbus.RunResilientConsumer. This and RunExecutor each reconnect independently
// (separate EventBus connections) rather than sharing one, so one consumer reconnecting doesn't
// interrupt the other's in-flight stream.
func RunTriggerListener(
	ctx context.Context,
	connect func() (eventbus.EventBus, error),
	pool *pgxpool.Pool,
	config *ExecutorConfig,
) error {
	policy := triggerRetryPolicy()
	direct := newBackground(config)
	defer direct.wait()
	return eventbus.RunResilientConsumer(ctx, TriggerQueue, TriggerRoutingKey, policy, connect,
		func(ctx context.Context, event *eventbus.ConsumedEvent) {
			t := events.ParseTopic(event.RoutingKey)
			switch t.Kind {
			case events.KindTransitioned:
				p, err := events.Decode[events.Transitioned](event.Payload)
				if err != nil || p.TenantID == uuid.Nil || p.RecordID == uuid.Nil {
					rejectMalformed(ctx, event, "missing/invalid `tenantId`/`recordId`")
					return
				}
				if p.Action == "" {
					rejectMalformed(ctx, event, "missing/invalid `action`")
					return
				}
				dispatchTransition(
					ctx,
					listener{
						pool:   pool,
						direct: direct,
						policy: policy,
					},
					event,
					p.TenantID,
					t.Entity,
					p.Action,
					p.RecordID,
				)
			case events.KindRecord:
				p, err := events.Decode[events.Envelope](event.Payload)
				if err != nil || p.TenantID == uuid.Nil || p.RecordID == uuid.Nil {
					rejectMalformed(ctx, event, "missing/invalid `tenantId`/`recordId`")
					return
				}
				dispatchRecordEvent(
					ctx,
					listener{
						pool:   pool,
						direct: direct,
						policy: policy,
					},
					event,
					p.TenantID,
					t.Entity,
					string(t.Action),
					p.RecordID,
				)
			default:
				// Not a topic this listener cares about — acking is correct here, not a
				// fallback: under a catch-all subscription, receiving other topics is the
				// expected case.
				event.AckLogged()
			}
		})
}

// eventIDOf is the id the publisher gave the event (uuid.Nil when it gave none, or not a uuid), which
// is what lets a redelivery of it be told from a new event.
func eventIDOf(event *eventbus.ConsumedEvent) uuid.UUID {
	id, err := uuid.Parse(event.MessageID())
	if err != nil {
		return uuid.Nil
	}
	return id
}

func rejectMalformed(ctx context.Context, event *eventbus.ConsumedEvent, reason string) {
	slog.WarnContext(
		ctx,
		"malformed trigger-worthy payload, routed to dead-letter queue",
		standard.LogRoutingKey,
		event.RoutingKey,
		"reason",
		reason,
	)
	event.NackLogged(false)
}

// listener is what dispatching a triggered job needs.
type listener struct {
	pool   *pgxpool.Pool
	direct *background
	policy *eventbus.RetryPolicy
}

// source names the event that triggered, for the log.
type source struct {
	kind           string
	tenantID       uuid.UUID
	entity, detail string
}

func dispatchTransition(
	ctx context.Context,
	l listener,
	event *eventbus.ConsumedEvent,
	tenantID uuid.UUID,
	entity string,
	action string,
	recordID uuid.UUID,
) {
	pool, direct, policy := l.pool, l.direct, l.policy
	claim, err := cron.DispatchOnTransitionMatches(
		ctx,
		pool,
		tenantID,
		entity,
		action,
		recordID,
		eventIDOf(event),
	)
	finishDispatch(
		ctx,
		listener{
			pool:   pool,
			direct: direct,
			policy: policy,
		},
		event,
		claim,
		err,
		func() ([]cron.ResumedWorkflowRun, error) {
			return cron.DispatchOnWaitEventTransitionMatches(
				ctx,
				pool,
				tenantID,
				entity,
				action,
				recordID,
			)
		},
		source{
			kind:     "on_transition",
			tenantID: tenantID,
			entity:   entity,
			detail:   action,
		},
	)
}

func dispatchRecordEvent(
	ctx context.Context,
	l listener,
	event *eventbus.ConsumedEvent,
	tenantID uuid.UUID,
	entity string,
	recordEvent string,
	recordID uuid.UUID,
) {
	pool, direct, policy := l.pool, l.direct, l.policy
	claim, err := cron.DispatchOnRecordEventMatches(
		ctx,
		pool,
		tenantID,
		entity,
		recordEvent,
		recordID,
		eventIDOf(event),
	)
	finishDispatch(
		ctx,
		listener{
			pool:   pool,
			direct: direct,
			policy: policy,
		},
		event,
		claim,
		err,
		func() ([]cron.ResumedWorkflowRun, error) {
			return cron.DispatchOnWaitEventRecordMatches(
				ctx,
				pool,
				tenantID,
				entity,
				recordEvent,
				recordID,
			)
		},
		source{
			kind:     "on_record_event",
			tenantID: tenantID,
			entity:   entity,
			detail:   recordEvent,
		},
	)
}

// finishDispatch is the shared ack/nack + direct-dispatch/resume tail for both trigger kinds.
// fireErr's retry semantics are unchanged from before resume support existed: only a fire
// failure (nothing committed, since its own transaction rolled back) retries the whole event.
// Resuming wait_event-paused chains only happens after the fire is known to have succeeded, and
// deliberately never causes a retry of the whole event on its own — doing so would call
// DispatchOn*Matches a second time and double-fire the brand-new jobs already committed above. A
// resume-query failure is safe to simply drop instead: it's naturally idempotent (a chain it
// resumes leaves "waiting" inside the same transaction, so a later attempt won't match it
// again), so a resume failure here just means this specific event didn't get to resume a
// matching chain — the chain stays "waiting" and can still be resumed by any later matching event.
func finishDispatch(
	ctx context.Context,
	l listener,
	event *eventbus.ConsumedEvent,
	claim *cron.ClaimResult,
	fireErr error,
	resumeQuery func() ([]cron.ResumedWorkflowRun, error),
	from source,
) {
	pool, direct, policy := l.pool, l.direct, l.policy
	triggerKind, tenantID, entity, detail := from.kind, from.tenantID, from.entity, from.detail
	if fireErr != nil {
		slog.WarnContext(
			ctx,
			"failed to dispatch trigger matches, retrying with backoff",
			standard.LogTenantID,
			tenantID,
			"entity",
			entity,
			standard.LogTriggerKind,
			triggerKind,
			"detail",
			detail,
			standard.LogError,
			fireErr,
			"retry_count",
			event.RetryCount(),
		)
		event.RetryOrGiveUpLogged(ctx, policy)
		return
	}

	// Resume before starting this event's Direct jobs: a chain one of them pauses must wait for a
	// later event, not be woken by the one that started it.
	resumed, err := resumeQuery()
	if err != nil {
		slog.ErrorContext(
			ctx,
			"failed to resume wait_event chains for this event — any matching chain stays waiting",
			standard.LogTenantID,
			tenantID,
			"entity",
			entity,
			standard.LogTriggerKind,
			triggerKind,
			"detail",
			detail,
			standard.LogError,
			err,
		)
	} else {
		for i := range resumed {
			// The match already took the chain out of "waiting", so it runs here or not at all.
			if !direct.run(ctx, func() { ResumeSteps(ctx, pool, direct.config, &resumed[i]) }) {
				slog.ErrorContext(
					ctx,
					"shutting down before a resumed chain could start, it stays running",
					standard.LogRunID,
					resumed[i].CronJobRunID,
					standard.LogJobID,
					resumed[i].JobID,
				)
			}
		}
	}
	runDirectJobs(ctx, pool, direct, claim.DirectJobs)

	event.AckLogged()
}
