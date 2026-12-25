package action

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

// Permission is the same gate List uses: entity-level Read must be allowed, and the caller's
// record-level (ABAC) read policies are applied to the rows *before* they are aggregated.
func (s *Service) AggregateWithInput(
	ctx context.Context,
	entityName string,
	input query.AggregateInput,
	rc *permission.RequestContext,
) ([]json.RawMessage, error) {
	tenantID, err := s.permissions.ScopedTenant(rc)
	if err != nil {
		return nil, err
	}
	md, err := s.registryFor(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	entity, ok := md.GetEntity(entityName)
	if !ok {
		return nil, NewError(http.StatusNotFound, errcode.EntityNotFound, "")
	}

	decision, err := s.access.CanReadEntity(ctx, rc, entity.Name)
	if err != nil {
		return nil, err
	}
	if !decision.Allowed {
		return nil, forbidden(decision)
	}

	snapshot, err := permission.SnapshotFor(ctx, s.permissions, rc, tenantID, entity.Name)
	if err != nil {
		return nil, err
	}
	recordPolicies := snapshot.GetRecordPolicies(permission.ActionRead)

	var planOpts []query.PlanOption
	if access, ok := snapshot.PlanAccess(rc, entity.Name, permission.ActionRead); ok {
		planOpts = append(planOpts, query.WithAccessPlan(access))
	}
	planned, err := query.PlanAggregate(
		md,
		s.permissions,
		entity.Name,
		input,
		rc,
		recordPolicies,
		planOpts...)
	if err != nil {
		var invalidAggregate *query.InvalidAggregateError
		var unknownFilter *query.UnknownFilterError
		var crossRecord *query.CrossRecordConditionInListError
		var unsupportedContains *query.UnsupportedContainsConditionInListError
		switch {
		case errors.As(err, &unknownFilter):
			return nil, unknownFilterError(unknownFilter)
		case errors.As(err, &invalidAggregate):
			return nil, NewError(http.StatusBadRequest, errcode.InvalidAggregate, err.Error())
		case errors.As(err, &crossRecord), errors.As(err, &unsupportedContains):
			return nil, NewError(
				http.StatusInternalServerError,
				errcode.UnsupportedPolicyCondition,
				err.Error(),
			)
		}
		return nil, err
	}

	tx, err := s.view(ctx, tenantID)
	if err != nil {
		if r, ok := RouterUnavailable(err); ok {
			return nil, r
		}
		return nil, err
	}
	rows, err := tx.Query(ctx, planned.SQL, query.ArgsFor(planned.SQL, planned.Params)...)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		return nil, err
	}
	// One jsonb column per row (to_jsonb(agg)), so the projection's shape — caller-defined,
	// unknown at compile time — never has to be described as typed columns.
	data := []json.RawMessage{}
	for rows.Next() {
		var raw json.RawMessage
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			tx.Rollback(ctx) //nolint:errcheck
			return nil, err
		}
		data = append(data, raw)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return data, nil
}
