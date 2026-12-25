package virtual

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/permission"
)

// Journal records a write that already reached the store: an audit entry and the platform's
// <entity>.record.<action> event. The store and Postgres cannot share a transaction, so this runs
// after the store write and a failure is logged, never undone (roadmap 127 §6, mode A).
type Journal interface {
	Record(ctx context.Context, w Written) error
}

// Written describes one write for the Journal.
type Written struct {
	Tenant  uuid.UUID
	Entity  string
	Actor   *uuid.UUID
	Reason  *string
	Action  audit.AuditAction
	Event   events.RecordAction
	Before  map[string]any // nil on create
	After   map[string]any // nil on delete
	Record  Record
	Version int32
}

// TxBeginner opens a Postgres transaction for a tenant; *tenancy.Router satisfies it.
type TxBeginner = action.TxBeginner

// PgJournal writes audit entries and events to the tenant's outbox in one separate transaction.
type PgJournal struct{ Tx TxBeginner }

func (j PgJournal) Record(ctx context.Context, w Written) error {
	tx, err := j.Tx.Begin(ctx, w.Tenant)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, after := toObject(w.Before), toObject(w.After)
	version := w.Version
	if err := audit.Enqueue(ctx, tx, audit.Entry{
		TenantID:     w.Tenant,
		Entity:       w.Entity,
		RecordID:     w.Record.ID,
		Action:       w.Action,
		ActorUserID:  w.Actor,
		Reason:       w.Reason,
		Diff:         audit.DiffJSONObjects(before, after),
		VersionAfter: &version,
		OccurredAt:   time.Now().UTC(),
	}); err != nil {
		return err
	}
	data := after
	if data == nil {
		data = before
	}
	if err := events.EmitRecord(ctx, tx, w.Entity, w.Event, events.RecordEvent{
		TenantID:      w.Tenant,
		RecordID:      w.Record.ID,
		Data:          data,
		RecordVersion: &version,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func toObject(m map[string]any) action.Object {
	if m == nil {
		return nil
	}
	out := make(action.Object, len(m))
	for k, v := range m {
		if raw, err := json.Marshal(v); err == nil {
			out[k] = raw
		}
	}
	return out
}

func fromObject(o action.Object) map[string]any {
	out := make(map[string]any, len(o))
	for k, raw := range o {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			out[k] = v
		}
	}
	return out
}

func (b *Backend) writer(e *Entity) (Writer, error) {
	w, ok := e.Repo.(Writer)
	if !ok {
		return nil, action.NewError(
			http.StatusMethodNotAllowed,
			errcode.ReadOnly,
			e.Def.Name+" is read-only",
		)
	}
	return w, nil
}

// prepare finds the entity, its writer and the caller's scope for action, in that order, so a
// read-only entity answers 405 to everyone and a caller without the right answers 403.
func (b *Backend) prepare(
	ctx context.Context,
	name string,
	rc *permission.RequestContext,
	verb permission.EntityAction,
) (*Entity, Writer, scope.Scope, error) {
	e, err := b.entity(name)
	if err != nil {
		return nil, nil, scope.Scope{}, err
	}
	w, err := b.writer(e)
	if err != nil {
		return nil, nil, scope.Scope{}, err
	}
	s, err := b.authorize(ctx, e, rc, verb)
	return e, w, s, err
}

// checkInScope refuses data that places a record outside the caller's scope: for each scope type
// the caller is limited on and the entity binds to a field, that field's value(s) must be allowed.
func checkInScope(e *Entity, s scope.Scope, data map[string]any, required bool) error {
	for _, b := range e.Def.Scopes {
		if _, limited := s.Limits()[b.Type]; !limited {
			continue
		}
		v, present := data[b.Field]
		if !present {
			if required {
				return forbidden()
			}
			continue
		}
		values := []any{v}
		if list, ok := v.([]any); b.Array && ok {
			values = list
		}
		allowed := func(one any) bool {
			str, ok := one.(string)
			return ok && s.Allows(b.Type, str)
		}
		if slices.ContainsFunc(values, func(one any) bool { return !allowed(one) }) {
			return forbidden()
		}
	}
	return nil
}

func validate(e *Entity, data map[string]any) (map[string]any, error) {
	checked, errs := action.ValidatePayload(e.Def, toObject(data))
	if len(errs) > 0 {
		return nil, action.BadRequest("").WithFields(errs)
	}
	return fromObject(checked), nil
}

// written is one write to be journalled and announced.
type written struct {
	verb          audit.AuditAction
	event         events.RecordAction
	before, after map[string]any
	record        Record
	reason        *string
}

func (b *Backend) log(
	ctx context.Context,
	rc *permission.RequestContext,
	e *Entity,
	w written,
) {
	verb, ev, before, after, rec, reason := w.verb, w.event, w.before, w.after, w.record, w.reason
	if b.journal == nil {
		return
	}
	tenant, err := b.perms.ScopedTenant(rc)
	if err != nil {
		return
	}
	var actor *uuid.UUID
	if id, err := uuid.Parse(rc.UserID); err == nil {
		actor = &id
	}
	err = b.journal.Record(ctx, Written{
		Tenant:  tenant,
		Entity:  e.Def.Name,
		Actor:   actor,
		Reason:  reason,
		Action:  verb,
		Event:   ev,
		Before:  before,
		After:   after,
		Record:  rec,
		Version: rec.Version,
	})
	if err != nil {
		// The store has already changed; undoing it is not possible, so say what was lost.
		slog.ErrorContext(
			ctx,
			"virtual entity write left no audit entry or event",
			"entity",
			e.Def.Name,
			"record",
			rec.ID,
			"error",
			err,
		)
	}
}

func (b *Backend) Create(
	ctx context.Context,
	name string,
	data action.Object,
	rc *permission.RequestContext,
	reason *string,
) (action.Record, error) {
	e, w, s, err := b.prepare(ctx, name, rc, permission.ActionCreate)
	if err != nil {
		return action.Record{}, err
	}
	fields, err := validate(e, fromObject(data))
	if err != nil {
		return action.Record{}, err
	}
	if err := checkInScope(e, s, fields, true); err != nil {
		return action.Record{}, err
	}
	now := time.Now().UTC()
	rec, err := w.Insert(ctx, s, Record{
		ID:        uuid.New(),
		Data:      fields,
		Version:   1,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		return action.Record{}, mapStoreError(err)
	}
	b.log(ctx, rc, e, written{
		verb:   audit.ActionCreate,
		event:  events.RecordCreated,
		after:  rec.Data,
		record: rec,
		reason: reason,
	})
	return toDto(e, rec), nil
}

func (b *Backend) Update(
	ctx context.Context,
	name string,
	id uuid.UUID,
	expected int32,
	data action.Object,
	rc *permission.RequestContext,
	reason *string,
) (action.Record, error) {
	e, w, s, err := b.prepare(ctx, name, rc, permission.ActionUpdate)
	if err != nil {
		return action.Record{}, err
	}
	before, err := e.Repo.FindOne(ctx, s, id)
	if err != nil {
		return action.Record{}, mapStoreError(err)
	}
	patch := fromObject(data)
	merged := map[string]any{}
	declared := map[string]bool{}
	for _, f := range e.Def.Fields {
		declared[f.Name] = true
	}
	for k, v := range before.Data {
		if declared[k] {
			merged[k] = v
		}
	}
	for k, v := range patch {
		merged[k] = v
	}
	if _, err := validate(e, merged); err != nil {
		return action.Record{}, err
	}
	// A record may not be moved out of the caller's scope, nor changed by someone it was never in.
	if err := checkInScope(e, s, patch, false); err != nil {
		return action.Record{}, err
	}
	rec, err := w.Update(ctx, s, id, expected, patch)
	if err != nil {
		return action.Record{}, mapStoreError(err)
	}
	b.log(ctx, rc, e, written{
		verb:   audit.ActionUpdate,
		event:  events.RecordUpdated,
		before: before.Data,
		after:  rec.Data,
		record: rec,
		reason: reason,
	})
	return toDto(e, rec), nil
}

func (b *Backend) Delete(
	ctx context.Context,
	name string,
	id uuid.UUID,
	expected int32,
	rc *permission.RequestContext,
	reason *string,
) (action.Record, error) {
	e, w, s, err := b.prepare(ctx, name, rc, permission.ActionDelete)
	if err != nil {
		return action.Record{}, err
	}
	rec, err := w.Delete(ctx, s, id, expected)
	if err != nil {
		return action.Record{}, mapStoreError(err)
	}
	b.log(ctx, rc, e, written{
		verb:   audit.ActionDelete,
		event:  events.RecordDeleted,
		before: rec.Data,
		record: rec,
		reason: reason,
	})
	return toDto(e, rec), nil
}

// Transition: a virtual entity has no workflow (Declare refuses one).
func (b *Backend) Transition(
	_ context.Context,
	name string,
	_ uuid.UUID,
	_ action.Move,
	_ action.Object,
	_ *permission.RequestContext,
	_ *string,
) (action.Record, error) {
	if _, err := b.entity(name); err != nil {
		return action.Record{}, err
	}
	return action.Record{}, action.NewError(
		http.StatusBadRequest,
		errcode.InvalidTransition,
		name+" has no workflow",
	)
}
