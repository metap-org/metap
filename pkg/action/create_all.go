package action

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metap-org/metap/pkg/audit"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/messaging/outbox"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/workflow"
)

// New is a record for CreateAll.
type New struct {
	Entity string
	// ID is the id that the record gets, so that others of the same call can refer to it. NewID makes one.
	ID   uuid.UUID
	Data Object
}

// NewID is an id for a new record. It grows with the time, so records made one after another are next to each other in
// each index with it, and Postgres reads and writes far fewer pages than with random ones.
func NewID() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// Creator writes several new records at once. It is not a part of Backend: a type that wraps a Backend to check what is
// created would let these through unseen.
type Creator interface {
	CreateAll(
		ctx context.Context,
		records []New,
		rc *permission.RequestContext,
		reason *string,
	) error
}

// Change is one record for ChangeAll, with what Update takes.
type Change struct {
	Entity string
	ID     uuid.UUID
	// Version is the one that the caller has read.
	Version int32
	Data    Object
}

// Changer writes new records and changes others at once. Like Creator it is not a part of Backend.
type Changer interface {
	ChangeAll(
		ctx context.Context,
		made []New,
		changed []Change,
		rc *permission.RequestContext,
		reason *string,
	) error
}

var (
	_ Creator = (*Service)(nil)
	_ Changer = (*Service)(nil)
)

// CreateAll creates records, which may be of several entities, in their order: all of them, or none. Each is checked as
// Create checks it, and gets its events and its history.
//
// It is for work that writes several records that belong together, such as an order with its lines. Everything goes to
// Postgres in one trip, where Create needs up to four for each record. So it returns no records: the caller knows
// their ids and what is in them, and columns that Postgres fills are not read back. Records of one entity that follow
// each other are one statement, so many orders cost least as all the orders, and then all their lines.
//
// A field error does not say which record it is about, as Create for each would not either.
func (s *Service) CreateAll(
	ctx context.Context,
	records []New,
	rc *permission.RequestContext,
	reason *string,
) error {
	return s.ChangeAll(ctx, records, nil, rc, reason)
}

// ChangeAll is CreateAll, and then Update for each record in changed: all of it, or nothing. When one of them has
// another version than the caller read, the error is version_conflict. No record may be in changed twice.
func (s *Service) ChangeAll(
	ctx context.Context,
	made []New,
	changed []Change,
	rc *permission.RequestContext,
	reason *string,
) error {
	if len(made)+len(changed) == 0 {
		return nil
	}
	userID, err := parseUserID(rc)
	if err != nil {
		return err
	}
	w := &writes{userID: userID, reason: reason}
	if err := s.addNew(ctx, w, made, rc); err != nil {
		return err
	}
	if err := s.addChanges(ctx, w, changed, rc); err != nil {
		return err
	}

	tx, err := s.router.Begin(ctx, w.tenantID)
	if err != nil {
		if r, ok := RouterUnavailable(err); ok {
			return r
		}
		return err
	}
	if err := w.send(ctx, tx); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		return err
	}
	outbox.NoteWritten(tx)
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	slices.SortFunc(w.members, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	s.forgetContext(ctx, w.tenantID, slices.Compact(w.members))
	return nil
}

func (s *Service) addNew(
	ctx context.Context,
	w *writes,
	made []New,
	rc *permission.RequestContext,
) error {
	for _, r := range made {
		if r.ID == uuid.Nil {
			return fmt.Errorf("action: a new record of %s has no id", r.Entity)
		}
		c, p, err := s.checkCreate(ctx, r, rc)
		if err != nil {
			return err
		}
		w.tenantID = c.tenantID
		g := w.group(c.entity, false)
		g.add(r.ID, p.code, p.status, p.dataJSON)
		if err := workflow.EmitCreated(
			ctx,
			queued{&w.after},
			c.entity,
			c.tenantID,
			r.ID,
			p.data,
		); err != nil {
			return err
		}
		if err := s.follow(ctx, w, c, r.ID, audit.ActionCreate, nil, p.data, 1); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) addChanges(
	ctx context.Context,
	w *writes,
	changed []Change,
	rc *permission.RequestContext,
) error {
	ids := map[string][]uuid.UUID{}
	for _, r := range changed {
		if slices.Contains(ids[r.Entity], r.ID) {
			return fmt.Errorf("action: a record of %s is changed twice at once", r.Entity)
		}
		ids[r.Entity] = append(ids[r.Entity], r.ID)
	}
	calls, stored := map[string]call{}, map[uuid.UUID]*Record{}
	for _, r := range changed {
		if _, known := calls[r.Entity]; known {
			continue
		}
		c, err := s.resolve(ctx, rc, r.Entity)
		if err != nil {
			return err
		}
		if err := s.authorizeEntity(ctx, c, permission.ActionUpdate, ""); err != nil {
			return err
		}
		if err := s.loadAll(ctx, c, ids[r.Entity], stored); err != nil {
			return err
		}
		calls[r.Entity], w.tenantID = c, c.tenantID
	}
	for _, r := range changed {
		c, before := calls[r.Entity], stored[r.ID]
		if before == nil {
			return NotFound("")
		}
		snapshot, err := s.authorizeRecord(
			ctx,
			c,
			&current{record: before},
			permission.ActionUpdate,
			"",
		)
		if err != nil {
			return err
		}
		p, err := prepareUpdate(c.entity, snapshot, rc, before, r.Data)
		if err != nil {
			return err
		}
		g := w.group(c.entity, true)
		g.add(r.ID, p.code, plainStatusValue(c.entity, p.data), p.dataJSON)
		g.versions = append(g.versions, r.Version)
		version := r.Version + 1
		if err := workflow.EmitUpdated(
			ctx, queued{&w.after}, c.entity, c.tenantID, r.ID, p.data, version,
		); err != nil {
			return err
		}
		if err := s.follow(
			ctx,
			w,
			c,
			r.ID,
			audit.ActionUpdate,
			before.Data,
			p.data,
			version,
		); err != nil {
			return err
		}
	}
	return nil
}

// loadAll reads the records as they are stored.
func (s *Service) loadAll(
	ctx context.Context,
	c call,
	ids []uuid.UUID,
	into map[uuid.UUID]*Record,
) error {
	tx, err := s.view(ctx, c.tenantID)
	if err != nil {
		if r, ok := RouterUnavailable(err); ok {
			return r
		}
		return err
	}
	found, err := fetchExistingBatch(ctx, tx, ids, c.tenantID, c.entity)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		return err
	}
	for i := range found {
		into[found[i].ID] = &found[i]
	}
	return tx.Commit(ctx)
}

// checkCreate is what Create does before it writes.
func (s *Service) checkCreate(
	ctx context.Context,
	r New,
	rc *permission.RequestContext,
) (call, created, error) {
	c, err := s.resolve(ctx, rc, r.Entity)
	if err != nil {
		return call{}, created{}, err
	}
	if err := s.authorizeEntity(ctx, c, permission.ActionCreate, ""); err != nil {
		return call{}, created{}, err
	}
	snapshot, err := permission.SnapshotFor(ctx, s.permissions, c.rc, c.tenantID, c.entity.Name)
	if err != nil {
		return call{}, created{}, err
	}
	p, err := prepareCreate(c.entity, snapshot, rc, r.Data)
	return c, p, err
}

// follow adds the entry in the history, and notes whose context changes.
func (s *Service) follow(
	ctx context.Context,
	w *writes,
	c call,
	id uuid.UUID,
	did audit.AuditAction,
	before, after Object,
	version int32,
) error {
	w.members = append(w.members, s.contextMembers(c.entity.Name, before, after)...)
	entry, ok := s.auditEntryFor(c.entity, after, audit.Entry{
		TenantID:     c.tenantID,
		Entity:       c.entity.Name,
		RecordID:     id,
		Action:       did,
		ActorUserID:  w.userID,
		Reason:       w.reason,
		Diff:         audit.DiffJSONObjects(audit.JsonObject(before), audit.JsonObject(after)),
		VersionAfter: &version,
		OccurredAt:   time.Now().UTC(),
	})
	if !ok {
		return nil
	}
	return audit.Enqueue(ctx, queued{&w.after}, entry)
}

// writes is what ChangeAll sends to Postgres in one trip.
type writes struct {
	tenantID uuid.UUID
	userID   *uuid.UUID
	reason   *string
	groups   []*sameWrites
	// after has the events and the history.
	after   pgx.Batch
	members []uuid.UUID
}

// sameWrites are records of one entity that one statement writes.
type sameWrites struct {
	entity   metadata.EntityDefinition
	change   bool
	ids      []uuid.UUID
	codes    []*string
	statuses []*string
	data     []string
	// versions is empty for new records.
	versions []int32
}

func (g *sameWrites) add(id uuid.UUID, code, status *string, data []byte) {
	g.ids, g.codes = append(g.ids, id), append(g.codes, code)
	g.statuses, g.data = append(g.statuses, status), append(g.data, string(data))
}

// group is the last one if it takes this record too: the order of the entities stays.
func (w *writes) group(entity metadata.EntityDefinition, change bool) *sameWrites {
	if n := len(
		w.groups,
	); n > 0 && w.groups[n-1].entity.Name == entity.Name &&
		w.groups[n-1].change == change {
		return w.groups[n-1]
	}
	g := &sameWrites{entity: entity, change: change}
	w.groups = append(w.groups, g)
	return g
}

// send runs the statements in one trip. An error is read as Create and Update read it.
func (w *writes) send(ctx context.Context, tx pgx.Tx) error {
	all := &pgx.Batch{}
	for _, g := range w.groups {
		if g.change {
			all.Queue(
				buildUpdateManySQL(g.entity),
				g.ids,
				g.codes,
				g.statuses,
				g.data,
				w.userID,
				g.versions,
			)
			continue
		}
		all.Queue(buildInsertManySQL(g.entity), g.ids, g.codes, g.statuses, g.data, w.userID)
	}
	all.QueuedQueries = append(all.QueuedQueries, w.after.QueuedQueries...)
	results := tx.SendBatch(ctx, all)
	for _, g := range w.groups {
		tag, err := results.Exec()
		if err == nil && tag.RowsAffected() < int64(len(g.ids)) {
			err = NewError(http.StatusConflict, errcode.VersionConflict, "")
		}
		if err != nil {
			_ = results.Close()
			if r, ok := uniqueViolation(g.entity, err); ok {
				return r
			}
			if r, ok := foreignKeyViolation(g.entity, err); ok {
				return r
			}
			return err
		}
	}
	return results.Close()
}

// queued takes statements for later. It looks like a transaction to whoever only writes.
type queued struct{ *pgx.Batch }

func (q queued) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q.Queue(sql, args...)
	return pgconn.CommandTag{}, nil
}
