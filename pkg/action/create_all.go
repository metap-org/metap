package action

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/metap-org/metap/pkg/audit"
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

var _ Creator = (*Service)(nil)

// CreateAll creates records, which may be of several entities, in their order: all of them, or none. Each is checked as
// Create checks it, and gets its events and its history.
//
// It is for work that writes several records that belong together, such as an order with its lines. Everything goes to
// Postgres in one trip, where Create needs up to four for each record. So it returns no records: the caller knows
// their ids and what is in them, and columns that Postgres fills are not read back.
//
// A field error does not say which record it is about, as Create for each would not either.
func (s *Service) CreateAll(
	ctx context.Context,
	records []New,
	rc *permission.RequestContext,
	reason *string,
) error {
	if len(records) == 0 {
		return nil
	}
	userID, err := parseUserID(rc)
	if err != nil {
		return err
	}
	all := &pgx.Batch{}
	calls := make([]call, 0, len(records))
	// writes has the entity of each statement, whose constraints an error of it names.
	var writes []*metadata.EntityDefinition
	var tenantID uuid.UUID
	var members []uuid.UUID
	for _, r := range records {
		if r.ID == uuid.Nil {
			return fmt.Errorf("action: a new record of %s has no id", r.Entity)
		}
		c, p, err := s.checkCreate(ctx, r, rc)
		if err != nil {
			return err
		}
		tenantID = c.tenantID
		calls = append(calls, c)
		all.Queue(
			buildInsertWithIDSQL(c.entity),
			p.code,
			p.status,
			userID,
			userID,
			json.RawMessage(p.dataJSON),
			r.ID,
		)
		members = append(members, s.contextMembers(c.entity.Name, p.data)...)
		if err := s.queueFollowUps(ctx, all, c, r.ID, p, userID, reason); err != nil {
			return err
		}
		for len(writes) < all.Len() {
			writes = append(writes, &calls[len(calls)-1].entity)
		}
	}

	tx, err := s.router.Begin(ctx, tenantID)
	if err != nil {
		if r, ok := RouterUnavailable(err); ok {
			return r
		}
		return err
	}
	if err := sendAll(ctx, tx, all, writes); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		return err
	}
	outbox.NoteWritten(tx)
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	slices.SortFunc(members, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	s.forgetContext(ctx, tenantID, slices.Compact(members))
	return nil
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

// queueFollowUps adds the events and the audit entry of a new record.
func (s *Service) queueFollowUps(
	ctx context.Context,
	all *pgx.Batch,
	c call,
	id uuid.UUID,
	p created,
	userID *uuid.UUID,
	reason *string,
) error {
	if err := workflow.EmitCreated(
		ctx,
		queued{Batch: all},
		c.entity,
		c.tenantID,
		id,
		p.data,
	); err != nil {
		return err
	}
	version := int32(1)
	entry, ok := s.auditEntryFor(c.entity, p.data, audit.Entry{
		TenantID:     c.tenantID,
		Entity:       c.entity.Name,
		RecordID:     id,
		Action:       audit.ActionCreate,
		ActorUserID:  userID,
		Reason:       reason,
		Diff:         audit.DiffJSONObjects(audit.JsonObject{}, audit.JsonObject(p.data)),
		VersionAfter: &version,
		OccurredAt:   time.Now().UTC(),
	})
	if !ok {
		return nil
	}
	return audit.Enqueue(ctx, queued{Batch: all}, entry)
}

// sendAll runs the statements in one trip. An error is read as Create reads it.
func sendAll(
	ctx context.Context,
	tx pgx.Tx,
	all *pgx.Batch,
	writes []*metadata.EntityDefinition,
) error {
	results := tx.SendBatch(ctx, all)
	for _, entity := range writes {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			if r, ok := uniqueViolation(*entity, err); ok {
				return r
			}
			if r, ok := foreignKeyViolation(*entity, err); ok {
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
