// Package workflow is metadata-driven workflow: initial-status resolution, transition lookup,
// guard/validator evaluation, the workflow_events audit write, and outbox emits. No struct holding
// state — a plain function module is the faithful equivalent.
package workflow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
)

// DBTX is satisfied by *pgxpool.Pool and pgx.Tx.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type JSONObject = map[string]json.RawMessage

// GetInitialStatus: if the entity has no workflow, there's no initial status. If the caller
// already supplied a value for the state field, that wins (an explicit status in data isn't
// overwritten). Otherwise falls back to workflow.InitialState.
func GetInitialStatus(entity metadata.EntityDefinition, data JSONObject) (string, bool) {
	if entity.Workflow == nil {
		return "", false
	}
	if raw, ok := data[entity.Workflow.StateField]; ok {
		var explicit string
		if err := json.Unmarshal(raw, &explicit); err == nil {
			return explicit, true
		}
	}
	return entity.Workflow.InitialState, true
}

func FindTransition(
	entity metadata.EntityDefinition,
	action, fromState string,
) *metadata.WorkflowTransition {
	if entity.Workflow == nil {
		return nil
	}
	for i := range entity.Workflow.Transitions {
		t := &entity.Workflow.Transitions[i]
		if t.Action == action && t.From == fromState {
			return t
		}
	}
	return nil
}

func jsonObjectToRaw(data JSONObject) json.RawMessage {
	b, _ := json.Marshal(data)
	return b
}

// RunGuard: nil error if the guard passes or there is none. The guard itself is a
// PolicyCondition, not a function.
func RunGuard(
	transition *metadata.WorkflowTransition,
	data JSONObject,
	context *permission.RequestContext,
) error {
	if transition.Guard == nil {
		return nil
	}
	return conditionError(
		permission.EvaluateCondition(*transition.Guard, jsonObjectToRaw(data), context),
		transition.GuardMessage,
		"guard failed",
	)
}

// RunValidator is the other half of the "condition vs. validator" split — same PolicyCondition
// type and evaluator as RunGuard, but meant to be called against nextData (the record's data
// *after* the caller's transition payload has been merged in and field-validated, *before*
// ApplySetFields runs), not the pre-transition existing.data RunGuard checks. Lets a transition
// require its payload to actually contain something — something RunGuard alone can never
// express, since it only ever sees data from before the caller's submission.
func RunValidator(
	transition *metadata.WorkflowTransition,
	nextData JSONObject,
	context *permission.RequestContext,
) error {
	if transition.Validator == nil {
		return nil
	}
	return conditionError(
		permission.EvaluateCondition(*transition.Validator, jsonObjectToRaw(nextData), context),
		transition.ValidatorMessage,
		"validator failed",
	)
}

// ConditionError is a failed guard or validator. Error() is the text to show: the transition's
// GuardMessage/ValidatorMessage, else the failing condition's own Message, else the evaluator's
// technical reason (Explain turns that last case into a sentence with the field's label).
type ConditionError struct {
	Message string
	// Declared: Message came from the definition, not the evaluator.
	Declared bool
	// MessageKey is the translation key of a declared condition message (empty otherwise).
	MessageKey string
	// Failure is the leaf check that failed, when there is one.
	Failure *permission.ConditionFailure
}

func (e *ConditionError) Error() string { return e.Message }

func conditionError(result permission.ConditionResult, transitionMessage, fallback string) error {
	if result.IsPassed() {
		return nil
	}
	e := &ConditionError{}
	if f, ok := result.Failure(); ok {
		e.Failure = &f
	}
	switch {
	case transitionMessage != "":
		e.Message, e.Declared = transitionMessage, true
	case e.Failure != nil && e.Failure.Message != "":
		e.Message, e.Declared, e.MessageKey = e.Failure.Message, true, e.Failure.MessageKey
	default:
		reason, ok := result.Reason()
		if !ok || reason == "" {
			reason = fallback
		}
		e.Message = reason
	}
	return e
}

// workflowContextKey is the reserved subject key guards and validators read
// `$workflow.actors.<action>` from (permission.WorkflowAttributePrefix without the dot).
const workflowContextKey = "$workflow"

// UsesWorkflowContext reports whether any guard or validator of entity reads `$workflow.` —
// only then is the workflow_events lookup worth doing on a read or a transition.
func UsesWorkflowContext(entity metadata.EntityDefinition) bool {
	if entity.Workflow == nil {
		return false
	}
	for _, t := range entity.Workflow.Transitions {
		if conditionUsesPrefix(t.Guard, permission.WorkflowAttributePrefix) ||
			conditionUsesPrefix(t.Validator, permission.WorkflowAttributePrefix) {
			return true
		}
	}
	return false
}

func conditionUsesPrefix(c *permission.PolicyCondition, prefix string) bool {
	if c == nil {
		return false
	}
	for _, attribute := range ConditionAttributes(*c) {
		if len(attribute) >= len(prefix) && attribute[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

// ConditionAttributes lists every leaf attribute of c, depth-first.
func ConditionAttributes(c permission.PolicyCondition) []string {
	var out []string
	var walk func(permission.PolicyCondition)
	walk = func(c permission.PolicyCondition) {
		switch {
		case c.All != nil:
			for _, inner := range c.All {
				walk(inner)
			}
		case c.Any != nil:
			for _, inner := range c.Any {
				walk(inner)
			}
		default:
			out = append(out, c.Attribute)
		}
	}
	walk(c)
	return out
}

// WithWorkflowContext returns a copy of data with `$workflow` set to {"actors": actors}, for a
// guard or validator to evaluate against. The copy is never written back: `$workflow` exists
// only while a condition is evaluated.
func WithWorkflowContext(data JSONObject, actors map[string]string) JSONObject {
	// No capacity hint: CodeQL flags a computed allocation size (len+1) as a possible overflow,
	// same as the note in crud/transition.go; an un-sized map just grows.
	out := make(JSONObject)
	for k, v := range data {
		out[k] = v
	}
	if actors == nil {
		actors = map[string]string{}
	}
	b, _ := json.Marshal(map[string]any{"actors": actors})
	out[workflowContextKey] = b
	return out
}

// LastActors returns, per record, the user who most recently performed each action on it
// (action -> user ID), from the append-only meta_workflow_events ledger. Events without an actor
// (system transitions) are skipped. Records with no events are absent from the map.
func LastActors(
	ctx context.Context,
	db DBTX,
	tenantID uuid.UUID,
	entity string,
	recordIDs []uuid.UUID,
) (map[uuid.UUID]map[string]string, error) {
	out := map[uuid.UUID]map[string]string{}
	if len(recordIDs) == 0 {
		return out, nil
	}
	rows, err := db.Query(ctx,
		`SELECT DISTINCT ON (record_id, action) record_id, action, actor
		 FROM meta_workflow_events
		 WHERE entity = $1 AND record_id = ANY($2) AND actor IS NOT NULL
		 ORDER BY record_id, action, created_at DESC, id DESC`,
		entity, recordIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var recordID, actor uuid.UUID
		var action string
		if err := rows.Scan(&recordID, &action, &actor); err != nil {
			return nil, err
		}
		if out[recordID] == nil {
			out[recordID] = map[string]string{}
		}
		out[recordID][action] = actor.String()
	}
	return out, rows.Err()
}

// ApplySetFields is the declarative post-function: writes transition.SetFields into data in
// place, each value resolved via permission.ResolveValue (a literal, or fromContext — e.g.
// assignee pulled from the caller's own userId). Called after RunValidator passes and before the
// record is written, so these system-computed values are never themselves subject to a
// validator meant for user-submitted payload fields. A no-op when the transition declares no
// SetFields.
func ApplySetFields(
	transition *metadata.WorkflowTransition,
	data JSONObject,
	context *permission.RequestContext,
) {
	for fieldName, value := range transition.SetFields {
		data[fieldName] = permission.ResolveValue(value, context)
	}
}

func parseContextIDs(context *permission.RequestContext) (uuid.UUID, *uuid.UUID, error) {
	tenantID, err := uuid.Parse(context.TenantID)
	if err != nil {
		return uuid.UUID{}, nil, err
	}
	var actor *uuid.UUID
	if context.UserID != "" {
		a, err := uuid.Parse(context.UserID)
		if err != nil {
			return uuid.UUID{}, nil, err
		}
		actor = &a
	}
	return tenantID, actor, nil
}

// Step is a transition that happened: the action and the states it went between.
type Step struct {
	Action string
	From   string
	To     string
}

// RecordEvent is an append-only audit log — same "never mutate the past" contract as
// workflow_events' role everywhere else in this project.
func RecordEvent(
	ctx context.Context,
	db DBTX,
	entity metadata.EntityDefinition,
	recordID uuid.UUID,
	step Step,
	rc *permission.RequestContext,
) error {
	action, fromState, toState := step.Action, step.From, step.To
	_, actor, err := parseContextIDs(rc)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx,
		`INSERT INTO meta_workflow_events (entity, record_id, action, from_state, to_state, actor)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		entity.Name, recordID, action, fromState, toState, actor)
	return err
}

// WorkflowEvent is one row of workflow_events — the read side of RecordEvent's append-only audit
// log. Generic across every entity/app (a plain data row, no business meaning attached).
type WorkflowEvent struct {
	ID        uuid.UUID  `json:"id"`
	Entity    string     `json:"entity"`
	RecordID  uuid.UUID  `json:"record_id"`
	Action    string     `json:"action"`
	FromState string     `json:"from_state"`
	ToState   string     `json:"to_state"`
	Actor     *uuid.UUID `json:"actor,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// ListEvents returns the chronological transition history for one record — tenant-scoped like
// every other read here.
func ListEvents(
	ctx context.Context,
	db DBTX,
	tenantID uuid.UUID,
	entity string,
	recordID uuid.UUID,
) ([]WorkflowEvent, error) {
	rows, err := db.Query(ctx,
		`SELECT id, entity, record_id, action, from_state, to_state, actor, created_at
		 FROM meta_workflow_events WHERE entity = $1 AND record_id = $2
		 ORDER BY created_at ASC`,
		entity, recordID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// make(..., 0), not var events []WorkflowEvent — a nil Go slice marshals to JSON null, not [].
	events := make([]WorkflowEvent, 0)
	for rows.Next() {
		var e WorkflowEvent
		if err := rows.Scan(
			&e.ID,
			&e.Entity,
			&e.RecordID,
			&e.Action,
			&e.FromState,
			&e.ToState,
			&e.Actor,
			&e.CreatedAt,
		); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func EmitTransitioned(
	ctx context.Context,
	db DBTX,
	entity metadata.EntityDefinition,
	tenantID uuid.UUID,
	recordID uuid.UUID,
	step Step,
	actor *uuid.UUID,
) error {
	action, fromState, toState := step.Action, step.From, step.To
	return events.EmitTransitioned(ctx, db, entity.Name, events.Transitioned{
		TenantID: tenantID,
		RecordID: recordID,
		Action:   action,
		From:     fromState,
		To:       toState,
		Actor:    actor,
	})
}

// EmitCreated: tenantId in the payload — needed for metap-cron's on_record_event trigger to scope
// its cron_jobs lookup by tenant; without it a record-event consumer would have no tenant-safe way
// to know which tenant's jobs to match.
func EmitCreated(
	ctx context.Context,
	db events.Tx,
	entity metadata.EntityDefinition,
	tenantID, recordID uuid.UUID,
	data JSONObject,
) error {
	return events.EmitRecord(ctx, db, entity.Name, events.RecordCreated,
		events.RecordEvent{
			TenantID: tenantID,
			RecordID: recordID,
			Data:     data,
		})
}

func EmitDeleted(
	ctx context.Context,
	db DBTX,
	entity metadata.EntityDefinition,
	tenantID, recordID uuid.UUID,
) error {
	return events.EmitRecord(ctx, db, entity.Name, events.RecordDeleted,
		events.RecordEvent{
			TenantID: tenantID,
			RecordID: recordID,
		})
}

func EmitUpdated(
	ctx context.Context,
	db events.Tx,
	entity metadata.EntityDefinition,
	tenantID, recordID uuid.UUID,
	data JSONObject,
	version int32,
) error {
	return events.EmitRecord(ctx, db, entity.Name, events.RecordUpdated,
		events.RecordEvent{
			TenantID:      tenantID,
			RecordID:      recordID,
			Data:          data,
			RecordVersion: &version,
		})
}
