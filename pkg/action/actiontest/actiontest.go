// Package actiontest runs an action without a database, a broker or an HTTP server, and reports
// what it did: the answer, the records it wrote, the events it queued and the audit entries it
// recorded. An action's rules are plain functions and are tested as such; this is for the thin
// part that decides what to read, write, audit and emit.
package actiontest

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/metap-org/metap/pkg/kit/errcode"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/messaging/events"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

// Sink keeps in memory what an action emitted and audited. Set EmitErr to make Emit fail, to see
// how an action behaves when the outbox does.
type Sink struct {
	mu      sync.Mutex
	Events  []events.Event
	Entries []audit.Entry
	EmitErr error
	// Err, when set, fails every unit of work before it runs, as a database that is down would.
	Err error
	// Records, when set, is rolled back with the unit: a failed one leaves its records and its
	// Writes as they were. Needed by code that writes in order to try something and then undoes it.
	Records *Records
}

// Atomic runs work once and keeps the events and audit entries it wrote only if it succeeds, the
// way the database sink commits or rolls back. Record writes are undone too when Records is set.
func (s *Sink) Atomic(
	ctx context.Context,
	_ uuid.UUID,
	work func(ctx context.Context, w action.Writer) error,
) error {
	if s.Err != nil {
		return s.Err
	}
	w := &memWriter{emitErr: s.EmitErr}
	undo := func() { /* nothing to restore without records */ }
	if s.Records != nil {
		undo = s.Records.savepoint()
	}
	if err := work(ctx, w); err != nil {
		undo()
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Events = append(s.Events, w.events...)
	s.Entries = append(s.Entries, w.entries...)
	return nil
}

// AtomicShared is Atomic for a unit on the shared database; in memory the two are the same.
func (s *Sink) AtomicShared(
	ctx context.Context,
	work func(ctx context.Context, w action.Writer) error,
) error {
	return s.Atomic(ctx, uuid.Nil, work)
}

type memWriter struct {
	emitErr error
	events  []events.Event
	entries []audit.Entry
}

func (w *memWriter) Events(evs []events.Event) error {
	if w.emitErr != nil && len(evs) > 0 {
		return w.emitErr
	}
	w.events = append(w.events, evs...)
	return nil
}

func (w *memWriter) Audit(entries []audit.Entry) error {
	w.entries = append(w.entries, entries...)
	return nil
}

// Write is one record write an action made.
type Write struct {
	Op     string // "create", "update", "transition", "delete"
	Entity string
	ID     uuid.UUID
	Action string // the workflow action, for a transition
	Data   action.Object
}

// Records is an in-memory action.Backend: reads serve what is stored, and a write changes it, so a
// service that reads back what it wrote sees it. It applies no permissions, validation or workflow:
// those are metap's own and have their own tests. Aggregate is not implemented.
type Records struct {
	action.Backend
	mu     sync.Mutex
	Stored map[uuid.UUID]action.Record
	// Listed, when set for an entity, is what List returns, filters ignored.
	Listed map[string][]action.Record
	Writes []Write
	// WriteErr, when set, is returned by every write.
	WriteErr error
	// FailWrite and FailRead, when set, may fail one write, or one read of an entity ("get", "list").
	FailWrite func(Write) error
	FailRead  func(op, entity string) error
	order     []uuid.UUID
}

func (r *Records) readErr(op, entity string) error {
	if r.FailRead == nil {
		return nil
	}
	return r.FailRead(op, entity)
}

func (r *Records) Get(
	_ context.Context,
	entity string,
	id uuid.UUID,
	_ *permission.RequestContext,
) (action.GetResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.readErr("get", entity); err != nil {
		return action.GetResult{}, err
	}
	rec, ok := r.Stored[id]
	if !ok || rec.Entity != entity {
		return action.GetResult{}, action.NotFound("")
	}
	return action.GetResult{Record: rec}, nil
}

func (r *Records) GetMany(
	ctx context.Context,
	entity string,
	ids []uuid.UUID,
	rc *permission.RequestContext,
) ([]action.GetManyResult, error) {
	var out []action.GetManyResult
	for _, id := range ids {
		res, err := r.Get(ctx, entity, id, rc)
		if se, ok := action.AsError(err); ok && se.Status == 404 {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, action.GetManyResult{
			ID:           id,
			Record:       res.Record,
			Capabilities: res.Capabilities,
		})
	}
	return out, nil
}

// List serves the stored records of entity in the order they were put, filtered by equality, with
// Sort (one field, "-" for descending), Offset, Limit and WithTotal (no cursor or search).
func (r *Records) List(
	_ context.Context,
	entity string,
	in query.ListInput,
	_ *permission.RequestContext,
) (action.ListResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.readErr("list", entity); err != nil {
		return action.ListResult{}, err
	}
	if listed, ok := r.Listed[entity]; ok {
		return action.ListResult{Data: append([]action.Record(nil), listed...)}, nil
	}
	var all []action.Record
	for _, id := range r.order {
		if rec, ok := r.Stored[id]; ok && rec.Entity == entity && matches(rec, in.Filters) {
			all = append(all, rec)
		}
	}
	if in.Sort != nil {
		order(all, *in.Sort)
	}
	var res action.ListResult
	if in.WithTotal {
		total := int64(len(all))
		res.Page.Total = &total
	}
	res.Data = all[min(int(in.Offset), len(all)):]
	if in.Limit > 0 && len(res.Data) > int(in.Limit) {
		res.Data = res.Data[:in.Limit]
	}
	return res, nil
}

// order sorts by one field: numbers as numbers, everything else by its JSON text.
func order(records []action.Record, expr string) {
	field, descending := strings.CutPrefix(expr, "-")
	slices.SortStableFunc(records, func(a, b action.Record) int {
		x, y := a.Data[field], b.Data[field]
		var m, n float64
		c := strings.Compare(string(x), string(y))
		if json.Unmarshal(x, &m) == nil && json.Unmarshal(y, &n) == nil {
			c = cmp.Compare(m, n)
		}
		if descending {
			return -c
		}
		return c
	})
}

func matches(rec action.Record, filters [][2]string) bool {
	for _, f := range filters {
		var text string
		raw := rec.Data[f[0]]
		if f[0] == "id" {
			text = rec.ID.String()
		} else if err := json.Unmarshal(raw, &text); err != nil {
			text = string(raw)
		}
		if text != f[1] {
			return false
		}
	}
	return true
}

func (r *Records) write(w Write, version int32) (action.Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.WriteErr != nil {
		return action.Record{}, r.WriteErr
	}
	if r.FailWrite != nil {
		if err := r.FailWrite(w); err != nil {
			return action.Record{}, err
		}
	}
	old, stored := r.Stored[w.ID]
	if stored && w.Op != "create" && version != old.Version {
		return action.Record{}, action.Conflict(errcode.VersionConflict, "The record has changed.")
	}
	r.Writes = append(r.Writes, w)
	rec := action.Record{
		ID:      w.ID,
		Entity:  w.Entity,
		Data:    action.Object{},
		Version: old.Version + 1,
	}
	maps.Copy(rec.Data, old.Data)
	maps.Copy(rec.Data, w.Data)
	if rec.CreatedAt = old.CreatedAt; !stored {
		rec.CreatedAt = time.Now()
	}
	if w.Op == "delete" {
		delete(r.Stored, w.ID)
		return rec, nil
	}
	r.put(rec)
	return rec, nil
}

// savepoint returns what puts the records back as they are now. A write replaces a record rather
// than changing it, so copying the index is enough.
func (r *Records) savepoint() func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, order, writes := maps.Clone(r.Stored), slices.Clone(r.order), len(r.Writes)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.Stored, r.order, r.Writes = stored, order, r.Writes[:writes]
	}
}

func (r *Records) put(rec action.Record) {
	if r.Stored == nil {
		r.Stored = map[uuid.UUID]action.Record{}
	}
	if _, ok := r.Stored[rec.ID]; !ok {
		r.order = append(r.order, rec.ID)
	}
	r.Stored[rec.ID] = rec
}

func (r *Records) Create(
	_ context.Context,
	entity string,
	data action.Object,
	_ *permission.RequestContext,
	_ *string,
) (action.Record, error) {
	return r.write(Write{
		Op:     "create",
		Entity: entity,
		ID:     uuid.New(),
		Data:   data,
	}, 0)
}

// CreateAll implements action.Creator.
func (r *Records) CreateAll(
	ctx context.Context,
	records []action.New,
	rc *permission.RequestContext,
	reason *string,
) error {
	return r.ChangeAll(ctx, records, nil, rc, reason)
}

// ChangeAll implements action.Changer.
func (r *Records) ChangeAll(
	_ context.Context,
	made []action.New,
	changed []action.Change,
	_ *permission.RequestContext,
	_ *string,
) error {
	undo := r.savepoint()
	for _, n := range made {
		if _, err := r.write(Write{
			Op:     "create",
			Entity: n.Entity,
			ID:     n.ID,
			Data:   n.Data,
		}, 0); err != nil {
			undo()
			return err
		}
	}
	for _, c := range changed {
		if _, err := r.write(Write{
			Op:     "update",
			Entity: c.Entity,
			ID:     c.ID,
			Data:   c.Data,
		}, c.Version); err != nil {
			undo()
			return err
		}
	}
	return nil
}

func (r *Records) Update(
	_ context.Context,
	entity string,
	id uuid.UUID,
	version int32,
	data action.Object,
	_ *permission.RequestContext,
	_ *string,
) (action.Record, error) {
	return r.write(Write{
		Op:     "update",
		Entity: entity,
		ID:     id,
		Data:   data,
	}, version)
}

func (r *Records) Transition(
	_ context.Context,
	entity string,
	id uuid.UUID,
	move action.Move,
	data action.Object,
	_ *permission.RequestContext,
	_ *string,
) (action.Record, error) {
	act, version := move.Action, move.ExpectedVersion
	return r.write(Write{
		Op:     "transition",
		Entity: entity,
		ID:     id,
		Action: act,
		Data:   data,
	}, version)
}

func (r *Records) Delete(
	_ context.Context,
	entity string,
	id uuid.UUID,
	version int32,
	_ *permission.RequestContext,
	_ *string,
) (action.Record, error) {
	return r.write(Write{
		Op:     "delete",
		Entity: entity,
		ID:     id,
	}, version)
}

// Store puts a record where reads will find it.
func (r *Records) Store(entity string, id uuid.UUID, data map[string]any) {
	obj := action.Object{}
	for k, v := range data {
		b, _ := json.Marshal(v)
		obj[k] = b
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.put(action.Record{
		ID:        id,
		Entity:    entity,
		Data:      obj,
		Version:   1,
		CreatedAt: time.Now(),
	})
}

// Locker runs the work at once. Keys says what was locked; Err fails the lock.
type Locker struct {
	mu   sync.Mutex
	Keys []string
	Err  error
}

func (l *Locker) WithKeyLock(
	ctx context.Context,
	_ uuid.UUID,
	key string,
	fn func(context.Context) error,
) error {
	if l.Err != nil {
		return l.Err
	}
	l.mu.Lock()
	l.Keys = append(l.Keys, key)
	l.mu.Unlock()
	return fn(ctx)
}

// Caller is a request context for a member of a fresh tenant holding roles.
func Caller(roles ...string) *permission.RequestContext {
	return &permission.RequestContext{
		TenantID: uuid.NewString(),
		UserID:   uuid.NewString(),
		Roles:    roles,
		HasRoles: true,
	}
}

// Call builds the invocation of an action: id is the record for an action on one record (uuid.Nil
// otherwise) and input the JSON object the client sent.
func Call(
	entity, name string,
	id uuid.UUID,
	input map[string]any,
	rc *permission.RequestContext,
) action.Call {
	obj := action.Object{}
	for k, v := range input {
		b, _ := json.Marshal(v)
		obj[k] = b
	}
	return action.Call{
		Entity: entity,
		Name:   name,
		ID:     id,
		Input:  obj,
		RC:     rc,
	}
}

// Result is what running an action did.
type Result struct {
	Out     action.Object
	Err     error
	Sink    *Sink
	Records *Records
}

// Run runs x for call with in-memory records and sink. Seed the records first with seed (nil for
// none): seed(r) calls r.Store for each record the action should find.
func Run(x action.Action, call action.Call, seed func(*Records)) Result {
	records, sink := &Records{}, &Sink{}
	if seed != nil {
		seed(records)
	}
	return RunWith(x, call, records, sink)
}

// RunWith is Run with the records and sink the test built itself, to set WriteErr or EmitErr.
func RunWith(x action.Action, call action.Call, records *Records, sink *Sink) Result {
	out, err := x.Run(context.Background(), action.Deps{
		Records: records,
		Sink:    sink,
	}, call)
	return Result{
		Out:     out,
		Err:     err,
		Sink:    sink,
		Records: records,
	}
}
