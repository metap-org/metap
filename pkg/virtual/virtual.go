// Package virtual serves entities whose records live in a store metap does not own (MongoDB,
// ClickHouse, a read model). The entity is declared in code like any other, so metadata, the
// portal and the OpenAPI document see it; what differs is that a Repository, not a Postgres table,
// answers it, and that access is a light role or resource check at the front instead of the
// record- and field-level policy engine (roadmap 127 in ../metap-docs).
//
// A Repository never receives a bare tenant: every call carries a scope.Scope, so a store that
// forgets to filter by it cannot be written by accident.
package virtual

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/query"
)

// Capabilities says what a store can do. A query that asks for more is a 400 unsupported_query,
// never a quietly different answer.
type Capabilities struct {
	Search    bool
	Aggregate bool
	Total     bool
	Offset    bool
	Cursor    bool
}

// Record is one stored record. Version and the timestamps are the store's, zero when it has none.
type Record struct {
	ID        uuid.UUID
	Data      map[string]any
	Version   int32
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Query is a list request already checked against the entity's list view: every filter is one the
// view allows, Sort is a sortable field (or the view's default), Limit is within the view's cap.
type Query struct {
	Scope     scope.Scope
	Filters   [][2]string
	Sort      *string
	Limit     int64
	Cursor    *string
	Offset    int64
	Search    *string
	WithTotal bool
}

// Page is one page of a Find. Total is set only when the query asked for it.
type Page struct {
	Records    []Record
	NextCursor *string
	Total      *int64
}

// AggQuery is an aggregate request. Input is the parsed shape the Postgres planner takes; Spec is
// the wire form it came from, for a store that forwards the request as it was made. Both have
// passed the adapter's checks (the metrics parse, every filter is one a list view allows).
type AggQuery struct {
	Scope scope.Scope
	Spec  query.AggregateSpec
	Input query.AggregateInput
}

// ErrNotFound: no such record in this scope. The adapter answers 404 record_not_found.
var ErrNotFound = errors.New("virtual: record not found")

// ErrVersionConflict: the record changed since the caller read it. The adapter answers 409.
var ErrVersionConflict = errors.New("virtual: version conflict")

// Repository is what a store implements. Every method honours Scope: a record outside it does not
// exist as far as the caller can tell. FindOne returns ErrNotFound for one it will not show.
type Repository interface {
	Capabilities() Capabilities
	Find(ctx context.Context, q Query) (Page, error)
	FindOne(ctx context.Context, s scope.Scope, id uuid.UUID) (Record, error)
	// Aggregate returns one JSON object per group. A store without the capability is never asked.
	Aggregate(ctx context.Context, q AggQuery) ([]json.RawMessage, error)
}

// Writer is the optional write side of a store. A Repository that does not implement it makes the
// entity read-only (405 read_only). Every method honours Scope, Update and Delete included: a
// record outside it cannot be changed or removed. A store maps its own conflicts to
// ErrNotFound, ErrVersionConflict, or a *crud.ServiceError (a duplicate key is a 409
// unique_violation with FieldErrors).
type Writer interface {
	// Insert stores rec, whose ID, Version (1), timestamps and scope fields the adapter has set.
	Insert(ctx context.Context, s scope.Scope, rec Record) (Record, error)
	// Update applies patch (only the fields the caller sent) when the record's version is
	// expectedVersion, and returns the record after.
	Update(
		ctx context.Context,
		s scope.Scope,
		id uuid.UUID,
		expectedVersion int32,
		patch map[string]any,
	) (Record, error)
	// Delete removes the record when its version is expectedVersion, and returns it as it was.
	Delete(ctx context.Context, s scope.Scope, id uuid.UUID, expectedVersion int32) (Record, error)
}
