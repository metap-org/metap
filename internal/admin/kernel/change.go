package kernel

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/action"
	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
)

// CommitDespite wraps the error of a change that must still be committed: a wrong MFA code, whose
// attempt count has to survive the refusal or nothing would ever stop guessing. Change commits the
// work done so far (with no audit entry, as nothing changed) and returns Err.
type CommitDespite struct{ Err error }

func (c CommitDespite) Error() string { return c.Err.Error() }
func (c CommitDespite) Unwrap() error { return c.Err }

// Journal is where administrative changes are recorded, and what a slice calls to make one: the
// sink that joins the change's transaction, the audit store (for the no-sink fallback and for reading
// a record's trail) and the clock.
type Journal struct {
	// Sink, when set, makes the work and its audit entry one transaction.
	Sink action.Sink
	// Fallback records a change when there is no Sink; nil means a StoreAuditor over Audit.
	Fallback Auditor
	// Audit is the trail ListAudit reads and the Fallback writes to; nil records and reads nothing.
	Audit audit.Store
	// Clock is the time source; nil means time.Now (read it through Now).
	Clock func() time.Time
}

// Now is the clock (Clock, else time.Now).
func (j Journal) Now() time.Time {
	if j.Clock != nil {
		return j.Clock()
	}
	return time.Now()
}

func (j Journal) fallback() Auditor {
	if j.Fallback != nil {
		return j.Fallback
	}
	return StoreAuditor{
		Store: j.Audit,
		Now:   j.Clock,
	}
}

// Change runs one administrative change and records it. fn does the work (with the context it is given)
// and returns what to audit as a before/after pair per field.
//
// With a sink, the work and its audit entry are one transaction on the shared database: there is never
// a change without its entry or an entry for a change that was not made, whatever the tenant's
// strategy. Without one it is the older "change, then record best-effort" through the fallback. The
// entry is the one WriteAudit records, in the form the audit trail shows. Nothing inside fn may open
// the tenant's own database: it would take a second connection while the change holds the first.
func (j Journal) Change(
	ctx context.Context,
	c Caller,
	entity string,
	id uuid.UUID,
	act audit.AuditAction,
	fn func(ctx context.Context) (map[string][2]any, error),
) error {
	return j.run(ctx, c, entity, act, true, withID(id, fn))
}

// ChangeNew is Change for a change that creates the administered thing, so its id is known only once
// fn has run: fn returns it with what to audit.
func (j Journal) ChangeNew(
	ctx context.Context,
	c Caller,
	entity string,
	act audit.AuditAction,
	fn func(ctx context.Context) (uuid.UUID, map[string][2]any, error),
) error {
	return j.run(ctx, c, entity, act, true, fn)
}

// ChangeInTenant is Change for a change to the tenant's own data (its configuration, its roles): the
// work and the entry are one transaction on the tenant's database, where the work is, and the audit
// drain moves the entry from there into the one audit store. Work that opens a transaction through
// the tenant router joins it as a savepoint.
func (j Journal) ChangeInTenant(
	ctx context.Context,
	c Caller,
	entity string,
	id uuid.UUID,
	act audit.AuditAction,
	fn func(ctx context.Context) (map[string][2]any, error),
) error {
	return j.run(ctx, c, entity, act, false, withID(id, fn))
}

// ChangeInTenantNew is ChangeInTenant for a change that creates the thing it audits: fn returns its id.
func (j Journal) ChangeInTenantNew(
	ctx context.Context,
	c Caller,
	entity string,
	act audit.AuditAction,
	fn func(ctx context.Context) (uuid.UUID, map[string][2]any, error),
) error {
	return j.run(ctx, c, entity, act, false, fn)
}

func withID(
	id uuid.UUID,
	fn func(ctx context.Context) (map[string][2]any, error),
) func(ctx context.Context) (uuid.UUID, map[string][2]any, error) {
	return func(ctx context.Context) (uuid.UUID, map[string][2]any, error) {
		diff, err := fn(ctx)
		return id, diff, err
	}
}

func (j Journal) run(
	ctx context.Context,
	c Caller,
	entity string,
	act audit.AuditAction,
	shared bool,
	fn func(ctx context.Context) (uuid.UUID, map[string][2]any, error),
) error {
	sink, now := j.Sink, j.Now
	if sink == nil {
		id, diff, err := fn(ctx)
		if err != nil {
			return err
		}
		if diff != nil {
			j.fallback().Record(ctx, c, entity, id, act, diff)
		}
		return nil
	}
	newUnit := action.NewUnit
	if shared {
		newUnit = action.NewSharedUnit
	}
	unit, err := newUnit(sink, c.RC)
	if err != nil {
		return err
	}
	var refused error
	err = unit.Step(ctx, "change", func(ctx context.Context) error {
		id, diff, err := fn(ctx)
		if err != nil {
			var cd CommitDespite
			if errors.As(err, &cd) {
				refused = cd.Err
				return nil
			}
			return err
		}
		if diff != nil { // nil: the work made no change worth an entry
			unit.AuditPrepared(AuditEntryOf(c.Tenant, c.Self, entity, id, act, diff, now()))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := unit.Close(ctx); err != nil {
		return err
	}
	return refused
}

// ListAudit pages the audit trail of one record of entity in the caller's tenant, newest first.
func (j Journal) ListAudit(
	ctx context.Context,
	c Caller,
	entity string,
	id uuid.UUID,
	cursor string,
	limit32 int32,
) (*ListUserAuditResponse, error) {
	if j.Audit == nil {
		return &ListUserAuditResponse{}, nil
	}
	limit := int(limit32)
	if limit <= 0 || limit > audit.MaxPageSize {
		limit = 50
	}
	q := audit.Query{
		Entity:   entity,
		RecordID: id,
		Limit:    limit,
	}
	if cursor != "" {
		cur, ok := audit.DecodeCursor(cursor)
		if !ok {
			return nil, Err(http.StatusBadRequest, errcode.InvalidCursor, "Invalid cursor.")
		}
		q.After = &cur
	}
	rows, err := j.Audit.Query(ctx, c.Tenant, q)
	if err != nil {
		return nil, err
	}
	resp := &ListUserAuditResponse{}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		resp.NextCursor = audit.EncodeCursor(audit.Cursor{
			OccurredAt: last.OccurredAt,
			ID:         last.ID,
		})
	}
	for _, r := range rows {
		ev := &AuditEvent{
			Id:         r.ID.String(),
			Action:     r.Action,
			OccurredAt: FormatTime(&r.OccurredAt),
			Diff:       JSONOr(r.Diff, "{}"),
		}
		if r.ActorUserID != nil {
			ev.ActorUserId = r.ActorUserID.String()
		}
		resp.Events = append(resp.Events, ev)
	}
	return resp, nil
}
