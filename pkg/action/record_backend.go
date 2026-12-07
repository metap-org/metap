// RecordBackend is the seam that lets a route, an action handler or any
// other generic caller be written once against "however this entity's records actually get read
// and written," without hardcoding whether that means an in-process CrudService call or a
// remote call to another, separately-deployed microservice.
package action

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

type Backend interface {
	List(
		ctx context.Context,
		entity string,
		input query.ListInput,
		rc *permission.RequestContext,
	) (ListResult, error)
	Get(
		ctx context.Context,
		entity string,
		id uuid.UUID,
		rc *permission.RequestContext,
	) (GetResult, error)
	GetMany(
		ctx context.Context,
		entity string,
		ids []uuid.UUID,
		rc *permission.RequestContext,
	) ([]GetManyResult, error)
	Create(
		ctx context.Context,
		entity string,
		data Object,
		rc *permission.RequestContext,
		reason *string,
	) (Record, error)
	Update(
		ctx context.Context,
		entity string,
		id uuid.UUID,
		expectedVersion int32,
		data Object,
		rc *permission.RequestContext,
		reason *string,
	) (Record, error)
	Transition(
		ctx context.Context,
		entity string,
		id uuid.UUID,
		action string,
		expectedVersion int32,
		data Object,
		rc *permission.RequestContext,
		reason *string,
	) (Record, error)
	Delete(
		ctx context.Context,
		entity string,
		id uuid.UUID,
		expectedVersion int32,
		rc *permission.RequestContext,
		reason *string,
	) (Record, error)
	// Aggregate is the GROUP BY/COUNT/SUM counterpart to List — see CrudService.Aggregate's own
	// doc comment for the permission/masking rules this must preserve regardless of which
	// backend actually runs it (in-process CrudService, or a remote service through pkg/recordclient).
	Aggregate(
		ctx context.Context,
		entity string,
		spec query.AggregateSpec,
		rc *permission.RequestContext,
	) ([]json.RawMessage, error)
}

// Ensure CrudService satisfies RecordBackend — a thin, logic-free delegation, since every other
// method already matches the interface's shape exactly.
var _ Backend = (*Service)(nil)

// Aggregate is RecordBackend's shape (taking the raw wire-shape AggregateSpec, since an entity
// isn't known at compile time to any caller reaching this through the interface) — it parses
// spec and delegates to AggregateWithInput, the CrudService-specific method taking the already-
// parsed AggregateInput that List/Get/etc.'s own callers use directly. A malformed spec (bad
// metric/bucket string) surfaces as a 400 *ServiceError — matching every
// other method's own input-parsing convention.
func (s *Service) Aggregate(
	ctx context.Context,
	entityName string,
	spec query.AggregateSpec,
	rc *permission.RequestContext,
) ([]json.RawMessage, error) {
	input, err := spec.IntoInput()
	if err != nil {
		return nil, NewError(http.StatusBadRequest, errcode.InvalidAggregate, err.Error())
	}
	return s.AggregateWithInput(ctx, entityName, input, rc)
}
