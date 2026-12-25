package action

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

func (s *Service) List(
	ctx context.Context,
	entityName string,
	input query.ListInput,
	rc *permission.RequestContext,
) (ListResult, error) {
	tenantID, err := s.permissions.ScopedTenant(rc)
	if err != nil {
		return ListResult{}, err
	}
	md, err := s.registryFor(ctx, tenantID)
	if err != nil {
		return ListResult{}, err
	}
	entity, ok := md.GetEntity(entityName)
	if !ok {
		return ListResult{}, NewError(http.StatusNotFound, errcode.EntityNotFound, "")
	}

	decision, err := s.access.CanReadEntity(ctx, rc, entity.Name)
	if err != nil {
		return ListResult{}, err
	}
	if !decision.Allowed {
		return ListResult{}, forbidden(decision)
	}

	snapshot, err := permission.SnapshotFor(ctx, s.permissions, rc, tenantID, entity.Name)
	if err != nil {
		return ListResult{}, err
	}
	recordPolicies := snapshot.GetRecordPolicies(permission.ActionRead)

	var planOpts []query.PlanOption
	if access, ok := snapshot.PlanAccess(rc, entity.Name, permission.ActionRead); ok {
		planOpts = append(planOpts, query.WithAccessPlan(access))
	}
	planned, err := query.PlanList(
		md,
		s.permissions,
		entity.Name,
		input,
		rc,
		recordPolicies,
		planOpts...)
	if err != nil {
		return ListResult{}, planListError(err)
	}

	sql := fmt.Sprintf(
		"SELECT %s FROM %s t WHERE %s ORDER BY %s LIMIT %d OFFSET %d",
		recordSelectList(
			entity,
		),
		entity.TableName,
		planned.WhereSQL,
		planned.OrderBySQL,
		planned.Limit+1,
		planned.Offset,
	)

	// Everything that reads permissions happens before the transaction (see loadRelatedAccess).
	related, err := s.loadRelatedAccess(ctx, entity, rc, tenantID)
	if err != nil {
		return ListResult{}, err
	}

	tx, err := s.view(ctx, tenantID)
	if err != nil {
		if r, ok := RouterUnavailable(err); ok {
			return ListResult{}, r
		}
		return ListResult{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	page, err := queryRecords(ctx, tx, entity.Name, sql, query.ArgsFor(sql, planned.Params))
	if err != nil {
		return ListResult{}, err
	}

	var total *int64
	if input.WithTotal && input.Cursor == nil {
		var n int64
		countSQL := fmt.Sprintf(
			"SELECT count(*) FROM %s t WHERE %s",
			entity.TableName,
			planned.CountWhereSQL,
		)
		if err := tx.QueryRow(ctx, countSQL, query.ArgsFor(countSQL, planned.Params)...).
			Scan(&n); err != nil {
			return ListResult{}, err
		}
		total = &n
	}

	var nextCursor *string
	if int64(len(page)) > planned.Limit {
		page = page[:planned.Limit]
		nextCursor = cursorAfter(page, planned.ResolvedSort)
	}

	data := make([]Record, len(page))
	for i, record := range page {
		data[i] = maskRecordForRead(entity, rc, snapshot, record)
	}
	data, err = s.hydrateRelatedDisplay(ctx, entity, relatedRead{
		rc:       rc,
		tenantID: tenantID,
		registry: md,
		tx:       tx,
		access:   related,
	}, data)
	if err != nil {
		return ListResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ListResult{}, err
	}

	return ListResult{
		Capabilities: entityCapabilities(snapshot, rc, entity.Name),
		Data:         data,
		Page: PageInfo{
			Limit:      planned.Limit,
			NextCursor: nextCursor,
			Offset:     planned.Offset,
			Total:      total,
		},
	}, nil
}

// planListError is what a refused query means to the caller.
func planListError(err error) error {
	var invalidCursor *query.InvalidCursorError
	var unknownListView *query.UnknownListViewError
	var unknownFilter *query.UnknownFilterError
	var invalidOffset *query.InvalidOffsetError
	var searchUnsupported *query.SearchNotSupportedError
	var invalidJql *query.InvalidJqlError
	var crossRecord *query.CrossRecordConditionInListError
	var unsupportedContains *query.UnsupportedContainsConditionInListError
	switch {
	case errors.As(err, &invalidCursor):
		return NewError(http.StatusBadRequest, errcode.InvalidCursor, err.Error())
	case errors.As(err, &invalidOffset):
		return NewError(http.StatusBadRequest, errcode.InvalidOffset, err.Error())
	case errors.As(err, &searchUnsupported):
		return NewError(http.StatusBadRequest, errcode.SearchNotSupported, err.Error())
	case errors.As(err, &unknownFilter):
		return unknownFilterError(unknownFilter)
	case errors.As(err, &unknownListView):
		return NewError(http.StatusBadRequest, errcode.UnknownListView, err.Error())
	case errors.As(err, &invalidJql):
		return NewError(http.StatusBadRequest, errcode.InvalidJQL, err.Error())
	case errors.As(err, &crossRecord), errors.As(err, &unsupportedContains):
		return NewError(
			http.StatusInternalServerError,
			errcode.UnsupportedPolicyCondition,
			err.Error(),
		)
	}
	return err
}

func queryRecords(
	ctx context.Context,
	tx pgx.Tx,
	entityName, sql string,
	args []any,
) ([]Record, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		record, err := scanRecordRow(rows, entityName)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

// cursorAfter is the cursor that continues after the last record of the page.
func cursorAfter(page []Record, sort query.ResolvedSort) *string {
	if len(page) == 0 {
		return nil
	}
	last := page[len(page)-1]
	dir := query.SortAsc
	if sort.Descending {
		dir = query.SortDesc
	}
	c := query.EncodeCursor(query.Cursor{
		Field: sort.Field,
		Value: sortFieldValue(last, sort.Field),
		ID:    last.ID.String(),
		Dir:   dir,
	})
	return &c
}

func entityCapabilities(
	snapshot *permission.PermissionSnapshot,
	rc *permission.RequestContext,
	entity string,
) EntityCapabilities {
	may := func(action permission.EntityAction) bool {
		return snapshot.CanPerformEntityAction(rc, entity, action).Allowed
	}
	return EntityCapabilities{
		CanCreate: may(permission.ActionCreate),
		CanUpdate: may(permission.ActionUpdate),
		CanDelete: may(permission.ActionDelete),
	}
}

// unknownFilterError names the refused filter, so a caller can see which parameter it was.
func unknownFilterError(e *query.UnknownFilterError) error {
	return BadRequest("").WithFields(map[string][]string{e.Field: {"not a filter of this list"}})
}
