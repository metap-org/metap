package virtual

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/crud"
	"github.com/metap-org/metap/pkg/kit/errcode"
	"github.com/metap-org/metap/pkg/kit/scope"
	"github.com/metap-org/metap/pkg/metadata"
	"github.com/metap-org/metap/pkg/permission"
	"github.com/metap-org/metap/pkg/query"
)

const defaultMaxLimit = 100

// Backend serves virtual entities as a crud.RecordBackend. It checks access, validates the
// request the way the Postgres planner does, then asks the entity's Repository.
type Backend struct {
	perms    ScopeResolver
	entities map[string]*Entity
}

var _ crud.RecordBackend = (*Backend)(nil)

// New builds a Backend over entities (each from Declare). Names must be unique.
func New(perms ScopeResolver, entities ...*Entity) (*Backend, error) {
	b := &Backend{perms: perms, entities: map[string]*Entity{}}
	for _, e := range entities {
		if _, dup := b.entities[e.Def.Name]; dup {
			return nil, fmt.Errorf("virtual entity %q declared twice", e.Def.Name)
		}
		b.entities[e.Def.Name] = e
	}
	return b, nil
}

// Handles reports whether name is a virtual entity of this backend.
func (b *Backend) Handles(name string) bool { _, ok := b.entities[name]; return ok }

func (b *Backend) entity(name string) (*Entity, error) {
	e, ok := b.entities[name]
	if !ok {
		return nil, crud.NewServiceError(http.StatusNotFound, errcode.EntityNotFound)
	}
	return e, nil
}

func (b *Backend) authorize(ctx context.Context, e *Entity, rc *permission.RequestContext) (scope.Scope, error) {
	s, err := e.Access.authorize(ctx, b.perms, &e.Def, rc)
	if err != nil {
		return scope.Scope{}, err
	}
	if err := s.Valid(); err != nil {
		return scope.Scope{}, err
	}
	return s, nil
}

func unsupported(what string) error {
	return crud.NewServiceErrorMsg(http.StatusBadRequest, errcode.UnsupportedQuery, what+" is not supported by this entity's store")
}

func (b *Backend) List(ctx context.Context, name string, in query.ListInput, rc *permission.RequestContext) (crud.ListResult, error) {
	e, err := b.entity(name)
	if err != nil {
		return crud.ListResult{}, err
	}
	s, err := b.authorize(ctx, e, rc)
	if err != nil {
		return crud.ListResult{}, err
	}
	q, err := planList(e, s, in)
	if err != nil {
		return crud.ListResult{}, err
	}
	page, err := e.Repo.Find(ctx, q)
	if err != nil {
		return crud.ListResult{}, err
	}
	out := crud.ListResult{Data: make([]crud.RecordDto, 0, len(page.Records))}
	for _, r := range page.Records {
		out.Data = append(out.Data, toDto(e, r))
	}
	out.Page = crud.PageInfo{Limit: q.Limit, NextCursor: page.NextCursor, Offset: q.Offset, Total: page.Total}
	return out, nil
}

func planList(e *Entity, s scope.Scope, in query.ListInput) (Query, error) {
	caps := e.Repo.Capabilities()
	if in.JQL != nil {
		return Query{}, unsupported("jql")
	}
	var view *metadata.EntityListView
	if in.ListView != nil {
		for i := range e.Def.ListViews {
			if e.Def.ListViews[i].Name == *in.ListView {
				view = &e.Def.ListViews[i]
			}
		}
		if view == nil {
			return Query{}, crud.NewServiceErrorFields(http.StatusBadRequest, errcode.ValidationFailed,
				map[string][]string{"listView": {"unknown list view"}})
		}
	} else if len(e.Def.ListViews) > 0 {
		view = &e.Def.ListViews[0]
	}
	maxLimit := int64(defaultMaxLimit)
	if view != nil {
		maxLimit = int64(view.MaxLimit)
	}
	limit := in.Limit
	if limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	if in.Offset < 0 || in.Offset > query.MaxListOffset {
		return Query{}, crud.NewServiceErrorMsg(http.StatusBadRequest, errcode.InvalidOffset,
			fmt.Sprintf("`offset` must be between 0 and %d.", query.MaxListOffset))
	}
	if in.Offset > 0 && in.Cursor != nil {
		return Query{}, crud.NewServiceErrorMsg(http.StatusBadRequest, errcode.InvalidOffset, "`offset` and `cursor` cannot be combined.")
	}
	allowed := map[string]bool{}
	if view != nil {
		for _, f := range view.Filters {
			allowed[f] = true
		}
	}
	for _, kv := range in.Filters {
		if !allowed[kv[0]] {
			return Query{}, crud.NewServiceErrorFields(http.StatusBadRequest, errcode.ValidationFailed,
				map[string][]string{kv[0]: {"not a filter of this list"}})
		}
	}
	switch {
	case in.Search != nil && !caps.Search:
		return Query{}, unsupported("search")
	case in.Offset > 0 && !caps.Offset:
		return Query{}, unsupported("offset")
	case in.Cursor != nil && !caps.Cursor:
		return Query{}, unsupported("cursor")
	case in.WithTotal && !caps.Total:
		return Query{}, unsupported("total")
	}
	sortable := map[string]bool{"createdAt": true, "updatedAt": true}
	for _, f := range e.Def.Fields {
		if f.Sortable != nil && *f.Sortable {
			sortable[f.Name] = true
		}
	}
	sort := in.Sort
	if sort == nil || !sortable[*sort] {
		sort = nil
		if view != nil {
			sort = view.DefaultSort
		}
	}
	return Query{Scope: s, Filters: in.Filters, Sort: sort, Limit: limit, Cursor: in.Cursor,
		Offset: in.Offset, Search: in.Search, WithTotal: in.WithTotal}, nil
}

func (b *Backend) Get(ctx context.Context, name string, id uuid.UUID, rc *permission.RequestContext) (crud.GetResult, error) {
	e, err := b.entity(name)
	if err != nil {
		return crud.GetResult{}, err
	}
	s, err := b.authorize(ctx, e, rc)
	if err != nil {
		return crud.GetResult{}, err
	}
	r, err := e.Repo.FindOne(ctx, s, id)
	if err != nil {
		return crud.GetResult{}, mapStoreError(err)
	}
	return crud.GetResult{Record: toDto(e, r), Capabilities: crud.RecordCapabilities{WritableFields: []string{}, Transitions: []crud.TransitionAvailability{}}}, nil
}

func (b *Backend) GetMany(ctx context.Context, name string, ids []uuid.UUID, rc *permission.RequestContext) ([]crud.GetManyResult, error) {
	e, err := b.entity(name)
	if err != nil {
		return nil, err
	}
	s, err := b.authorize(ctx, e, rc)
	if err != nil {
		return nil, err
	}
	out := make([]crud.GetManyResult, 0, len(ids))
	for _, id := range ids {
		r, err := e.Repo.FindOne(ctx, s, id)
		if errors.Is(err, ErrNotFound) {
			continue // absent, as CrudService does for an id it will not show
		}
		if err != nil {
			return nil, mapStoreError(err)
		}
		out = append(out, crud.GetManyResult{ID: id, Record: toDto(e, r),
			Capabilities: crud.RecordCapabilities{WritableFields: []string{}, Transitions: []crud.TransitionAvailability{}}})
	}
	return out, nil
}

func (b *Backend) Aggregate(ctx context.Context, name string, spec query.AggregateSpec, rc *permission.RequestContext) ([]json.RawMessage, error) {
	e, err := b.entity(name)
	if err != nil {
		return nil, err
	}
	s, err := b.authorize(ctx, e, rc)
	if err != nil {
		return nil, err
	}
	if !e.Repo.Capabilities().Aggregate {
		return nil, unsupported("aggregate")
	}
	input, err := spec.IntoInput()
	if err != nil {
		return nil, crud.NewServiceErrorMsg(http.StatusBadRequest, errcode.InvalidAggregate, err.Error())
	}
	// Like PlanAggregate, the filters allowed are the union of every list view's.
	allowed := map[string]bool{}
	for _, v := range e.Def.ListViews {
		for _, f := range v.Filters {
			allowed[f] = true
		}
	}
	for _, kv := range input.Filters {
		if !allowed[kv[0]] {
			return nil, crud.NewServiceErrorFields(http.StatusBadRequest, errcode.ValidationFailed,
				map[string][]string{kv[0]: {"not a filter of this entity"}})
		}
	}
	return e.Repo.Aggregate(ctx, AggQuery{Scope: s, Input: input})
}

// The write side is not served until an entity's store says it can (roadmap 127, P1c).
func readOnly(name string) error {
	return crud.NewServiceErrorMsg(http.StatusMethodNotAllowed, errcode.ReadOnly, name+" is read-only")
}

func (b *Backend) Create(_ context.Context, name string, _ crud.JsonObject, _ *permission.RequestContext, _ *string) (crud.RecordDto, error) {
	return crud.RecordDto{}, b.writeRefusal(name)
}

func (b *Backend) Update(_ context.Context, name string, _ uuid.UUID, _ int32, _ crud.JsonObject, _ *permission.RequestContext, _ *string) (crud.RecordDto, error) {
	return crud.RecordDto{}, b.writeRefusal(name)
}

func (b *Backend) Transition(_ context.Context, name string, _ uuid.UUID, _ string, _ int32, _ crud.JsonObject, _ *permission.RequestContext, _ *string) (crud.RecordDto, error) {
	return crud.RecordDto{}, b.writeRefusal(name)
}

func (b *Backend) Delete(_ context.Context, name string, _ uuid.UUID, _ int32, _ *permission.RequestContext, _ *string) (crud.RecordDto, error) {
	return crud.RecordDto{}, b.writeRefusal(name)
}

func (b *Backend) writeRefusal(name string) error {
	if _, err := b.entity(name); err != nil {
		return err
	}
	return readOnly(name)
}

func mapStoreError(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return crud.NewServiceError(http.StatusNotFound, errcode.RecordNotFound)
	case errors.Is(err, ErrVersionConflict):
		return crud.NewServiceError(http.StatusConflict, errcode.VersionConflict)
	}
	return err
}

func toDto(e *Entity, r Record) crud.RecordDto {
	data := make(crud.JsonObject, len(r.Data))
	for k, v := range r.Data {
		raw, err := json.Marshal(v)
		if err != nil {
			continue // a value that does not marshal is left out rather than failing the read
		}
		data[k] = raw
	}
	return crud.RecordDto{ID: r.ID, Entity: e.Def.Name, Data: data,
		Version: r.Version, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}
